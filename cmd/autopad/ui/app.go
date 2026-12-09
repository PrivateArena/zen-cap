package ui

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"time"

	"autodsl"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/widget"
	"gioui.org/widget/material"
	selects "github.com/gunir/gio-select"

	"autopad/project"
)

// UI is the whole window: the frame, the theme, the event plumbing, and the
// state the UI owns per plan §6 — the selection Ref, the filter text, the
// collapsed palette groups, the scroll positions, the status line. The
// document owns the YAML; the config owns the persisted settings; the UI
// owns NOTHING that outlives the window except through them.
//
// The three scroll Lists are fields on purpose: a layout.List constructed
// inside a Layout function resets its Position every frame (plan §7;
// TestListsAreStoredOnUI proves the field version is the one laid out).
type UI struct {
	th  *material.Theme
	pal Palette

	// popups is the window's one menu slot: every selects.New ends in
	// .InLayer(&u.popups), which is what makes an enum menu exclusive and
	// lets Escape close it (see Layout's note on what F23 means in v0.2.1).
	popups selects.Layer

	cfg     *project.Config
	cfgPath string // where splits/theme persist; "" = do not persist
	ws      *project.Workspace
	doc     *project.Document

	sel       autodsl.Ref
	filter    string
	collapsed map[string]bool

	paletteList layout.List
	seqList     layout.List
	probList    layout.List

	// paletteUI / seqUI are the step-17/18 pane states: the structs are
	// declared in palette.go / sequence.go, the FRAME owns them so their
	// widgets and scroll bookkeeping survive across frames (one widget per
	// button, never a per-frame construction).
	paletteUI paletteState
	seqUI     sequenceState
	// inspUI / probUI / srcUI / metaUI are the step-19/20 pane states, held
	// on the frame for the same reason: the editor buffers, click maps and
	// scroll requests must survive across frames (one widget per row, never
	// a per-frame construction). Their types live in inspector.go,
	// problems.go, source.go and scriptmeta.go.
	inspUI inspectorState
	probUI problemsState
	srcUI  sourceState
	metaUI metaState
	// inspectorList/sourceList back the step-19/20 panes' scroll regions —
	// every scrollable region owns a field list (plan §7).
	inspectorList layout.List
	sourceList    layout.List

	// One overlay-scrollbar state per list field (scroll.go): the bars are
	// frame-owned for the same reason the lists are — a per-frame widget
	// would forget the drag and the idle clock every frame.
	paletteScroll scrollState
	seqScroll     scrollState
	probScroll    scrollState
	inspScroll    scrollState
	sourceScroll  scrollState

	status    string
	statusSev autodsl.Severity
	statusAt  time.Time

	captureW int // the scale card's "capture width you expect to run at" (step 19)

	// notes holds startup problems (config notes, workspace/document
	// errors). The newest is the status line; the list is the problems
	// pane's (step 20) starting content.
	notes []string

	// dialogs: state on the struct, drawn as Stacked overlays.
	pendingSave     bool // the F2 reflow confirm is up
	conflictOpen    bool // the ErrConflict reload/overwrite dialog is up
	reflowConfirmed bool // the operator already OK'd this document's reflow
	// pendingDelete is step 18's ✕ confirm (a step WITH children asks first,
	// same Stacked mechanism as the reflow card; Esc cancels). deleteTarget
	// is the row awaiting the answer.
	pendingDelete bool
	deleteTarget  autodsl.Ref

	// pendingForce is the Ctrl+Shift+S confirm card (finding 4). An Error is
	// meant to be something the engine truly refuses, so a false positive must
	// not brick the editor — but SaveForce is reached only through this card,
	// which counts the errors first.
	pendingForce bool
	// pendingSwitch is the document-switch guard (finding 3): the script the
	// operator asked for while unsaved work was open, remembered until they
	// answer Save-and-switch / Discard / Cancel. saveThen is the same target
	// owned by the "save first" answer, performed when the write succeeded.
	pendingSwitch *pendingDoc
	saveThen      *pendingDoc

	// wantFilterFocus is the INTENT set by "/"; step 17's filter widget
	// consumes it (focuses the editor and clears it).
	wantFilterFocus bool

	// tipSites is the tooltip manager's hover state, keyed by site id (the
	// *tipSite doubles as the event tag; chrome.go's tip documents it). The
	// map is bounded by the number of distinct ids in the program — field
	// wires and toolbar buttons — not by frames or rows.
	tipSites map[string]*tipSite

	// external-change poll (at most once per 2 s, plan §8):
	lastPoll time.Time

	// toolbar / dialog widgets (one owner: the frame; one widget per button
	// per dialog — a shared Clickable would answer for two buttons):
	newBtn, saveBtn, undoBtn, redoBtn                widget.Clickable
	zoomBtn                                          widget.Clickable
	reflowOKBtn, reflowCancelBtn                     widget.Clickable
	reloadBtn, overwriteBtn, conflictCancelBtn       widget.Clickable
	forceOKBtn, forceCancelBtn                       widget.Clickable
	switchSaveBtn, switchDiscardBtn, switchCancelBtn widget.Clickable

	// the two toolbar selects, built ONCE here (gio-select skill step 2):
	themeSel  *selects.Select
	scriptSel *selects.Select

	// focusTags lists every text input's event tag. The global key map
	// stands down (Ctrl+Z, Delete, "/") while one of them has the caret.
	// Steps 17/19 append their editor tags here.
	focusTags []event.Tag

	// the two split handles:
	splitPalette, splitInspector Splitter

	// lastPaneSize records the pane row's size during Layout; the overlay
	// test reads it to prove the status line never resizes the panes.
	lastPaneSize image.Point

	// keyTag owns the window-global key handler registration.
	keyTag struct{ _ byte }
}

// pollEvery is the external-change poll interval (plan: at most once per 2s,
// never every frame — the file read is real I/O).
const pollEvery = 2 * time.Second

// statusTTL is how long an informational status message lingers. Warnings
// and errors stay until Esc: a save refusal that fades away is a bug report
// that never happens.
const statusTTL = 8 * time.Second

// newScriptTemplate is what Ctrl+N writes: the smallest document the engine
// accepts (log needs no target) that still shows the shape of the format.
const newScriptTemplate = `name: untitled
steps:
  - action: log
    message: replace me
`

// New builds the window's UI. cfg is the loaded config (never nil — the
// caller falls back to project.DefaultConfig), cfgPath is where changes
// persist ("" disables persistence), ws may be nil: a workspace that failed
// to open is a status message, not a refused window (startup problems go to
// the status bar, never to os.Exit — the operator must always get a window
// they can read the error in).
func New(cfg *project.Config, cfgPath string, ws *project.Workspace) *UI {
	u := &UI{
		th:        newMaterialTheme(),
		cfg:       cfg,
		cfgPath:   cfgPath,
		ws:        ws,
		collapsed: map[string]bool{},
	}
	u.syncTheme(ResolveTheme(cfg.Theme))
	// Every scroll region in this window is a VERTICAL list. layout.List's
	// zero Axis is layout.Horizontal (layout/layout.go:69 — Horizontal is the
	// iota), so a List declared as a field and never configured lays its
	// rows out SIDE BY SIDE: the panes looked laid out (the headless tests
	// only assert that the stored List got laid out and that its Position
	// survives) while the real window put step #1, #2, #3 on one line.
	u.paletteList.Axis = layout.Vertical
	u.seqList.Axis = layout.Vertical
	u.probList.Axis = layout.Vertical
	u.inspectorList.Axis = layout.Vertical
	u.sourceList.Axis = layout.Vertical

	names := PaletteNames()
	items := make([]selects.Item, 0, len(names))
	for _, n := range names {
		items = append(items, selects.Item{Value: n, Label: n})
	}
	idx := 0
	for i, n := range names {
		if n == cfg.Theme {
			idx = i
		}
	}
	u.themeSel = selects.New(items, idx).InLayer(&u.popups)
	u.scriptSel = selects.New(nil, 0).InLayer(&u.popups)
	u.refreshScriptSel()

	switch {
	case ws == nil:
		u.setStatus("no automation directory — pass --dir; then open a script with --file", autodsl.SeverityError)
	default:
		u.setStatus("no script open — open a script with --file, or press Ctrl+N", autodsl.SeverityWarning)
	}
	return u
}

