package project

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"autodsl"

	"gopkg.in/yaml.v3"
)

// ErrConflict is what Save returns when the bytes on disk are not the bytes
// the Document was opened from: something (an agent, an editor, git) wrote
// the file meanwhile, and autopad never overwrites silently (plan F3).
var ErrConflict = errors.New("project: the file on disk changed since it was opened; nothing was written (save with force, or reload)")

// tmpSuffix is the tail of the dot-prefixed scratch name Save writes through
// (".<stem>.yaml.autopad-tmp"): dot-prefixed so no listing rule (the manager's,
// automation-list's, the GUI's own) can pick it up, and namespaced so a crash
// leaves a file that says who wrote it (plan F32).
const tmpSuffix = ".autopad-tmp"

// Document is one open script: the node tree (the truth), the decoded Script,
// the Rows the sequence pane shows, the diagnostics, the save-state, and the
// undo stack. It owns all editing decisions; ui/ only renders it (plan §6's
// state-ownership table). It is NOT safe for concurrent use — Gio lays out on
// one goroutine.
type Document struct {
	Path string // absolute script path
	Dir  string // base dir relative template paths resolve against

	src     *autodsl.Source     // the yaml.Node tree: the thing that gets written
	script  autodsl.Script      // re-derived from src after every mutation
	rows    []autodsl.Ref       // the ONLY row list (K2: never Flatten alone)
	diags   autodsl.Diagnostics // lines describe the LATEST Encode() output
	base    [sha256.Size]byte   // sha256 of the bytes on disk at open/save/reload
	baseMod time.Time           // mtime beside the hash — a hint, never the truth
	dirty   bool
	ops     *Stack
	opts    autodsl.LintOptions
	// gen counts the changes to the document's CONTENT (see Generation). It
	// is bumped by changed(), which every successful mutation goes through,
	// and by Reload, which rewrites the tree from the disk.
	gen int
}

// OpenDocument reads path (through autodsl.ReadFile — the SAME bounded read
// the CLI uses, plan F8) and derives the initial state with
// autodsl.Check(src, dir, opts): the bytes on disk, so the initial line
// numbers describe the file as the operator sees it.
//
// dirHint overrides the template base dir (filepath.Dir(path) when empty);
// the engine's rule — LoadScript returns the script's own directory — is the
// default so the GUI's missing-image lint agrees with what a run would do.
func OpenDocument(path string, dirHint string) (*Document, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	data, err := autodsl.ReadFile(abs)
	if err != nil {
		return nil, fmt.Errorf("project: open %s: %w", abs, err)
	}
	dir := dirHint
	if dir == "" {
		dir = filepath.Dir(abs)
	}
	d := &Document{
		Path: abs,
		Dir:  dir,
		ops:  NewStack(0),
		opts: autodsl.LintOptions{ResolveImages: true, FileName: filepath.Base(abs)},
	}
	script, diags, err := autodsl.Check(data, dir, d.opts)
	if err != nil {
		// No tree to show (yaml syntax error, multi-document, empty):
		// refusing to open is the honest answer — Check's error already
		// names the line.
		return nil, err
	}
	src, _, err := autodsl.Parse(data)
	if err != nil {
		return nil, err
	}
	rows, _ := src.Rows(script) // Check already reported the row diagnostics
	d.src, d.script, d.rows, d.diags = src, script, rows, diags
	d.base = sha256.Sum256(data)
	if fi, err := os.Stat(abs); err == nil {
		d.baseMod = fi.ModTime()
	}
	return d, nil
}

// Recheck ALWAYS re-derives script, rows and diags from the CURRENT tree.
//
// The kernel's ordering rule (lint.go's header): Check's lines describe the
// bytes they were produced from — so Recheck runs Check over
// src.Encode(), not over the bytes at open time. That is also what keeps
// LineOf honest for the source pane: the source pane shows Encode's output,
// and the diagnostics now address exactly those lines.
func (d *Document) Recheck() error {
	data, err := d.src.Encode()
	if err != nil {
		return err // surfaced verbatim; the cached diags describe the last good state
	}
	script, diags, err := autodsl.Check(data, d.Dir, d.opts)
	if err != nil {
		return err
	}
	rows, _ := d.src.Rows(script)
	d.script, d.rows, d.diags = script, rows, diags
	return nil
}

