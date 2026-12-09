package automation

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"autodsl"
	"zen-cap/pkg/target"
)

// TestTargetTypeNamesMatchesTargetPkg is the plan §9 step 6 drift gate for the
// one hand-kept mirror in pkg/autodsl: TargetTypeNames() cannot import
// pkg/target (pure module), so it restates canonicalTypeOrder
// (pkg/target/target.go). The order is part of the contract — it is the order
// the shared refusal message lists — so this compares CONTENT AND ORDER.
func TestTargetTypeNamesMatchesTargetPkg(t *testing.T) {
	got, want := autodsl.TargetTypeNames(), target.CanonicalTypes()
	if len(got) != len(want) {
		t.Fatalf("autodsl.TargetTypeNames() = %v (%d), pkg/target.CanonicalTypes() = %v (%d)", got, len(got), want, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("position %d: autodsl says %q, pkg/target says %q (full lists: %v vs %v)", i, got[i], want[i], got, want)
		}
	}
}

// TestTargetTypeAliasesMatchTargetPkg is the second half of that mirror: the
// lint tolerates a script's `target.type: android` (which pkg/target maps to
// adb) only because it can PROVE the alias set, and the proof is this
// comparison against target.AliasedTypes(). If pkg/target ever adds an alias,
// this fails and the lint either refuses a working script (missing from the
// mirror) or says nothing about a broken one — so the mirror is not optional,
// and neither is the test.
func TestTargetTypeAliasesMatchTargetPkg(t *testing.T) {
	got, want := autodsl.TargetTypeAliases(), target.AliasedTypes()
	gset := map[string]bool{}
	for _, a := range got {
		gset[a] = true
	}
	missing := []string{}
	for _, a := range want {
		if !gset[a] {
			missing = append(missing, a)
		}
	}
	if len(missing) > 0 {
		t.Errorf("pkg/target accepts aliases the lint's mirror lacks: %v (autodsl has %v)", missing, got)
	}
	wset := map[string]bool{}
	for _, a := range want {
		wset[a] = true
	}
	extra := []string{}
	for _, a := range got {
		if !wset[a] {
			extra = append(extra, a)
		}
	}
	if len(extra) > 0 {
		t.Errorf("the lint's alias mirror accepts names pkg/target does not: %v", extra)
	}
	if len(got) != len(want) {
		t.Errorf("alias counts differ: autodsl %d (%v), pkg/target %d (%v)", len(got), got, len(want), want)
	}
}