// SetDocument adopts an already-open document (selftest, tests, Open).
func (u *UI) SetDocument(d *project.Document) {
	u.doc = d
	u.sel = autodsl.Ref{}
	u.reflowConfirmed = false
	u.captureW = 0
	u.refreshScriptSel()
	u.setStatus("opened "+filepath.Base(d.Path), autodsl.SeverityInfo)
}

// Open loads path and adopts it; failures land in the status bar.
func (u *UI) Open(path string) error {
	d, err := project.OpenDocument(path, "")
	if err != nil {
		u.setStatus(fmt.Sprintf("open %s: %v", filepath.Base(path), err), autodsl.SeverityError)
		return err
	}
	u.SetDocument(d)
	return nil
}

// Note records a startup problem (a config note, a workspace error). The
// newest one becomes the status line; the list is what step 20's problems
// pane starts from.
func (u *UI) Note(msg string, sev autodsl.Severity) {
	u.notes = append(u.notes, msg)
	u.setStatus(msg, sev)
}

// Notes exposes the startup-problem list for the problems pane.
func (u *UI) Notes() []string { return u.notes }

// DocPath is the open script's path, or "". main.go uses it for the window
// title and the config's last_script (the config owns persistence; the UI
// only reports).
func (u *UI) DocPath() string {
	if u.doc == nil {
		return ""
	}
	return u.doc.Path
}

// refreshScriptSel rebuilds the toolbar's script entries ONLY when they
// differ (gio-select skill step 4: SetItems makes fresh click targets and
// eats an in-flight press).
func (u *UI) refreshScriptSel() {
	if u.ws == nil {
		return
	}
	sums, err := u.ws.Scripts()
	if err != nil {
		u.setStatus("workspace: "+err.Error(), autodsl.SeverityError)
		return
	}
	items := make([]selects.Item, 0, len(sums))
	for _, s := range sums {
		// ScriptSummary.File is already absolute (autodsl/scripts.go:85) —
		// joining it onto the workspace dir produced a doubled path that no
		// Open could find, and SetValueQuiet(doc.Path) could never match, so
		// the box could not even show which script was open.
		items = append(items, selects.Item{Value: s.File, Label: s.Name})
	}
	if sameItems(u.scriptSel.Items(), items) {
		return
	}
	u.scriptSel.SetItems(items)
	if u.doc != nil {
		u.scriptSel.SetValueQuiet(u.doc.Path)
	}
}

func sameItems(a, b []selects.Item) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Value != b[i].Value || a[i].Label != b[i].Label {
			return false
		}
	}
	return true
}

// selStyle maps the Palette to selects.Style once, then hangs the material
// theme on it (Style.Theme cannot come from a Palette — it is a pointer, not
// a colour). Every select draws with this.
func (u *UI) selStyle() selects.Style {
	st := selectStyle(u.pal)
	st.Theme = u.th
	return st
}

// ---------------------------------------------------------------------------
// state helpers the panes (steps 17–20) must use — do not invent a new path
// ---------------------------------------------------------------------------

// selectRef moves the selection. (The plan names this method `select`; `select` is a Go
// keyword and cannot be a method name — selectRef is the one deviation, and
// steps 17–20 must call THIS.) Panes call this; nothing else writes u.sel
// except the re-anchor paths below (ops, undo, reload).
func (u *UI) selectRef(r autodsl.Ref) { u.sel = r }

// do applies an undoable edit and re-selects the row it produced (the op's
// returned Ref, or the nearest surviving row). Every mutating pane goes
// through this: the UI never touches the node tree directly (plan §6).
// The error is the kernel's own message (already surfaced to the status
// line); callers that must distinguish success — step 17's palette, step
// 18's duplicate — append their success text only when do returns nil, so a
// refusal's reason is never overwritten by "inserted …".
func (u *UI) do(o project.Op) error {
	if err := u.doKeep(o); err != nil {
		return err
	}
	u.reselect(o.Target())
	return nil
}

// doKeep is do without the re-selection: the edit lands, the caret stays
// where the operator put it. The flush path uses this — after a click-away
// the selection is the OPERATOR's choice, and an edit committed to the row
// they just left must not drag the highlight back to it.
func (u *UI) doKeep(o project.Op) error {
	if u.doc == nil {
		msg := "no document open: " + o.Describe()
		u.setStatus(msg, autodsl.SeverityWarning)
		return errors.New(msg)
	}
	if err := u.doc.Apply(o); err != nil {
		u.setStatus(o.Describe()+": "+err.Error(), autodsl.SeverityError)
		return err
	}
	u.reselect(u.sel) // keep it, unless the row itself is gone
	return nil
}

// setStatus writes the status overlay line and stamps its time.
func (u *UI) setStatus(msg string, sev autodsl.Severity) {
	u.status, u.statusSev, u.statusAt = msg, sev, time.Now()
}

// reselect makes want the selection, or the nearest surviving row when it no
// longer exists. The order of the fallbacks is the promise (review finding
// 9): the sibling nearest the hole in the SAME list first — that is the row
// the operator was looking at, and the one deleteOp.Target() asks for — then
// the parent step that owns the list, then nothing. It deliberately does NOT
// fall through to "the last row of the document": deleting step #1 of a
// 40-step script used to jump the pane to #40.
func (u *UI) reselect(want autodsl.Ref) {
	if u.doc == nil {
		u.sel = autodsl.Ref{}
		return
	}
	rows := u.doc.Positions()
	best, bestDist := autodsl.Ref{}, -1
	for _, r := range rows {
		if r.Equal(want) {
			u.sel = r
			return
		}
		if r.Fn == want.Fn && r.Depth() == want.Depth() && sameParent(r, want) {
			if d := absInt(lastIndex(r) - lastIndex(want)); bestDist < 0 || d < bestDist {
				best, bestDist = r, d
			}
		}
	}
	if bestDist >= 0 {
		u.sel = best
		return
	}
	if p, ok := want.Parent(); ok && want.Depth() > 1 {
		for _, r := range rows {
			if r.Equal(p) { // the whole sibling list is gone: select the owner
				u.sel = p
				return
			}
		}
	}
	u.sel = autodsl.Ref{} // nothing left to select in this list
}

func sameParent(a, b autodsl.Ref) bool {
	pa, _ := a.Parent()
	pb, _ := b.Parent()
	return pa.Equal(pb)
}