// changed is every mutation's tail: dirty + generation + a full recheck
// (plan §6: the derived caches are the Document's, the UI never recomputes
// them). Every undoable op — Apply, Undo and Redo alike — lands here, so the
// counter moves exactly when the bytes the editor is showing have moved.
func (d *Document) changed() error {
	d.dirty = true
	d.gen++
	return d.Recheck()
}

// Generation counts the changes to the document's content: it moves on every
// successful mutation (including the ones Undo and Redo perform), on Reload,
// and on nothing else. It is the cheap, honest "the bytes changed" signal the
// panes use to decide whether the text they are holding still describes the
// document (review finding 1: a Ref that survives a delete can name a
// DIFFERENT step, and a buffer seeded from the old step must never be taken
// for the new one).
//
// SetCaptureWidth and a save do NOT move it: neither changes a byte the
// inspector renders.
func (d *Document) Generation() int { return d.gen }

// ---------------------------------------------------------------------------
// save / external change / reload
// ---------------------------------------------------------------------------

// Save writes the document (plan F3/F5/F32/F9), in this order:
//
//  1. refuse while error diagnostics exist (the message names the count and
//     the first code); SaveForce is the operator's escape hatch (the UI wires
//     it to Ctrl+Shift+S behind a confirm), never the default Ctrl+S path
//     (plan F9);
//  2. re-hash the file on disk; a mismatch ⇒ ErrConflict, nothing written (F3);
//  3. Encode() — an error here is the kernel's own corruption backstop and is
//     surfaced VERBATIM, never retried, never swallowed; the write does not
//     happen;
//  4. write ".<stem>.yaml.autopad-tmp" in the same directory, Sync, Rename —
//     a reader (automation-list, the X11 picker) never sees a half file (F5),
//     and the tmp is removed on EVERY failure path (F32);
//  5. update base/baseMod and clear dirty.
func (d *Document) Save() error { return d.save(true, true) }

// SaveForce is Save without the error-diagnostic gate: the operator's escape
// hatch for a false-positive rule (plan §5: an Error must be something the
// engine truly refuses, so a wrong Error must not brick the editor). The UI
// reaches it only through Ctrl+Shift+S behind a confirm card that counts the
// errors first. The conflict check and the atomic write are NOT relaxed.
func (d *Document) SaveForce() error { return d.save(false, true) }

// SaveOverwrite is the plan §6 state machine's Conflict → "Overwrite" edge:
// the ONLY path that writes despite a hash mismatch, and it must be reached
// through an explicit operator confirmation (the UI shows "the file changed
// on disk; overwrite?" first). The error-diagnostic gate stays ON — "I mean
// to win the conflict" is not "I mean to save a broken file".
func (d *Document) SaveOverwrite() error { return d.save(true, false) }

func (d *Document) save(gate, checkConflict bool) error {
	if gate {
		if errs := d.diags.Errors(); len(errs) > 0 {
			return fmt.Errorf("project: refusing to save %s: %d error diagnostic(s), first is %q at %s — fix them (or Ctrl+Shift+S to save anyway)",
				filepath.Base(d.Path), len(errs), errs[0].Code, errs[0].Path)
		}
	}
	// (2) The conflict check, against the hash taken at open/save/reload.
	data, err := autodsl.ReadFile(d.Path)
	if err != nil {
		if !checkConflict {
			// SaveOverwrite still refuses when the file cannot even be read:
			// "I mean to win a KNOWN conflict" is not "erase what I never saw".
			return err
		}
		return fmt.Errorf("%w: re-reading %s: %v", ErrConflict, filepath.Base(d.Path), err)
	}
	if sum := sha256.Sum256(data); sum != d.base {
		if !checkConflict {
			return d.writeLocked(nil) // SaveOverwrite: proceed regardless
		}
		return fmt.Errorf("%w: %s was rewritten since it was opened", ErrConflict, filepath.Base(d.Path))
	}
	return d.writeLocked(nil)
}