// TestManagerReadIsBounded is the plan §2 P2 acceptance: a 5 MiB YAML in the
// automations directory is REFUSED BY NAME by the manager's read path, not
// buffered. The proof of "not buffered" is structural — loadScripts goes
// through autodsl.ReadFile, whose LimitReader refuses one byte past the cap
// before the buffer grows — so here we assert the two observable halves: the
// named error from the bounded reader, and a manager that loads the good
// script while the oversized one stays on disk.
func TestManagerReadIsBounded(t *testing.T) {
	dir := t.TempDir()
	good := "name: Small Ok\nsteps:\n  - action: wait\n    duration: 1ms\n"
	if err := os.WriteFile(filepath.Join(dir, "small.yaml"), []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	// 5 MiB of YAML comments: over the 4 MiB MaxScriptFileBytes, written to
	// disk with streaming appends so even the TEST does not hold it in memory.
	huge := filepath.Join(dir, "huge.yaml")
	f, err := os.Create(huge)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("name: Huge\nsteps:\n  - action: wait\n    duration: 1ms\n# padding: "); err != nil {
		t.Fatal(err)
	}
	pad := bytes.Repeat([]byte("x"), 64<<10)
	for written := int64(0); written < 5<<20; written += int64(len(pad)) {
		if _, err := f.Write(pad); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// The bounded reader itself: a named error, and the file never parsed.
	if _, err := autodsl.ReadFile(huge); err == nil || !strings.Contains(err.Error(), "over the") {
		t.Fatalf("autodsl.ReadFile(huge) error = %v; want the size bound named", err)
	}

	mgr, err := NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	scripts := mgr.GetAll()
	for _, s := range scripts {
		if s.Name == "Huge" {
			t.Errorf("the oversized script was loaded into the manager; it must be refused before the buffer grows")
		}
	}
	var sawGood bool
	for _, s := range scripts {
		if s.Name == "Small Ok" {
			sawGood = true
		}
	}
	if !sawGood {
		t.Errorf("the good script was not loaded: %+v", scripts)
	}
}

// maxBoundedReadDelta is the allocation budget for reading (and refusing) the
// sparse 512 MiB file below: io.ReadAll's doubling buffer tops out around two
// times MaxScriptFileBytes, so the honest ceiling is a few MiB — and the point
// of the number is that 512 MiB (or even 8 MiB of *file* buffered) blows it
// apart. A plain `os.ReadFile` + after-the-fact length check allocates 512 MiB
// and fails here; that is the gap review R4 closed.
const maxBoundedReadDelta = int64(16 << 20) // 16 MiB, generous; 512 MiB would be ~32× this

// TestManagerReadIsBoundedBeforeAllocating is the R4 hardening of
// TestManagerReadIsBounded: "refuses" is proven by a SPARSE 512 MiB file (a
// truncate, not 512 MiB of writes) plus a runtime.ReadMemStats TotalAlloc
// delta around the read call. The refusal must happen at the LimitReader, one
// byte past the cap, before the buffer has seen the file's size.
func TestManagerReadIsBoundedBeforeAllocating(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sparse-huge.yaml")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(512 << 20); err != nil { // sparse: no data blocks written
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	allocBefore := func() uint64 {
		runtime.GC() // settle pending garbage so the delta measures THIS call
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return ms.TotalAlloc
	}

	before := allocBefore()
	_, readErr := autodsl.ReadFile(path)
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	delta := int64(ms.TotalAlloc - before)
	t.Logf("autodsl.ReadFile(512 MiB sparse) error = %v; TotalAlloc delta = %d bytes (%.2f MiB)", readErr, delta, float64(delta)/(1<<20))

	if readErr == nil || !strings.Contains(readErr.Error(), "over the") {
		t.Fatalf("ReadFile(sparse 512 MiB) error = %v; want the size bound named", readErr)
	}
	if delta < 0 || delta > maxBoundedReadDelta {
		t.Errorf("the refusal allocated %d bytes (budget %d): a bounded read refuses at the LimitReader, an os.ReadFile+check would allocate 536870912", delta, maxBoundedReadDelta)
	}
}

// TestManagerLogsUnreadableFile is the F9 half of P2: a file the manager
// cannot use must be NAMED in the log, because a silent `continue` is how a
// GUI-saved broken script vanishes from the picker — and when it was the
// only script, NewManager then seeds Example_Reward_Clicker over it.
func TestManagerLogsUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	// Invalid YAML mapping (a tab-indented sequence is a classic broken-save
	// shape) with a name that parses as a filename but not as a Script.
	if err := os.WriteFile(filepath.Join(dir, "broken.yaml"), []byte("name: Broken\nsteps:\n\t- action: nonsense\t\n  bad: : :\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	mgr, err := NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "broken.yaml") {
		t.Errorf("the unreadable file was skipped in silence; the log must name it. log was: %q", out)
	}
	if !strings.Contains(out, "skipping") {
		t.Errorf("the log line must say what happened: %q", out)
	}
	// The broken file is not among the loaded scripts, and the seeding guard
	// (GetAll()==0 → example) fired exactly as the plan describes — assert it,
	// so a future "fix" that loads the broken file does not pass unnoticed.
	for _, s := range mgr.GetAll() {
		if s.Name == "Broken" {
			t.Errorf("the broken file was loaded anyway")
		}
	}

	// R7: the SAME refusal must be named ONCE, not once per loadScripts.
	// GetAll re-scans the directory every call (the hotkey picker reaches it),
	// so an un-memoised log prints a new line per key press, forever.
	before := buf.Len()
	mgr.GetAll()
	mgr.GetAll()
	if extra := buf.String()[before:]; extra != "" {
		t.Errorf("the same broken file logged %d more bytes on repeat GetAll(); exactly one line is allowed: %q", len(extra), extra)
	}
	if n := strings.Count(buf.String(), "broken.yaml"); n != 1 {
		t.Errorf("the log names broken.yaml %d times, want exactly 1", n)
	}
}