func lastIndex(r autodsl.Ref) int {
	if len(r.Hops) == 0 {
		return -1
	}
	return int(r.Hops[len(r.Hops)-1].Index)
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// editorFocused reports whether any registered text input has the keyboard
// focus; the key map stands down for editor-owned keys while it does
// (plan §7: Delete belongs to the sequence only when no editor owns the
// key). Steps 17/19 append their editor tags to focusTags.
func (u *UI) editorFocused(gtx layout.Context) bool {
	for _, t := range u.focusTags {
		if gtx.Focused(t) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// update pass — events first, then the file poll (plan §7: Update before
// Layout, or a click is spent in the widget's own drain)
// ---------------------------------------------------------------------------

// Update runs the flush/reseed/event passes and the external-change poll. It
// returns true when something happened, and it also asks the router for the
// next frame it needs (scheduleRepaint) — the window must not wait for a
// mouse move to notice that the file changed on disk (review finding 7).
//
// THE ORDER IS LOAD-BEARING (findings 1, 2, 7):
//
//  1. flushInspectors — give the operator's uncommitted text back to the row
//     it was typed in, before anything may drop or re-seed that buffer;
//  2. syncInspectors / syncMeta — re-seed the panes from the document when
//     the document (or the row under the caret) moved;
//  3. updateInspector / updateMeta / the selects / the key map — drain this
//     frame's events into the widgets (widget.Editor.Layout drains its own
//     queue, so a pane that waited for the draw pass would eat the
//     ChangeEvent/SubmitEvent before the commit code ever saw it);
//  4. the file poll;
//  5. scheduleRepaint.
func (u *UI) Update(gtx layout.Context) bool {
	changed := false
	u.flushInspectors()
	u.syncInspectors()
	if u.updateInspector(gtx) {
		changed = true
	}
	u.syncMeta()
	if u.updateMeta(gtx) {
		changed = true
	}
	u.updateProblemSelection()
	if u.themeSel.Update(gtx) {
		name := u.themeSel.Selected().Value
		if name != "" && name != u.cfg.Theme {
			u.cfg.Theme = name
			u.syncTheme(ResolveTheme(name))
			u.saveConfig()
			changed = true
		}
	}
	if u.scriptSel.Update(gtx) {
		path := u.scriptSel.Selected().Value
		if path != "" && (u.doc == nil || u.doc.Path != path) {
			// A document switch discards the open undo stack and every unsaved
			// edit, so it goes through the guard (finding 3): on a dirty
			// document this asks first and the select is moved back.
			if u.requestSwitch(path, false) {
				changed = true
			}
		}
	}
	if u.handleKeys(gtx) {
		changed = true
	}
	// External-change poll: at most once per pollEvery, never every frame.
	// (gtx.Now is the zero time in the synthetic test gtx, so this branch
	// never fires there — which is what headless tests want; the poll is
	// nevertheless reached on a real window because scheduleRepaint wakes the
	// loop at lastPoll+pollEvery.)
	if u.doc != nil && !gtx.Now.IsZero() &&
		(u.lastPoll.IsZero() || gtx.Now.Sub(u.lastPoll) >= pollEvery) {
		u.lastPoll = gtx.Now
		ext, err := u.doc.ExternalChange()
		switch {
		case err != nil:
			u.setStatus("checking the file: "+err.Error(), autodsl.SeverityError)
		case ext && !u.doc.Dirty():
			// Clean: follow the disk (plan §6's Clean → Reload edge; Reload
			// cleared the undo stack, Align re-anchored the selection, and the
			// generation bump re-seeds every editor).
			sel, err := u.doc.Reload(u.sel)
			if err != nil {
				u.setStatus("reload: "+err.Error(), autodsl.SeverityError)
			} else {
				u.sel = sel
				u.refreshScriptSel()
				u.setStatus("the file changed on disk; reloaded (undo cleared)", autodsl.SeverityInfo)
			}
		case ext:
			// Dirty: never destroy the operator's edits behind their back.
			// The save path surfaces the conflict and offers the choice.
			u.setStatus("the file changed on disk while you have unsaved edits — Save will report a conflict", autodsl.SeverityWarning)
		}
		changed = true
	}
	// Informational messages expire; warnings and errors do not. An expiring
	// message is a visual change with no event behind it, so it counts.
	if u.status != "" && u.statusSev == autodsl.SeverityInfo && !u.statusAt.IsZero() {
		if time.Since(u.statusAt) >= statusTTL {
			u.status = ""
			changed = true
		}
	}
	u.scheduleRepaint(gtx, changed)
	return changed
}

// scheduleRepaint is the answer to "who asks for the next frame" (finding 7).
// Gio's mechanism is a command, not an op: gtx.Execute(op.InvalidateCmd{})
// redraws now, op.InvalidateCmd{At: when} redraws at a moment the app chose
// (op/op.go:98, io/input/router.go:562; the window turns At into a timer —
// app/window.go:357). Two things need it:
//
//   - anything this pass changed (a status line, a selection, a commit's
//     re-check) must be drawn without waiting for the operator to touch the
//     mouse, and
//   - the external-change poll must fire on an IDLE window: the next poll is
//     scheduled at lastPoll+pollEvery, so an agent rewriting the file is
//     noticed within two seconds whether or not anyone is at the keyboard.
//
// The poll is scheduled FIRST so that a pass which also changed state (and
// therefore wants an immediate frame) still records the poll deadline: the
// router keeps the EARLIEST pending wakeup, and the immediate one wins for
// this frame while the timer for the next poll is re-armed by the following
// pass.
func (u *UI) scheduleRepaint(gtx layout.Context, changed bool) {
	if u.doc != nil {
		next := u.lastPoll.Add(pollEvery)
		if u.lastPoll.IsZero() {
			next = gtx.Now // no poll has run yet: ask for the next frame to do it
		}
		gtx.Execute(op.InvalidateCmd{At: next})
	}
	if changed {
		gtx.Execute(op.InvalidateCmd{})
	}
}

// ---------------------------------------------------------------------------
// key map (plan §7): Ctrl+S, Ctrl+Z, Ctrl+Y, Ctrl+N, Ctrl+=/Ctrl+-/Ctrl+0,
// Alt+↑/↓, Delete, "/", Esc. Nothing else — the plan's list plus the text-size
// chords (zoom.go).
// ---------------------------------------------------------------------------

func (u *UI) keyFilters() []event.Filter {
	return append([]event.Filter{
		key.Filter{Name: "S", Required: key.ModCtrl},
		// Ctrl+Alt+S needs its OWN filter: key matching REJECTS extra
		// modifiers (io/input/key.go, Matching), so Required:ModCtrl alone
		// never sees the Alt combination.
		key.Filter{Name: "S", Required: key.ModCtrl, Optional: key.ModAlt},
		// Ctrl+Shift+S is the save-anyway card (finding 4); Shift is not in
		// the two filters above, and matching REJECTS unlisted modifiers.
		key.Filter{Name: "S", Required: key.ModCtrl | key.ModShift},
		key.Filter{Name: "Z", Required: key.ModCtrl},
		key.Filter{Name: "Y", Required: key.ModCtrl},
		key.Filter{Name: "N", Required: key.ModCtrl},
		key.Filter{Name: key.NameUpArrow, Required: key.ModAlt},
		key.Filter{Name: key.NameDownArrow, Required: key.ModAlt},
		key.Filter{Name: key.NameDeleteForward},
		key.Filter{Name: key.NameDeleteBackward},
		key.Filter{Name: "/"},
		key.Filter{Name: key.NameEscape},
	},
		// The text-size chords (Ctrl with = + - _ 0, both spellings of each pair)
		// are listed once, in zoom.go, where their handler lives.
		zoomFilters()...,
	)
}

// handleKeys drains the key queue and acts. Passing the filters here is also
// what asks the router for those events (gioui v0.10.1: gtx.Event registers
// the filter AND drains; the filters are re-declared every frame).
func (u *UI) handleKeys(gtx layout.Context) bool {
	event.Op(gtx.Ops, &u.keyTag)
	acted := false
	for {
		e, ok := gtx.Event(u.keyFilters()...)
		if !ok {
			break
		}
		ke, ok := e.(key.Event)
		if !ok || ke.State != key.Press {
			continue
		}
		if u.handleKey(gtx, ke) {
			acted = true
		}
	}
	return acted
}

func (u *UI) handleKey(gtx layout.Context, ke key.Event) bool {
	switch ke.Name {
	case "S":
		if ke.Modifiers.Contain(key.ModCtrl) {
			if ke.Modifiers.Contain(key.ModAlt) {
				u.toggleSourcePane() // Ctrl+Alt+S: the source dock, persisted in cfg
				return true
			}
			if ke.Modifiers.Contain(key.ModShift) {
				// Ctrl+Shift+S: the escape hatch. The first press ASKS (and
				// counts the errors); the card's answer is what writes.
				if u.pendingForce {
					u.confirmForceSave()
				} else {
					u.requestForceSave()
				}
				return true
			}
			u.save()
			return true
		}
	case "Z":
		if ke.Modifiers.Contain(key.ModCtrl) && !u.editorFocused(gtx) {
			u.undo() // while a field has the caret, Ctrl+Z is the field's own undo
			return true
		}
	case "Y":
		if ke.Modifiers.Contain(key.ModCtrl) {
			u.redo()
			return true
		}
	case "N":
		if ke.Modifiers.Contain(key.ModCtrl) {
			u.newScript()
			return true
		}
	case key.NameUpArrow:
		if ke.Modifiers.Contain(key.ModAlt) {
			u.moveSel(-1)
			return true
		}
	case key.NameDownArrow:
		if ke.Modifiers.Contain(key.ModAlt) {
			u.moveSel(1)
			return true
		}
	case key.NameDeleteForward, key.NameDeleteBackward:
		if !ke.Modifiers.Contain(key.ModCtrl) && !u.editorFocused(gtx) {
			// The sequence pane owns Delete when no editor has the caret
			// (plan §7). The row-actions ✕ (step 18) is the pointer path.
			if u.doc != nil && !u.sel.IsZero() {
				u.do(project.NewDeleteOp(u.sel))
			}
			return true
		}
	case "/":
		if !u.editorFocused(gtx) {
			u.wantFilterFocus = true // step 17's filter widget consumes it
			return true
		}
	case key.NameEscape:
		switch {
		case u.popups.Showing():
			u.popups.Clear() // the menu owns Escape first (gio-select skill step 7)
		case u.pendingSave:
			u.pendingSave = false
		case u.pendingForce:
			u.pendingForce = false
		case u.pendingSwitch != nil:
			u.cancelSwitch()
		case u.conflictOpen:
			u.conflictOpen = false
		case u.pendingDelete:
			u.cancelDelete() // step 18's ✕ confirm: Esc is the safe answer
		default:
			u.status = ""
		}
		return true
	default:
		// The text-size chords: Ctrl with = + - _ 0. NO editorFocused() gate: a
		// Ctrl+chord is not something a text field swallows, and a field too small
		// to read is the reason the operator reaches for them. The NAMES live in
		// zoomFor (ui/zoom.go) — the switch does not repeat the list, which is what
		// keeps registration, routing and mapping one fact in one place
		// (TestEveryZoomChordIsRegisteredAndMapped walks zoomKeys through here).
		//
		// The modifier test is EQUALITY, not Contain: the router already rejects
		// Ctrl+Alt+= (io/input/key.go, Matching), and repeating the rule here means
		// the handler and the filter can never disagree about whose chord it is.
		if ke.Modifiers == key.ModCtrl || ke.Modifiers == key.ModCtrl|key.ModShift {
			if _, ok := zoomFor(ke.Name); ok {
				return u.handleZoomKey(ke.Name)
			}
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// commands
// ---------------------------------------------------------------------------

// save is Ctrl+S / the Save button. The FIRST save of a document whose
// ReflowNotes() is non-empty asks first (plan F2: the reflow is one-way; the
// operator sees what moves before the bytes do).
//
// A clean document writes NOTHING: the file's bytes already are what the
// editor holds, and re-renaming it would bump the mtime and make the operator
// (and every watcher that does watch scripts) believe something changed
// (finding 13).
func (u *UI) save() {
	if u.doc == nil {
		u.setStatus("save: no document open", autodsl.SeverityWarning)
		return
	}
	if u.pendingSave {
		return // the confirm is already up
	}
	if !u.doc.Dirty() {
		u.setStatus("nothing to save — "+filepath.Base(u.doc.Path)+" is on disk as it stands", autodsl.SeverityInfo)
		return
	}
	if !u.reflowConfirmed && len(u.doc.ReflowNotes()) > 0 {
		u.pendingSave = true
		return
	}
	u.doSave(false)
}

// requestForceSave is Ctrl+Shift+S: the escape hatch for a diagnostic the
// operator knows is wrong (plan §5: "if a rule ever fires on a working
// script, it is a bug in the rule"). With no errors it is an ordinary save;
// with errors it asks first, by count, and only the confirm reaches
// Document.SaveForce.
func (u *UI) requestForceSave() {
	if u.doc == nil {
		u.setStatus("save: no document open", autodsl.SeverityWarning)
		return
	}
	if n := len(u.doc.Diags().Errors()); n > 0 {
		u.pendingForce = true
		u.setStatus(fmt.Sprintf("%d error diagnostic(s): Ctrl+Shift+S again to confirm the save anyway", n), autodsl.SeverityWarning)
		return
	}
	u.save()
}

// confirmForceSave / cancelForceSave are the force card's two answers.
func (u *UI) confirmForceSave() {
	u.pendingForce = false
	if u.doc == nil {
		return
	}
	if err := u.doc.SaveForce(); err != nil {
		u.handleSaveError(err)
		return
	}
	u.afterSave()
}

func (u *UI) cancelForceSave() { u.pendingForce = false }

// doSave writes. overwrite is the conflict dialog's answer (SaveOverwrite —
// the error-diagnostic gate stays ON, plan E3); the force path is
// confirmForceSave above, the only caller of Document.SaveForce.
func (u *UI) doSave(overwrite bool) {
	var err error
	if overwrite {
		err = u.doc.SaveOverwrite()
	} else {
		err = u.doc.Save()
	}
	if err == nil {
		u.afterSave()
		return
	}
	u.handleSaveError(err)
}

// afterSave is what a write that happened does: refresh the toolbar, say so,
// and perform a document switch that was waiting on this save.
func (u *UI) afterSave() {
	u.refreshScriptSel()
	u.setStatus("saved "+filepath.Base(u.doc.Path), autodsl.SeverityInfo)
	if next := u.saveThen; next != nil {
		u.saveThen = nil
		u.switchTo(next)
	}
}

// handleSaveError is the refusal face of both save paths.
func (u *UI) handleSaveError(err error) {
	switch {
	case errors.Is(err, project.ErrConflict):
		u.conflictOpen = true // Reload / Overwrite / Cancel, drawn by dialogOverlay
	default:
		// Verbatim, in the error colour, NO retry (plan: an Encode() error
		// means the kernel produced bytes it cannot write back — F9's
		// backstop). A save refusal already names the count and first code
		// (project.save's message).
		u.setStatus(err.Error(), autodsl.SeverityError)
	}
}

func (u *UI) undo() {
	if u.doc == nil {
		return
	}
	if err := u.doc.Undo(); err != nil {
		u.setStatus("undo: "+err.Error(), autodsl.SeverityWarning)
		return
	}
	u.reselect(u.sel)
}

func (u *UI) redo() {
	if u.doc == nil {
		return
	}
	if err := u.doc.Redo(); err != nil {
		u.setStatus("redo: "+err.Error(), autodsl.SeverityWarning)
		return
	}
	u.reselect(u.sel)
}

// newScript is Ctrl+N and the New button. On a dirty document it goes
// through the same guard as the toolbar select (finding 3), and it reuses a
// template nobody has touched yet instead of stacking another
// `name: untitled` file in the automation directory (finding 13).
func (u *UI) newScript() {
	if u.ws == nil {
		u.setStatus("new: no automation directory open (pass --dir)", autodsl.SeverityError)
		return
	}
	if u.doc != nil && u.doc.Dirty() {
		u.requestSwitch("", true)
		return
	}
	if p := u.untouchedUntitled(); p != "" {
		if u.doc != nil && u.doc.Path == p {
			u.setStatus(filepath.Base(p)+" is the empty new script already — edit it, or save it under a real name first", autodsl.SeverityInfo)
			return
		}
		u.Open(p)
		return
	}
	u.newScriptNow()
}

// newScriptNow writes the template and opens it. No guard, no reuse: this is
// the path the caller has already decided on.
func (u *UI) newScriptNow() {
	path, err := u.ws.NewPath("untitled")
	if err != nil {
		u.setStatus("new: "+err.Error(), autodsl.SeverityError)
		return
	}
	if err := os.WriteFile(path, []byte(newScriptTemplate), 0o644); err != nil {
		u.setStatus("new: "+err.Error(), autodsl.SeverityError)
		return
	}
	u.Open(path)
}

// untouchedUntitled is the path of a script in the workspace that is still
// byte-for-byte the template Ctrl+N writes, "" when there is none. The open
// document is judged by its dirty flag (its buffer is the truth, not the file
// it was saved from); a closed candidate is read back — through autodsl.
// ReadFile, the same bounded read every other path in this program uses
// (AGENTS.md: a 4 GiB file in automations/ is a thing that happens).
func (u *UI) untouchedUntitled() string {
	if u.ws == nil {
		return ""
	}
	ents, err := os.ReadDir(u.ws.Dir)
	if err != nil {
		return ""
	}
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "untitled") || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		p := filepath.Join(u.ws.Dir, name)
		if u.doc != nil && u.doc.Path == p {
			if u.doc.Dirty() {
				continue
			}
			return p
		}
		data, err := autodsl.ReadFile(p)
		if err != nil {
			continue
		}
		if string(data) == newScriptTemplate {
			return p
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// the document-switch guard (finding 3)
// ---------------------------------------------------------------------------

// pendingDoc is a remembered switch target: a script path to open, or ""
// for "create the next untitled script".
type pendingDoc struct{ path string }

// requestSwitch is the one door to another document. A dirty document is
// never dropped on one click: the operator is asked Save-and-switch /
// Discard / Cancel, and the toolbar select is moved back to the script that
// stayed open so the box never lies about what is loaded. It returns true
// when the frame has to be redrawn for it (the card went up, or the switch
// happened).
func (u *UI) requestSwitch(path string, isNew bool) bool {
	target := &pendingDoc{path: path}
	if isNew {
		target.path = ""
	}
	if !isNew && u.doc != nil && u.doc.Path == path {
		return false // the select answered with the script already open
	}
	if u.doc != nil && u.doc.Dirty() {
		u.pendingSwitch = target
		u.setStatus(filepath.Base(u.doc.Path)+" has unsaved edits — save them, throw them away, or cancel",
			autodsl.SeverityWarning)
		u.revertScriptSel()
		return true
	}
	u.switchTo(target)
	return true
}

// switchTo performs a remembered switch. "Save and switch" arrives here only
// after the write actually happened (afterSave), so no save failure can
// silently discard the work.
func (u *UI) switchTo(d *pendingDoc) {
	u.pendingSwitch = nil
	if d == nil {
		return
	}
	if d.path == "" {
		if u.ws != nil {
			u.newScriptNow()
		}
		return
	}
	u.Open(d.path)
}

// confirmSwitchSave is the card's first answer: save (through every gate
// Ctrl+S passes, the reflow confirm included) and only then switch.
func (u *UI) confirmSwitchSave() {
	next := u.pendingSwitch
	u.pendingSwitch = nil
	if next == nil || u.doc == nil {
		return
	}
	if !u.doc.Dirty() {
		u.switchTo(next)
		return
	}
	u.saveThen = next
	u.save()
	if u.saveThen == next && !u.pendingSave && !u.conflictOpen && (u.doc == nil || u.doc.Dirty()) {
		// The save refused: the switch is off, the work stays on screen.
		u.saveThen = nil
		u.revertScriptSel()
	}
}

// discardSwitch is the card's second answer: throw the unsaved edits away on
// purpose, which is the only way the operator loses them.
func (u *UI) discardSwitch() {
	next := u.pendingSwitch
	u.pendingSwitch = nil
	u.switchTo(next)
}

// cancelSwitch is the card's safe answer: nothing moves, the select box is
// told the truth again.
func (u *UI) cancelSwitch() {
	u.pendingSwitch = nil
	u.revertScriptSel()
}

// revertScriptSel re-seeds the toolbar select from the document that is
// really open (SetValueQuiet never marks a user choice, so this cannot
// re-trigger the switch).
func (u *UI) revertScriptSel() {
	if u.doc != nil {
		u.scriptSel.SetValueQuiet(u.doc.Path)
	}
}

// moveSel is Alt+↑ / Alt+↓: reorder the selection against its previous /
// next sibling in the SAME list (plan D7). The flat row list is pre-order,
// so the nearest row at the same depth with the same parent — skipping
// subtrees — is the sibling.
func (u *UI) moveSel(delta int) {
	if u.doc == nil || u.sel.IsZero() {
		return
	}
	rows := u.doc.Positions()
	at := -1
	for i, r := range rows {
		if r.Equal(u.sel) {
			at = i
			break
		}
	}
	if at < 0 {
		return
	}
	depth := u.sel.Depth()
	for i := at + delta; i >= 0 && i < len(rows); i += delta {
		r := rows[i]
		if r.Depth() < depth {
			break // left the enclosing list entirely
		}
		if r.Depth() == depth && sameParent(r, u.sel) {
			u.do(project.NewMoveOp(u.sel, r))
			return
		}
	}
}

// saveConfig persists cfg (splits, theme, font zoom) after a user change. A
// failure is said out loud and returned, because a caller that is about to
// report SUCCESS (announceZoom) must not overwrite the error with its own
// message; callers that do not report anything ignore the value.
func (u *UI) saveConfig() error {
	if u.cfgPath == "" {
		return nil // nothing to write to (--selftest, a headless test)
	}
	if err := u.cfg.Save(u.cfgPath); err != nil {
		u.setStatus("could not save the config: "+err.Error(), autodsl.SeverityError)
		return err
	}
	return nil
}

// ---------------------------------------------------------------------------
// layout
// ---------------------------------------------------------------------------

// Layout draws one frame: theme first (the only syncTheme call site), then
// background / frame / status-overlay / dialogs.
//
// On "wrap everything in popups" (plan F23): selects.Layer in gio-select
// v0.2.1 has NO Layout method — it is an exclusivity slot, not a wrapper.
// An enum menu escapes its pane because Select.Layout records it into an op
// macro deferred to the end of the frame (popup.go) — the frame's job is
// (a) every select built .InLayer(&u.popups), done in New, and (b) drawing
// every select inside this op stream, which the pane functions do.
// TestEverySelectIsInLayer pins (a).
func (u *UI) Layout(gtx layout.Context) layout.Dimensions {
	gtx.Metric = zoomed(gtx.Metric, u.cfg.FontZoom)
	u.syncTheme(ResolveTheme(u.cfg.Theme))
	return layout.Stack{}.Layout(gtx,
		layout.Expanded(u.background),
		layout.Expanded(u.frame),
		layout.Stacked(u.statusOverlay),
		layout.Stacked(u.dialogOverlay),
	)
}

func (u *UI) background(gtx layout.Context) layout.Dimensions {
	// MAX, not MIN: as a Stack.Expanded child the minimum constraints are
	// the size of the biggest Stacked child (the status strip, a dialog),
	// never the window. Filling MIN left the page around the pane cards
	// UNPAINTED — the X11 window's own white showed through, and a
	// too-narrow status strip then looked like "a stray empty field box"
	// on a screenshot (measured: the toolbar band, the strip band and the
	// 6dp split gutters rendered white on the dark theme).
	size := image.Point{X: gtx.Constraints.Max.X, Y: gtx.Constraints.Max.Y}
	paint.FillShape(gtx.Ops, u.pal.Bg, clip.Rect{Max: size}.Op())
	return layout.Dimensions{Size: size}
}

func (u *UI) frame(gtx layout.Context) layout.Dimensions {
	cols := []layout.FlexChild{
		layout.Rigid(u.toolbar),
		layout.Flexed(1, u.paneRow),
		layout.Rigid(u.problemsDock),
	}
	if u.cfg.SourcePaneOpen {
		cols = append(cols, layout.Rigid(u.sourceDock))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, cols...)
}

// toolbar is the redesigned top line: a left group of ghost buttons (New /
// Save / Undo / Redo — Save is the only accented one, and only while the
// document is dirty), a hairline, then the theme and script selects under
// SectionTitle micro-labels; the right side is the filter, styled as a Field
// with a magnifier. The Ctrl+… accelerators left the labels (the bar stopped
// reading as code): they live in the buttons' tooltips and the README table.
func (u *UI) toolbar(gtx layout.Context) layout.Dimensions {
	p := &u.paletteUI
	p.init()
	// The filter editor lives in the toolbar now (the palette pane keeps the
	// widget); its keystrokes are drained here, before any pane reads u.filter.
	if _, ok := p.filterEd.Update(gtx); ok {
		u.filter = p.filterEd.Text()
	}
	if !p.filterRegistered {
		u.focusTags = append(u.focusTags, p.filterEd)
		p.filterRegistered = true
	}
	dirty := u.doc != nil && u.doc.Dirty()
	canUndo := u.doc != nil && u.doc.CanUndo()
	canRedo := u.doc != nil && u.doc.CanRedo()
	return layout.Inset{Top: Space.XS, Bottom: Space.XS, Left: Space.SM, Right: Space.SM}.Layout(gtx,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(u.ghostButton(&u.newBtn, "New", "", "New script \u2014 Ctrl+N", true, u.newScript)),
				layout.Rigid(layout.Spacer{Width: Space.XXS}.Layout),
				layout.Rigid(u.primaryButton(&u.saveBtn, "Save", "Save \u2014 Ctrl+S (Ctrl+Shift+S saves anyway)", dirty, u.save)),
				layout.Rigid(layout.Spacer{Width: Space.XXS}.Layout),
				layout.Rigid(u.ghostButton(&u.undoBtn, "Undo", "", "Undo \u2014 Ctrl+Z (the field's own undo while a box has the caret)", canUndo, u.undo)),
				layout.Rigid(layout.Spacer{Width: Space.XXS}.Layout),
				layout.Rigid(u.ghostButton(&u.redoBtn, "Redo", "", "Redo \u2014 Ctrl+Y", canRedo, u.redo)),
				layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
				layout.Rigid(u.hairlineSep),
				layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
				layout.Rigid(u.microSelect("THEME", u.themeSel)),
				layout.Rigid(layout.Spacer{Width: Space.MD}.Layout),
				layout.Rigid(u.microSelect("SCRIPT", u.scriptSel)),
				layout.Rigid(layout.Spacer{Width: Space.MD}.Layout),
				layout.Rigid(u.docBadge),
				layout.Flexed(1, flexedSpace),
				layout.Rigid(u.zoomReadout),
				layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
				layout.Rigid(u.filterField),
			)
		})
}

// microSelect stacks a SectionTitle-style label above a select wrapped in
// the SAME field box a text editor wears (fieldBox): one FieldLine border,
// FieldRadius, Field face, FieldHeight. The width is the select's own (a
// toolbar is a row of compact controls, not a form), and the accent ring
// lights while the menu is open — the select's equivalent of a focused
// field. The title stays the SectionTitle caps above the box.
func (u *UI) microSelect(title string, sel *selects.Select) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return u.sectionTitle(title).Layout(gtx)
			}),
			layout.Rigid(layout.Spacer{Height: 2}.Layout),
			layout.Rigid(u.fieldBox("", centeredV(sel.LayoutFunc(u.selStyle())), "", "", sel.IsOpen())),
		)
	}
}