// writeLocked is steps (3)+(4)+(5) of Save. readErr is the reserved "we chose
// not to write" slot (currently always nil here — the refusals return early).
func (d *Document) writeLocked(readErr error) error {
	if readErr != nil {
		return readErr
	}
	// (3) Encode — verbatim surfacing, no retry.
	out, err := d.src.Encode()
	if err != nil {
		return err
	}
	// (4) tmp + Sync + Rename, tmp removed on every failure path.
	tmp := filepath.Join(filepath.Dir(d.Path), "."+filepath.Base(d.Path)+tmpSuffix)
	if err := writeScriptAtomic(tmp, d.Path, out); err != nil {
		return err
	}
	// (5) The disk now holds exactly `out`.
	d.base = sha256.Sum256(out)
	if fi, err := os.Stat(d.Path); err == nil {
		d.baseMod = fi.ModTime()
	}
	d.dirty = false
	return nil
}

// writeScriptAtomic writes data to tmp, fsyncs, and renames over target. The
// tmp is removed on every failure path after it was (or may have been)
// created — including a STALE read-only tmp of the same name, which is also
// what makes the failure path testable without racing anything. A tmp that is
// a DIRECTORY is never removed (that is someone else's tree).
func writeScriptAtomic(tmp, target string, data []byte) error {
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		removeTmp(tmp)
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		removeTmp(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		removeTmp(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		removeTmp(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		removeTmp(tmp)
		return err
	}
	return nil
}

func removeTmp(tmp string) {
	if fi, err := os.Lstat(tmp); err == nil && !fi.IsDir() {
		os.Remove(tmp)
	}
}

// ExternalChange reports whether the file on disk differs from the last
// bytes this Document opened or saved. The HASH is the truth; the mtime is
// kept (baseMod) only as a hint — a same-second agent write with identical
// bytes reports false here and that is correct, and an editor that touched
// the mtime without touching the bytes must not start a reload dialog.
func (d *Document) ExternalChange() (bool, error) {
	data, err := autodsl.ReadFile(d.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return true, nil // deleted out from under us IS an external change
		}
		return false, err
	}
	return sha256.Sum256(data) != d.base, nil
}

// Reload re-reads the file from disk and re-derives everything. It ALWAYS
// clears the undo stack (plan §6): an Op holds Refs, and after an external
// rewrite those Refs address different steps than Align would choose —
// losing undo is cheaper than applying an inverse to the wrong node.
//
// The caller passes its current selection in and gets the re-anchored one
// back (autodsl.Align over old→new), so the sequence pane keeps pointing at
// "the step I was editing" through an agent rewrite when it can (plan F10).
func (d *Document) Reload(sel autodsl.Ref) (autodsl.Ref, error) {
	data, err := autodsl.ReadFile(d.Path)
	if err != nil {
		return autodsl.Ref{}, err
	}
	script, diags, err := autodsl.Check(data, d.Dir, d.opts)
	if err != nil {
		return autodsl.Ref{}, err
	}
	src, _, err := autodsl.Parse(data)
	if err != nil {
		return autodsl.Ref{}, err
	}
	rows, _ := src.Rows(script)
	newSel := autodsl.Align(d.script, script, sel)
	d.src, d.script, d.rows, d.diags = src, script, rows, diags
	d.base = sha256.Sum256(data)
	if fi, err := os.Stat(d.Path); err == nil {
		d.baseMod = fi.ModTime()
	}
	d.dirty = false
	d.gen++ // the tree is brand-new bytes from the disk: every cached buffer is stale
	d.ops.Clear()
	return newSel, nil
}

// ---------------------------------------------------------------------------
// reads
// ---------------------------------------------------------------------------

// Script is the derived typed projection of the tree. Treat it as read-only.
func (d *Document) Script() autodsl.Script { return d.script }

// Diags is the full diagnostic list, lines addressing Encoded()'s bytes.
func (d *Document) Diags() autodsl.Diagnostics { return d.diags }

// Dirty reports unsaved changes.
func (d *Document) Dirty() bool { return d.dirty }

// Positions is the Rows-order Ref list the kernel produced (K2). Diagnostics
// and the UI select by these, never by Flatten(Script()) alone.
func (d *Document) Positions() []autodsl.Ref { return d.rows }

// Encoded is the exact bytes Save would write (and the source pane shows).
func (d *Document) Encoded() ([]byte, error) { return d.src.Encode() }

// LineOf is the line of a step in Encoded()'s output (0 when unknown).
func (d *Document) LineOf(r autodsl.Ref) int { return d.src.LineOf(r) }

// FieldLine is the line of one key of a step (dotted wires included).
func (d *Document) FieldLine(r autodsl.Ref, wire string) int { return d.src.FieldLine(r, wire) }

// ReflowNotes is the F2 pre-flight: what the FIRST save will reflow.
func (d *Document) ReflowNotes() []string { return d.src.ReflowNotes() }

// SetCaptureWidth feeds LintOptions.CaptureWidth — "the width you expect to
// run at", the same figure the scale card's editable field holds (plan §7).
// It re-derives the diagnostics (scale chips can appear/disappear) but does
// NOT set dirty: it changes no byte of the file.
func (d *Document) SetCaptureWidth(w int) error {
	if w < 0 {
		w = 0
	}
	if d.opts.CaptureWidth == w {
		return nil
	}
	d.opts.CaptureWidth = w
	return d.Recheck()
}

// Keys lists a step's present keys (flat — see KeysNested's contract).
func (d *Document) Keys(r autodsl.Ref) []autodsl.Key { return d.src.Keys(r) }

// KeysNested lists a step's dotted keys under one parent ("window", "args").
func (d *Document) KeysNested(r autodsl.Ref, parent string) []autodsl.Key {
	return d.src.KeysNested(r, parent)
}

// FieldNode is the current value node of one wire (dotted included), nil when
// absent. The inspector renders from this; it is read-only by contract.
func (d *Document) FieldNode(r autodsl.Ref, wire string) *yaml.Node {
	return d.src.FieldNode(r, wire)
}

// ReadOnlyReason is "" when the row is editable, else the kernel's reason
// (alias step, merged child) the UI renders as the F7 read-only row.
func (d *Document) ReadOnlyReason(r autodsl.Ref) string {
	reason, ro := d.src.ReadOnlyReason(r)
	if !ro {
		return ""
	}
	return reason
}

// Row is one sequence-pane line, built from the KERNEL row list — never from
// Flatten(script) alone (review K2: a duplicated key drops the row from Rows
// but Flatten still lists the shifted neighbours).
//
// The displayed text comes from the NODE the Ref addresses (FieldNode), not
// from Resolve(script, r): after the decoder dropped a step the decoded lists
// are shifted against the Refs Rows produced, and Resolve would then name a
// DIFFERENT step than the row's own Ref writes — showing the wrong action on
// the wrong row is exactly the K2 bug class. An ALIAS step (no mapping of its
// own for FieldNode) falls back to the decoded Script, which resolves aliases
// for us.
type Row struct {
	Ref         autodsl.Ref
	Depth       int // Ref.Depth(): hop count, so a TOP-LEVEL row is 1; the pane indents Depth-1
	Action      string
	Label       string
	Summary     string // ActionSpecFor(action).Summary — the one-line doc
	Comment     string // the step's own `comment:` note (multi-line markdown); "" when unset
	Enabled     bool   // the node's `enabled:` key; Step.IsEnabled() semantics (absent = true)
	HasChildren bool   // BranchState over steps/else, resolved THROUGH aliases (K7)
	Worst       autodsl.Severity
	ReadOnly    string // "" = editable; else the reason (alias/merged, plan F7)
}

// Rows renders the sequence. Worst is the most severe diagnostic attached to
// that Ref; the kernel has no "none" severity, so a quiet row reports
// SeverityInfo (the UI distinguishes "chip from nothing" via Diags().ByRef).
func (d *Document) Rows() []Row {
	out := make([]Row, 0, len(d.rows))
	for _, r := range d.rows {
		row := Row{Ref: r, Depth: r.Depth(), Enabled: true, Worst: autodsl.SeverityInfo}
		if n := d.src.FieldNode(r, "action"); n != nil && n.Kind == yaml.ScalarNode {
			row.Action = n.Value
		}
		if n := d.src.FieldNode(r, "label"); n != nil && n.Kind == yaml.ScalarNode {
			row.Label = n.Value
		}
		if n := d.src.FieldNode(r, "comment"); n != nil && n.Kind == yaml.ScalarNode {
			row.Comment = n.Value
		}
		if en := d.src.FieldNode(r, "enabled"); en != nil && en.Kind == yaml.ScalarNode {
			if b, err := strconv.ParseBool(en.Value); err == nil {
				row.Enabled = b
			}
			// an unparseable enabled is a type_error diagnostic already;
			// the engine's decoder will refuse the step, the row stays "on"
		}
		if row.Action == "" {
			// alias/merged row: the decoded Script resolved it at decode time
			if st, ok := autodsl.Resolve(d.script, r); ok {
				if row.Action == "" {
					row.Action = st.Action
				}
				if row.Label == "" {
					row.Label = st.Label
				}
				if row.Comment == "" {
					row.Comment = st.Comment
				}
				row.Enabled = st.IsEnabled()
			}
		}
		if spec, ok := autodsl.ActionSpecFor(row.Action); ok {
			row.Summary = spec.Summary
		}
		for _, b := range []autodsl.Branch{autodsl.BranchSteps, autodsl.BranchElse} {
			if bs, err := d.src.BranchState(r, b); err == nil && bs == autodsl.BranchPopulated {
				row.HasChildren = true
				break
			}
		}
		row.ReadOnly = d.ReadOnlyReason(r)
		for _, dg := range d.diags.ByRef(r) {
			if dg.Severity < row.Worst {
				row.Worst = dg.Severity
			}
		}
		out = append(out, row)
	}
	return out
}

// ---------------------------------------------------------------------------
// edits (the direct, non-undoable face — the UI's undoable path is Apply(Op))
// ---------------------------------------------------------------------------

// specFor returns the FieldSpec that documents wire for this step's action
// (ParseFieldValue's enum/type source), with a minimal fallback so structural
// or undocumented wires still reach the right Kind.
func (d *Document) specFor(r autodsl.Ref, wire string) autodsl.FieldSpec {
	spec := autodsl.FieldSpec{Name: wire}
	if st, ok := autodsl.Resolve(d.script, r); ok {
		for _, f := range autodsl.FieldsForAction(st.Action) {
			if f.Name == wire {
				return f
			}
		}
	}
	return spec
}

// ParseField is the text→node gate (the same call commitField makes on every
// keystroke for validation, and commitField→SetFieldRaw goes through here):
// ParseFieldValue's diagnostics come back as an error, and EMPTY text is
// refused — clearing a key is ClearField's job, so a half-typed value can
// never silently delete a field (plan F22).
func (d *Document) ParseField(r autodsl.Ref, wire, text string) (*yaml.Node, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("project: empty text clears %q; use ClearField for that", wire)
	}
	v, diags := autodsl.ParseFieldValue(wire, d.specFor(r, wire), text)
	if errs := diags.Errors(); len(errs) > 0 {
		msgs := make([]string, 0, len(errs))
		for _, e := range errs {
			msgs = append(msgs, e.Message)
		}
		return nil, fmt.Errorf("project: %s is not a valid %s: %s", text, wire, strings.Join(msgs, "; "))
	}
	if v == nil {
		return nil, fmt.Errorf("project: %q produced no value node for %q", text, wire)
	}
	return v, nil
}