// docBadge is the open file's name with a dirty dot \u2014 the title the operator
// needs to trust, in Mono, next to a select that shows the human name.
func (u *UI) docBadge(gtx layout.Context) layout.Dimensions {
	if u.doc == nil {
		return layout.Dimensions{}
	}
	name := filepath.Base(u.doc.Path)
	if u.doc.Dirty() {
		name += " \u25cf"
	}
	return u.lblMono(name, SizeMeta, u.pal.Muted).Layout(gtx)
}

// filterField is the toolbar's search box: a Field with a magnifier. "/"
// focuses it (the intent set in the key map lands here).
func (u *UI) filterField(gtx layout.Context) layout.Dimensions {
	pal := u.pal
	p := &u.paletteUI
	if u.wantFilterFocus {
		gtx.Execute(key.FocusCmd{Tag: p.filterEd})
		u.wantFilterFocus = false
	}
	focused := gtx.Focused(p.filterEd)
	ed := material.Editor(u.th, p.filterEd, "filter actions")
	ed.TextSize = SizeBody
	ed.Color = pal.Fg
	ed.HintColor = pal.Muted
	ed.SelectionColor = pal.Selected()
	return u.fieldBox("", func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(u.magnifier(pal.Muted)),
			layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min = image.Point{}
				gtx.Constraints.Max.X = gtx.Dp(160)
				return ed.Layout(gtx)
			}),
		)
	}, "", "", focused)(gtx)
}