// SetFieldRaw validates text through ParseFieldValue and writes the node.
// The undoable path is NewSetFieldOp; this is the repair/direct face.
func (d *Document) SetFieldRaw(r autodsl.Ref, wire, text string) error {
	v, err := d.ParseField(r, wire, text)
	if err != nil {
		return err
	}
	if err := d.src.SetField(r, wire, v); err != nil {
		return err
	}
	return d.changed()
}

// SetField writes an already-parsed node (the ops call this).
func (d *Document) SetField(r autodsl.Ref, wire string, v *yaml.Node) error {
	if err := d.src.SetField(r, wire, v); err != nil {
		return err
	}
	return d.changed()
}

// ClearField removes a key (absent key ⇒ error, so a double-undo cannot pass).
func (d *Document) ClearField(r autodsl.Ref, wire string) error {
	if err := d.src.ClearField(r, wire); err != nil {
		return err
	}
	return d.changed()
}

// SetEnabled is the D4 checkbox: the ON/OFF text goes through the same
// ParseFieldValue gate as every other field ("true"/"false" via
// FieldKindForAction's bool), then SetField writes `enabled:`.
func (d *Document) SetEnabled(r autodsl.Ref, on bool) error {
	v, err := d.ParseField(r, "enabled", strconv.FormatBool(on))
	if err != nil {
		return err
	}
	if err := d.src.SetField(r, "enabled", v); err != nil {
		return err
	}
	return d.changed()
}