// pendingClick is the poll half of a rule this file used to have backwards.
//
// widget.Clickable.Layout starts by draining its own event queue and keeps
// none of what it finds (gioui v0.10.1 widget/button.go:82-88; gioui's own
// material/doc.go and widget/example_test.go poll BEFORE the Layout for
// exactly this reason). So `if b.Clicked(gtx)` written after the widget's
// Layout can never return true — and every clickable in this program was
// written that way, which is the mechanism behind the review's finding 8
// ("pointer input could not be made to work headlessly; verify on the
// desktop"). It would not have worked on the desktop either: no pointer click
// in the palette, the sequence pane, the footer strip, the problems dock, the
// dialogs or the toolbar could ever have fired.
//
// Poll first, act after. TestPointerClickReachesTheAction is the guard, and it
// drives a real synthetic press through the input router, not a method call.
func pendingClick(b *widget.Clickable, gtx layout.Context) bool {
	return b.Clicked(gtx)
}

// flexedSpace is the spacer half of a Flexed child, and the whole job of a
// spacer is to REPORT THE BOX IT WAS HANDED. Flex advances its cursor by each
// child's RETURNED size (layout/flex.go: `sz := f.Axis.Convert(dims.Size).X;
// size += sz`), so a spacer that answers the zero Dimensions leaves everything
// after it at the START of the axis. That is how the status line — "a column
// whose head flexes away", pinned to the bottom on paper — was painted over
// the toolbar in the real window, and how the toolbar's filter read-out failed
// to move to the right edge. Found on a screenshot of the running window; the
// headless tests could see neither, because both check sizes, not positions.
func flexedSpace(gtx layout.Context) layout.Dimensions {
	return layout.Dimensions{Size: gtx.Constraints.Min}
}

// paneRow is the §7 row: PALETTE | split | SEQUENCE | split | INSPECTOR.
func (u *UI) paneRow(gtx layout.Context) layout.Dimensions {
	total := gtx.Constraints.Max.X
	if total <= 0 {
		total = gtx.Constraints.Min.X
	}
	palW := int(clampFraction(u.cfg.Splits.Palette) * float64(total))
	insW := int(clampFraction(u.cfg.Splits.Inspector) * float64(total))
	// The handles need the WINDOW width to turn a pixel drag into a fraction;
	// they never reach cfg — they move the *float64 they are handed.
	u.splitPalette.Width = total
	u.splitInspector.Width = total
	u.splitPalette.Pal = u.pal
	u.splitInspector.Pal = u.pal

	dims := layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
		layout.Rigid(widthBox(palW, u.palettePane)),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return u.splitPalette.Layout(gtx, &u.cfg.Splits.Palette)
		}),
		layout.Flexed(1, u.sequencePane),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return u.splitInspector.Layout(gtx, &u.cfg.Splits.Inspector)
		}),
		layout.Rigid(widthBox(insW, u.inspectorPane)),
	)
	u.lastPaneSize = dims.Size
	if u.splitPalette.JustReleased || u.splitInspector.JustReleased {
		u.splitPalette.JustReleased = false
		u.splitInspector.JustReleased = false
		u.saveConfig() // persisted on RELEASE only, never mid-drag
	}
	return dims
}