// InsertAfter inserts a new step AFTER sel in sel's own list (plan §7's
// palette rule); with nothing selected it appends to the script's root list.
// It returns the new step's Ref so the caller can select it. The undoable
// path is NewInsertOp; this is the convenience the palette tests use.
func (d *Document) InsertAfter(sel autodsl.Ref, action string) (autodsl.Ref, error) {
	parent, branch, at := afterPosition(sel)
	r, err := d.src.InsertStepIn(parent, branch, at, action)
	if err != nil {
		return autodsl.Ref{}, err
	}
	return r, d.changed()
}

// afterPosition turns "after sel" into (owning list, branch, index).
func afterPosition(sel autodsl.Ref) (parent autodsl.Ref, branch autodsl.Branch, at int) {
	if sel.IsZero() {
		return autodsl.Ref{}, autodsl.BranchSteps, 1 << 30 // clamped: append to root
	}
	last := sel.Hops[len(sel.Hops)-1]
	parent = autodsl.Ref{Fn: sel.Fn, Hops: append([]autodsl.Hop{}, sel.Hops[:len(sel.Hops)-1]...)}
	return parent, last.Branch, last.Index + 1
}

// InsertChild inserts as the FIRST child of parent's branch b (the "+ after"
// button on a loop/if_found row). Returns the new Ref.
func (d *Document) InsertChild(parent autodsl.Ref, b autodsl.Branch, action string) (autodsl.Ref, error) {
	r, err := d.src.InsertStepIn(parent, b, 0, action)
	if err != nil {
		return autodsl.Ref{}, err
	}
	return r, d.changed()
}