// widthBox constrains a pane to w px wide and lets it fill the row height.
func widthBox(w int, wd func(layout.Context) layout.Dimensions) layout.Widget {
	if w < 0 {
		w = 0
	}
	return func(gtx layout.Context) layout.Dimensions {
		mw := gtx.Constraints.Max.X
		if w < mw {
			mw = w
		}
		gtx.Constraints.Min.X = mw
		gtx.Constraints.Max.X = mw
		gtx.Constraints.Min.Y = gtx.Constraints.Max.Y
		return wd(gtx)
	}
}

// ---------------------------------------------------------------------------
// status overlay + dialogs — layout.Stacked, never a rigid Flex child
// ---------------------------------------------------------------------------

// statusOverlay is the redesigned status bar: a 22dp strip on the page
// colour with a top hairline, the message left in Body, and the severity as
// a coloured pill on the right. A warning or error tints the WHOLE strip —
// a save refusal must not be something you can miss by looking at the wrong
// corner. It stays a layout.Stacked child: the strip OVERLAYS the panes, it
// never pushes them (the skill's rule; TestStatusOverlayDoesNotResizePanes).
func (u *UI) statusOverlay(gtx layout.Context) layout.Dimensions {
	if u.status == "" {
		return layout.Dimensions{}
	}
	pal := u.pal
	msg := u.status
	col := u.severityColor(u.statusSev)
	stripBg := pal.Bg
	if u.statusSev != autodsl.SeverityInfo {
		stripBg = pal.StripWash(col) // the notice tint: the pair the contract test measures
	}
	content := func(gtx layout.Context) layout.Dimensions {
		l := trunc(u.lblBody(msg, u.severityInk(u.statusSev)), 1)
		pill := func(gtx layout.Context) layout.Dimensions {
			name := u.statusSev.String()
			if u.statusSev == autodsl.SeverityInfo {
				name = "info"
			}
			return u.chip(gtx, name, col, pal.PillWash(col))
		}
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.X = 0
				d := l.Layout(gtx)
				// the message cell reports its FULL allocation: that is what
				// pins the severity pill to the right edge (message left,
				// pill right — the strip reads as a bar, not a label)
				d.Size.X = gtx.Constraints.Max.X
				return d
			}),
			layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
			layout.Rigid(pill),
			layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
		)
	}
	// The strip is the WHOLE window width even when the message is three
	// words long: the Flexed head reports the full width back (the strip is
	// a bar, not a label), and the statusOverlay Stack child then fills and
	// paints the page-wide band it is. Message left, severity pill right,
	// nothing else.
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			d := flexedSpace(gtx)
			d.Size.X = gtx.Constraints.Max.X
			return d
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			// the band spans the WINDOW: Min.X = Max.X so the wash and the
			// hairline reach the right edge whatever the message measures
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return paintBehind(gtx, 0, stripBg, func(gtx layout.Context) layout.Dimensions {
				dims := layout.Inset{Top: Space.XS, Bottom: Space.XS}.Layout(gtx, content)
				dims.Size.X = gtx.Constraints.Max.X
				paintRect(gtx, image.Rect(0, 0, gtx.Constraints.Max.X, gtx.Dp(1)), pal.PaneLine)
				return dims
			})
		}),
	)
}

func (u *UI) severityColor(s autodsl.Severity) color.NRGBA {
	switch s {
	case autodsl.SeverityError:
		return u.pal.Error
	case autodsl.SeverityWarning:
		return u.pal.Warn
	default:
		return u.pal.Accent
	}
}

// severityInk is the label colour ON the tinted strip. The chip is
// Tint(col,40) behind a label in the state colour itself — the pair the
// contract test measures on the painted surface.
func (u *UI) severityInk(s autodsl.Severity) color.NRGBA {
	switch s {
	case autodsl.SeverityError:
		return u.pal.Error
	case autodsl.SeverityWarning:
		return u.pal.Warn
	default:
		return u.pal.Fg
	}
}

func (u *UI) dialogOverlay(gtx layout.Context) layout.Dimensions {
	if !u.pendingSave && !u.conflictOpen && !u.pendingDelete && !u.pendingForce && u.pendingSwitch == nil {
		return layout.Dimensions{}
	}
	return layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			size := image.Point{X: gtx.Constraints.Min.X, Y: gtx.Constraints.Min.Y}
			paint.FillShape(gtx.Ops, u.pal.Scrim, clip.Rect{Max: size}.Op())
			return layout.Dimensions{Size: size}
		}),
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			switch {
			case u.pendingSave:
				return u.reflowDialog(gtx)
			case u.pendingForce:
				return u.forceSaveDialog(gtx)
			case u.pendingSwitch != nil:
				return u.switchDialog(gtx)
			case u.pendingDelete:
				return u.deleteConfirmDialog(gtx) // sequence.go (step 18)
			}
			return u.conflictDialog(gtx)
		}),
	)
}