// ---------------------------------------------------------------------------
// undoable edits
// ---------------------------------------------------------------------------

// Apply runs o (which verifies its own Refs against the current tree —
// a stale Ref is refused, never written) and pushes it onto the undo stack
// with the redo branch cleared.
func (d *Document) Apply(o Op) error {
	if err := o.Apply(d); err != nil {
		return err
	}
	d.ops.Push(o)
	return nil
}

// Undo pops the newest op and inverts it.
func (d *Document) Undo() error { return d.ops.Undo(d) }

// Redo re-applies the newest undone op.
func (d *Document) Redo() error { return d.ops.Redo(d) }

// CanUndo / CanRedo feed the toolbar's grey-out.
func (d *Document) CanUndo() bool { return d.ops.Len() > 0 }
func (d *Document) CanRedo() bool { return d.ops.RedoLen() > 0 }

// Ops exposes the stack for tests and the toolbar's depth.
func (d *Document) Ops() *Stack { return d.ops }

// ---------------------------------------------------------------------------
// script-level fields (the meta pane, plan step 20)
// ---------------------------------------------------------------------------

// ScriptField is the text of one SCRIPT-level wire ("name", "window.title",
// "target.vfb_width"): a scalar's own Value, and "" for a mapping, a sequence,
// or an absent key. The meta pane seeds its editors from this.
func (d *Document) ScriptField(wire string) string {
	n := d.src.ScriptNode(wire)
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

// ScriptFieldPresent is true when the script sets the wire at all (the meta
// pane needs it to decide whether empty text means "clear" or "nothing to
// clear", exactly like the step form's Present flag).
func (d *Document) ScriptFieldPresent(wire string) bool { return d.src.ScriptNode(wire) != nil }

// ScriptFieldNode is the value node of a script-level wire, nil when absent
// (the no-change comparison before a commit, and any future renderer that
// needs the tag rather than the text). Read-only by contract.
func (d *Document) ScriptFieldNode(wire string) *yaml.Node { return d.src.ScriptNode(wire) }

// targetFieldType is the Go kind of one `target:` member, read from
// TargetConfig's yaml tag — the same reflection the meta pane enumerates, so
// neither can drift from the struct (D6: tables the engine already owns).
func targetFieldType(field string) (reflect.Kind, bool) {
	t := reflect.TypeOf(autodsl.TargetConfig{})
	for i := 0; i < t.NumField(); i++ {
		if strings.Split(t.Field(i).Tag.Get("yaml"), ",")[0] != field {
			continue
		}
		return t.Field(i).Type.Kind(), true
	}
	return reflect.Invalid, false
}

// targetCandidate is the CURRENT target block with one field replaced by the
// node the operator is about to write — the figure ValidateTargetBounds must
// judge, because a bound like "vfb_height against vfb_width" is a property of
// the block, not of the keystroke.
func (d *Document) targetCandidate(field string, node *yaml.Node) (autodsl.TargetConfig, error) {
	tc := autodsl.TargetConfig{}
	if d.script.Target != nil {
		tc = *d.script.Target
	}
	t := reflect.ValueOf(&tc).Elem()
	for i := 0; i < t.NumField(); i++ {
		if strings.Split(t.Type().Field(i).Tag.Get("yaml"), ",")[0] != field {
			continue
		}
		fv := t.Field(i)
		switch fv.Kind() {
		case reflect.Int, reflect.Int64:
			nv, err := strconv.ParseInt(node.Value, 10, 64)
			if err != nil {
				return tc, fmt.Errorf("project: target %s is not a whole number: %q", field, node.Value)
			}
			fv.SetInt(nv)
		case reflect.Float64:
			f, err := strconv.ParseFloat(node.Value, 64)
			if err != nil {
				return tc, fmt.Errorf("project: target %s is not a number: %q", field, node.Value)
			}
			fv.SetFloat(f)
		case reflect.String:
			fv.SetString(node.Value)
		default:
			return tc, fmt.Errorf("project: target %s has Go kind %s, which this editor does not know", field, fv.Kind())
		}
		return tc, nil
	}
	return tc, fmt.Errorf("project: no target field is named %q", field)
}

// ParseScriptField is the meta pane's text→node gate, the script-level twin of
// ParseField. What it refuses, and with which words:
//
//   - empty text: clearing is ClearScriptField's job (same F22 rule as steps);
//   - "name": any non-empty text, kept byte for byte (a plain string field);
//   - "window.title"/"window.class": the STEP-level gate already knows these
//     wires (windowSubFields), including the ${…} rule (interp.go substitutes
//     both), so the very same ParseFieldValue answers;
//   - "target.type": one of TargetTypeNames() or TargetTypeAliases(), written
//     back in the CANONICAL spelling (the engine normalises, the file should
//     not carry the drift);
//   - "target.<field>": parsed by the Go type of the TargetConfig member
//     (int/float/string), and the RESULTING BLOCK — current values plus this
//     candidate — must pass autodsl.ValidateTargetBounds. That is plan F20:
//     the refusal is prefixed "target_bounds" and names the field and the
//     accepted range, and nothing is written while it stands.
func (d *Document) ParseScriptField(wire, text string) (*yaml.Node, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("project: empty text clears %q; use ClearScriptField for that", wire)
	}
	switch {
	case wire == "name":
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: text}, nil
	case wire == "window.title" || wire == "window.class":
		v, diags := autodsl.ParseFieldValue(wire, autodsl.FieldSpec{Name: wire}, text)
		if errs := diags.Errors(); len(errs) > 0 {
			return nil, fmt.Errorf("project: %s is not a valid %s: %s", text, wire, errs[0].Message)
		}
		if v == nil {
			return nil, fmt.Errorf("project: %q produced no value node for %q", text, wire)
		}
		return v, nil
	case strings.HasPrefix(wire, "target."):
		field := strings.TrimPrefix(wire, "target.")
		kind, ok := targetFieldType(field)
		if !ok {
			return nil, fmt.Errorf("project: the target block has no field %q (TargetConfig's yaml tags are the list)", field)
		}
		v := strings.TrimSpace(text)
		var node *yaml.Node
		switch {
		case field == "type":
			canon, known := autodsl.CanonicalTargetType(v)
			if !known {
				return nil, fmt.Errorf("project: target_type: %q is neither a target type (%s) nor an alias (%s)",
					v, strings.Join(autodsl.TargetTypeNames(), ", "), strings.Join(autodsl.TargetTypeAliases(), ", "))
			}
			node = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: canon}
		case kind == reflect.Int || kind == reflect.Int64:
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("project: type_error: target %s %q is not a whole number", field, v)
			}
			node = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(n, 10)}
		case kind == reflect.Float32 || kind == reflect.Float64:
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return nil, fmt.Errorf("project: type_error: target %s %q is not a number", field, v)
			}
			node = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: strconv.FormatFloat(f, 'g', -1, 64)}
		default:
			node = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: text}
		}
		cand, err := d.targetCandidate(field, node)
		if err != nil {
			return nil, err
		}
		if err := autodsl.ValidateTargetBounds(cand); err != nil {
			return nil, fmt.Errorf("project: target_bounds: %v", err)
		}
		return node, nil
	}
	return nil, fmt.Errorf("project: %q is not a script-level field the meta pane edits", wire)
}