// forceSaveDialog is finding 4's escape hatch: the message that refuses a
// save now names a key that reaches this card, and the card says what it is
// about to do — how many Errors the engine was told to ignore.
func (u *UI) forceSaveDialog(gtx layout.Context) layout.Dimensions {
	n := 0
	first := ""
	if u.doc != nil {
		if errs := u.doc.Diags().Errors(); len(errs) > 0 {
			n, first = len(errs), errs[0].Code
		}
	}
	body := fmt.Sprintf("%d error diagnostic(s), first is %q. Saving anyway writes bytes the Problems dock says the engine will refuse — if the rule is wrong, say so; if the file is wrong, this card is the only thing standing between it and a run.", n, first)
	if u.doc != nil && len(u.doc.ReflowNotes()) > 0 {
		body += " This save will also reflow the file."
	}
	return u.dialogCard(gtx, "save with errors anyway?", body,
		dialogAction{&u.forceOKBtn, "Save anyway", u.confirmForceSave},
		dialogAction{&u.forceCancelBtn, "Cancel", u.cancelForceSave},
	)
}

// switchDialog is finding 3's guard: a document switch with unsaved work in
// the way. Three answers, and the safe one is where Escape goes.
func (u *UI) switchDialog(gtx layout.Context) layout.Dimensions {
	name := "another script"
	if u.pendingSwitch != nil {
		if u.pendingSwitch.path != "" {
			name = filepath.Base(u.pendingSwitch.path)
		} else {
			name = "a new script"
		}
	}
	return u.dialogCard(gtx, "leave this script with unsaved edits?",
		"Opening "+name+" throws away every edit in this document that you have not saved, and its whole undo history.",
		dialogAction{&u.switchSaveBtn, "Save and switch", u.confirmSwitchSave},
		dialogAction{&u.switchDiscardBtn, "Discard", u.discardSwitch},
		dialogAction{&u.switchCancelBtn, "Cancel", u.cancelSwitch},
	)
}

// reflowDialog is the F2 pre-flight: the first save reflows the file, the
// notes say what moves, the operator says yes or no.
func (u *UI) reflowDialog(gtx layout.Context) layout.Dimensions {
	return u.dialogCard(gtx, "the first save will reflow this file",
		u.reflowBody(),
		dialogAction{&u.reflowOKBtn, "Save anyway", u.confirmReflow},
		dialogAction{&u.reflowCancelBtn, "Cancel", u.cancelReflow},
	)
}

func (u *UI) reflowBody() string {
	notes := ""
	if u.doc != nil {
		notes = strings.Join(u.doc.ReflowNotes(), "\n")
	}
	return "The YAML library cannot reproduce the bytes exactly:\n" + notes
}

// confirmReflow and cancelReflow are the reflow dialog's two answers; they
// are methods (not closures inside reflowDialog) so a test can press the
// same path the buttons do.
func (u *UI) confirmReflow() {
	u.pendingSave = false
	u.reflowConfirmed = true
	u.doSave(false)
}

func (u *UI) cancelReflow() { u.pendingSave = false }

// conflictDialog is plan §6's Conflict state: Reload re-reads and re-anchors
// the selection; Overwrite is SaveOverwrite (the error gate stays on);
// Cancel writes nothing.
func (u *UI) conflictDialog(gtx layout.Context) layout.Dimensions {
	name := "?"
	if u.doc != nil {
		name = filepath.Base(u.doc.Path)
	}
	return u.dialogCard(gtx, "the file on disk changed",
		name+" was rewritten since it was opened. Nothing was written.",
		dialogAction{&u.reloadBtn, "Reload", u.confirmReload},
		dialogAction{&u.overwriteBtn, "Overwrite", u.confirmOverwrite},
		dialogAction{&u.conflictCancelBtn, "Cancel", u.cancelConflict},
	)
}

// confirmReload / confirmOverwrite / cancelConflict are the conflict card's
// three answers, as methods so the pointer path and a test press the same
// code. Reload takes the disk version (and Reload clears the undo stack, plan
// F11); Overwrite is SaveOverwrite — the ONLY path that wins a hash mismatch,
// and the error-diagnostic gate stays ON, because "I mean to win a conflict"
// is not "I mean to save a broken file".
func (u *UI) confirmReload() {
	u.conflictOpen = false
	if u.doc == nil {
		return
	}
	sel, err := u.doc.Reload(u.sel)
	if err != nil {
		u.setStatus("reload: "+err.Error(), autodsl.SeverityError)
		return
	}
	u.sel = sel
	u.setStatus("reloaded from disk (undo cleared)", autodsl.SeverityInfo)
}

func (u *UI) confirmOverwrite() {
	u.conflictOpen = false
	u.doSave(true)
}

func (u *UI) cancelConflict() { u.conflictOpen = false }

// dialogAction is one button of a dialog card: the frame owns the Clickable
// (a field, never a per-frame allocation), the card owns the label and the
// action.
type dialogAction struct {
	btn   *widget.Clickable
	label string
	act   func()
}

// dialogCard draws one Surface card with a scrim already behind it. Actions
// are polled in the closure that draws them (widgets drain their events
// during their own Layout).
func (u *UI) dialogCard(gtx layout.Context, title, body string, actions ...dialogAction) layout.Dimensions {
	pad := layout.Inset{Top: Space.MD, Bottom: Space.MD, Left: Space.MD, Right: Space.MD}
	contents := func(gtx layout.Context) layout.Dimensions {
		l1 := u.lblH1(title, u.pal.Fg)
		l2 := u.lblMeta(body, u.pal.Muted)
		l2.MaxLines = 0
		buttons := make([]layout.FlexChild, 0, 2*len(actions)-1)
		for i, a := range actions {
			if i > 0 {
				buttons = append(buttons, layout.Rigid(layout.Spacer{Width: Space.SM}.Layout))
			}
			a := a
			danger := strings.Contains(a.label, "Delete") || strings.Contains(a.label, "Discard") || strings.Contains(a.label, "anyway") || strings.Contains(a.label, "Overwrite")
			buttons = append(buttons, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if danger {
					// the risky answers wear Save's skin in the error
					// colour: the card has exactly one loud word, and it is
					// the one that must be aimed at.
					return u.dangerButton(a.btn, a.label, a.act)(gtx)
				}
				return u.ghostButton(a.btn, a.label, "", "", true, a.act)(gtx)
			}))
		}
		return pad.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(l1.Layout),
				layout.Rigid(l2.Layout),
				layout.Rigid(layout.Spacer{Height: Space.SM}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Horizontal}.Layout(gtx, buttons...)
				}),
			)
		})
	}
	want := selects.Measure(gtx, contents)
	return layout.Inset{Top: Space.LG, Left: Space.XL, Right: Space.XL}.Layout(gtx,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Stack{}.Layout(gtx,
				layout.Expanded(func(gtx layout.Context) layout.Dimensions {
					size := image.Point{X: gtx.Constraints.Max.X, Y: want.Size.Y}
					paintRR(gtx, size, gtx.Dp(CardRadius), u.pal.Surface)
					strokeRR(gtx, image.Rectangle{Max: size}, gtx.Dp(CardRadius), gtx.Dp(1), u.pal.PaneLine)
					return layout.Dimensions{Size: size}
				}),
				layout.Stacked(contents),
			)
		})
}