// SetScriptField writes a script-level key from the editor's text: parse
// through ParseScriptField (the F20 gate included), then the kernel's
// script-level SetField, then the standard re-check (diagnostics lines
// re-address the new bytes; the source pane follows through its hash).
func (d *Document) SetScriptField(wire, text string) error {
	v, err := d.ParseScriptField(wire, text)
	if err != nil {
		return err
	}
	if err := d.src.SetScriptField(wire, v); err != nil {
		return err
	}
	return d.changed()
}

// ClearScriptField removes a script-level key; the kernel's dotted path then
// removes an emptied parent block ("target:" with nothing left in it).
func (d *Document) ClearScriptField(wire string) error {
	if err := d.src.ClearScriptField(wire); err != nil {
		return err
	}
	return d.changed()
}

// ---------------------------------------------------------------------------
// template convenience (the scale card's entry; InspectTemplate is template.go)
// ---------------------------------------------------------------------------

// TemplateOf resolves the image reference a step searches for — `image:`, or
// `target:` when the step's find kind is image — against the document's base
// dir. ok is false when the step names no template at all, or names a ${}
// template (a dynamic path cannot be inspected; the lint calls it
// unresolved_template and the card says "not checked", never guesses).
func (d *Document) TemplateOf(r autodsl.Ref) (TemplateInfo, bool) {
	ref := ""
	if n := d.src.FieldNode(r, "image"); n != nil && n.Kind == yaml.ScalarNode {
		ref = n.Value
	}
	if ref == "" {
		if st, ok := autodsl.Resolve(d.script, r); ok && (st.Find == "image" || st.Type == "image") {
			if n := d.src.FieldNode(r, "target"); n != nil && n.Kind == yaml.ScalarNode {
				ref = n.Value
			}
		}
	}
	if ref == "" {
		return TemplateInfo{}, false
	}
	if strings.Contains(ref, "${") || strings.Contains(ref, "{{") {
		return TemplateInfo{Rel: ref}, false
	}
	return InspectTemplate(d.Dir, ref), true
}
