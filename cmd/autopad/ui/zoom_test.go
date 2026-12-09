package ui

import (
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gioui.org/io/key"

	"autodsl"

	"autopad/project"
)

// TestCtrlZoomChordsStepTheZoomAndPersistIt is the feature end to end inside the
// process: the chord arrives as a queued key.Event (the router hands it to
// handleKeys because keyFilters declared it last frame), the config number
// moves, and the config file the operator pointed at is rewritten — which is
// what makes the size survive the next start.
func TestCtrlZoomChordsStepTheZoomAndPersistIt(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := project.DefaultConfig()
	u := New(cfg, cfgPath, nil)
	u.Update(gtx)
	u.Layout(gtx)
	done() // the frame registers the key filters

	press := func(name key.Name, mod key.Modifiers) {
		t.Helper()
		r.Queue(keyPressEvent(name, mod))
		u.Update(gtx)
	}

	// Ctrl+= up, then the SHIFTED spelling ("+"), which is the same intent.
	press("=", key.ModCtrl)
	if cfg.FontZoom != 1.1 {
		t.Fatalf(`Ctrl+=": FontZoom = %v, want 1.1 (status %q)`, cfg.FontZoom, u.status)
	}
	press("+", key.ModCtrl|key.ModShift)
	if cfg.FontZoom != 1.2 {
		t.Fatalf(`Ctrl+":"+ FontZoom = %v, want 1.2`, cfg.FontZoom)
	}
	if !strings.Contains(u.status, "text size 120%") {
		t.Errorf("the status line says %q", u.status)
	}
	// Ctrl+- back down, plus its shifted "-_" spelling.
	press("-", key.ModCtrl)
	if cfg.FontZoom != 1.1 {
		t.Fatalf(`Ctrl+"-": FontZoom = %v, want 1.1`, cfg.FontZoom)
	}
	press("_", key.ModCtrl|key.ModShift)
	if cfg.FontZoom != 1.0 {
		t.Fatalf(`Ctrl+"_": FontZoom = %v, want 1.0`, cfg.FontZoom)
	}
	// Ctrl+0 here is a no-op, and says so rather than looking dead.
	press("0", key.ModCtrl)
	if !strings.Contains(u.status, "already the size the desktop asked for") {
		t.Errorf("Ctrl+0 at 100%% said %q", u.status)
	}
	// Up, then Ctrl+0 back to the desktop's size.
	press("=", key.ModCtrl)
	press("0", key.ModCtrl)
	if cfg.FontZoom != 1.0 {
		t.Fatalf(`Ctrl+"0": FontZoom = %v, want 1.0`, cfg.FontZoom)
	}
	if !strings.Contains(u.status, "text size 100%") {
		t.Errorf("the status line says %q", u.status)
	}

	// The file is the proof. Load it the way the next start will.
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("the config was never written: %v", err)
	}
	back, notes, err := project.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("%s: %v", cfgPath, err)
	}
	for _, n := range notes {
		if strings.Contains(n, "names no autopad setting") {
			t.Errorf("autopad's own file is not recognisable as its own:\n%s", data)
		}
	}
	if back.FontZoom != 1.0 {
		t.Errorf("the file says %v, want 1.0:\n%s", back.FontZoom, data)
	}
}

// TestZoomPressAtTheEdgeWritesNothing: a held-down Ctrl+= at the ceiling must not
// rewrite the file every repeat. The marker key is the detector — a write
// marshals the struct, which has no "marker" field, so the key can only survive
// if nothing was written. (It also pins that ownership means "names ONE autopad
// key", not "names only autopad keys".)
func TestZoomPressAtTheEdgeWritesNothing(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	marker := `{"theme":"light","font_zoom":2,"marker":"keep me"}`
	if err := os.WriteFile(cfgPath, []byte(marker), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := project.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FontZoom != project.FontZoomMax {
		t.Fatalf("the fixture did not start at the ceiling: %v", cfg.FontZoom)
	}
	u := New(cfg, cfgPath, nil)
	u.Update(gtx)
	u.Layout(gtx)
	done()

	r.Queue(keyPressEvent("=", key.ModCtrl))
	u.Update(gtx)
	if u.cfg.FontZoom != project.FontZoomMax {
		t.Fatalf("a press at the ceiling moved the zoom to %v", u.cfg.FontZoom)
	}
	if !strings.Contains(u.status, "as large as autopad goes") {
		t.Errorf("a shortcut that stops must say so; status = %q", u.status)
	}
	now, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(now) != marker {
		t.Errorf("the refused press rewrote the config file:\n%s", now)
	}

	// The floor is the same path, and the same silence about the file.
	cfg.FontZoom = project.FontZoomMin
	r.Queue(keyPressEvent("-", key.ModCtrl))
	u.Update(gtx)
	if !strings.Contains(u.status, "as small as autopad goes") {
		t.Errorf("status = %q", u.status)
	}
	if now, _ = os.ReadFile(cfgPath); string(now) != marker {
		t.Errorf("the refused press at the floor rewrote the file:\n%s", now)
	}
}

// TestTextSizeChordsNeedCtrl is the negative half: a bare "=" or "0" is not a zoom
// command, and Ctrl+Alt+"=" belongs to whoever assigned it. The second rule is
// what keeps autopad from swallowing a desktop chord (extra modifiers are
// REJECTED by key matching, io/input/key.go).
func TestTextSizeChordsNeedCtrl(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	u := New(project.DefaultConfig(), "", nil)
	u.Update(gtx)
	u.Layout(gtx)
	done()

	for _, tc := range []struct {
		name key.Name
		mod  key.Modifiers
		why  string
	}{
		{"=", 0, "a bare = is text"},
		{"0", 0, "typing 0 in a field must not resize the window"},
		{"-", key.ModAlt, "Alt+- is not ours"},
		{"=", key.ModCtrl | key.ModAlt, "Ctrl+Alt+= belongs to the desktop"},
	} {
		if moved := u.handleKey(gtx, keyPressEvent(tc.name, tc.mod)); moved {
			t.Errorf("%s (%s): handleKey acted", tc.name, tc.why)
		}
		if u.cfg.FontZoom != 1.0 {
			t.Fatalf("%s (%s): FontZoom = %v", tc.name, tc.why, u.cfg.FontZoom)
		}
	}
	// And the router never offers them either: the queue drains into nothing.
	r.Queue(keyPressEvent("=", key.ModCtrl|key.ModAlt))
	for {
		e, ok := gtx.Event(u.keyFilters()...)
		if !ok {
			break
		}
		if ke, yes := e.(key.Event); yes && ke.Name == "=" {
			t.Error("the router delivered Ctrl+Alt+= to the window's filters")
		}
	}
}

// TestEveryZoomChordIsRegisteredAndMapped walks zoomKeys - the ONE list of
// chords - through all three stages it must survive: keyFilters() registers it,
// handleKey routes it (its default branch asks zoomFor), and zoomFor maps it. A
// chord in only two of the three is a shortcut that is dead, or a keystroke the
// window swallows for nothing.
func TestEveryZoomChordIsRegisteredAndMapped(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := New(project.DefaultConfig(), "", nil)
	installed := map[string]key.Filter{}
	for _, f := range u.keyFilters() {
		if kf, ok := f.(key.Filter); ok {
			installed[string(kf.Name)] = kf
		}
	}
	if len(zoomEventFilters) != len(zoomKeys) {
		t.Errorf("zoomFilters widened %d of %d chords", len(zoomEventFilters), len(zoomKeys))
	}
	for _, zf := range zoomKeys {
		name := string(zf.Name)
		got, ok := installed[name]
		if !ok {
			t.Errorf("%q is in zoomKeys but keyFilters() never installs it", name)
			continue
		}
		if got.Required != key.ModCtrl || got.Optional != key.ModShift {
			t.Errorf("%q: installed with Required=%v Optional=%v", name, got.Required, got.Optional)
		}
		dir, mapped := zoomFor(zf.Name)
		if !mapped {
			t.Errorf("%q is registered but zoomFor does not map it", name)
			continue
		}
		if dir == 0 {
			// Ctrl+0 at 100% moves nothing; it still has to be RECOGNISED, which is
			// what the status line proves.
			u.handleKey(gtx, keyPressEvent(zf.Name, key.ModCtrl))
			if !strings.Contains(u.status, "already the size") {
				t.Errorf("Ctrl+%s was not routed to the zoom: status %q", name, u.status)
			}
			continue
		}
		fresh := New(project.DefaultConfig(), "", nil)
		if !fresh.handleKey(gtx, keyPressEvent(zf.Name, key.ModCtrl)) {
			t.Errorf("Ctrl+%s was not routed to the zoom (zoomFor says dir %d)", name, dir)
			continue
		}
		if dir > 0 && fresh.cfg.FontZoom <= 1.0 || dir < 0 && fresh.cfg.FontZoom >= 1.0 {
			t.Errorf("Ctrl+%s routed the wrong way: %v", name, fresh.cfg.FontZoom)
		}
	}
	if u.handleZoomKey("9") {
		t.Error("handleZoomKey(\"9\") acted, though zoomFor refuses \"9\"")
	}
	u2 := New(project.DefaultConfig(), "", nil)
	if u2.handleKey(gtx, keyPressEvent("9", key.ModCtrl)) || u2.cfg.FontZoom != 1.0 {
		t.Error("Ctrl+9 reached the zoom, though no filter and no map names it")
	}
}

// TestTheZoomChordsReachTheHandler is the switch-list half of the contract: each
// chord, pressed on a fresh UI, lands where its name promises.
func TestTheZoomChordsReachTheHandler(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	for _, tc := range []struct {
		name key.Name
		want float64 // FontZoom after the press
		msg  string  // substring of the status line
	}{
		{"=", 1.1, "text size 110%"},
		{"+", 1.1, "text size 110%"},
		{"-", 0.9, "text size 90%"},
		{"_", 0.9, "text size 90%"},
		{"0", 1.0, "already the size the desktop asked for"},
	} {
		u := New(project.DefaultConfig(), "", nil)
		if acted := u.handleKey(gtx, keyPressEvent(tc.name, key.ModCtrl)); acted && tc.name == "0" {
			t.Errorf(`Ctrl+"0" at 100%% reported a move`)
		}
		if u.cfg.FontZoom != tc.want {
			t.Errorf("Ctrl+%s: FontZoom = %v, want %v", tc.name, u.cfg.FontZoom, tc.want)
		}
		if !strings.Contains(u.status, tc.msg) {
			t.Errorf("Ctrl+%s: status = %q, want it to contain %q", tc.name, u.status, tc.msg)
		}
	}
}

// TestLayoutAppliesTheZoomedMetric is the reason the key map runs in Update and
// the metric in Layout: main.go calls Update then Layout in ONE frame, so the
// frame a Ctrl+= arrives in is already drawn at the new size. Observed through
// the pane row — the height the frame reports back (u.lastPaneSize): at 150% the
// 96dp problems dock alone eats 144 px instead of 96, and the toolbar's own row
// grows too, so the panes MUST lose at least that much.
func TestLayoutAppliesTheZoomedMetric(t *testing.T) {
	paneHeight := func(t *testing.T, zoom float64) int {
		t.Helper()
		gtx, _, done := testGtx(t)
		defer done()
		cfg := project.DefaultConfig()
		cfg.FontZoom = zoom
		u := New(cfg, "", nil)
		d := u.Layout(gtx)
		if d.Size.X == 0 || d.Size.Y == 0 {
			t.Fatalf("zoom %v laid out %v", zoom, d.Size)
		}
		if u.lastPaneSize.Y <= 0 {
			t.Fatalf("zoom %v: the pane row reported %v", zoom, u.lastPaneSize)
		}
		return u.lastPaneSize.Y
	}
	normal, big := paneHeight(t, 1.0), paneHeight(t, 1.5)
	// 96 → 144 is the dock alone; the toolbar's caption, buttons and insets grow
	// on top of that. Anything less than 40 px lost means the zoom did not reach
	// the layout, only the font sizes somewhere else.
	if big > normal-40 {
		t.Errorf("the pane row did not shrink under a 150%% zoom: %d px at 100%%, %d px at 150%%", normal, big)
	}
}

// TestZoomReadoutIsDrawnInTheToolbar: the toolbar carries the live percentage, so
// the operator can see what Ctrl+= did after the status line expires. Every
// assertion is a comparison, because a toolbar laid out in a 1280 px window
// reports that width whatever its contents: a bare "Size.X != 0" can never fail.
func TestZoomReadoutIsDrawnInTheToolbar(t *testing.T) {
	readout := func(t *testing.T, zoom float64) (int, int) {
		t.Helper()
		gtx, _, done := testGtx(t)
		defer done()
		// LOOSE minimum: with testGtx's Exact(1280×800) every layout reports its
		// constraint back (Constraints.Constrain clamps the returned size), and a
		// comparison of two such numbers can never fail.
		gtx.Constraints.Min = image.Point{}
		cfg := project.DefaultConfig()
		cfg.FontZoom = zoom
		u := New(cfg, "", nil)
		gtx.Metric = zoomed(gtx.Metric, cfg.FontZoom) // what Layout does
		if got := u.cfg.FontZoomPercent(); got != int(zoom*100+0.5) {
			t.Fatalf("FontZoom %v reads as %d%%", zoom, got)
		}
		d := u.zoomReadout(gtx)
		if d.Size.X == 0 || d.Size.Y == 0 {
			t.Fatalf("zoom %v: the readout laid out %v", zoom, d.Size)
		}
		return d.Size.X, d.Size.Y
	}
	barHeight := func(t *testing.T, zoom float64) int {
		t.Helper()
		gtx, _, done := testGtx(t)
		defer done()
		gtx.Constraints.Min = image.Point{}
		cfg := project.DefaultConfig()
		cfg.FontZoom = zoom
		u := New(cfg, "", nil)
		gtx.Metric = zoomed(gtx.Metric, cfg.FontZoom)
		d := u.toolbar(gtx)
		if d.Size.X == 0 || d.Size.Y == 0 {
			t.Fatalf("zoom %v: the toolbar laid out %v", zoom, d.Size)
		}
		return d.Size.Y
	}

	normalX, normalY := readout(t, 1.0)
	bigX, bigY := readout(t, 2.0)
	if bigY <= normalY {
		t.Errorf("the readout did not grow: %d px tall at 100%%, %d px at 200%%", normalY, bigY)
	}
	if bigX <= normalX {
		t.Errorf("the 200%% box is no wider than the 100%% one: %d px vs %d px", normalX, bigX)
	}
	bar1, bar2 := barHeight(t, 1.0), barHeight(t, 2.0)
	if bar2 <= bar1 {
		t.Errorf("the toolbar row did not grow with the zoom: %d px at 100%%, %d px at 200%%", bar1, bar2)
	}
	// The row grows with the metric but the zoomed readout inside it is what the
	// operator reads: at the ceiling it must be at least as tall as its own text.
	if bar2 < bigY {
		t.Errorf("the toolbar is %d px tall while its ZOOM column needs %d px", bar2, bigY)
	}
}

// TestTheZoomPersistsThroughTheUIsOwnSave: the key path writes the file the next
// start reads, three presses deep, and the reset is written too.
func TestTheZoomPersistsThroughTheUIsOwnSave(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	cfg := project.DefaultConfig()
	u := New(cfg, path, nil)
	for i := 0; i < 3; i++ {
		if !u.stepZoom(1) {
			t.Fatalf("press %d said nothing moved", i+1)
		}
	}
	if cfg.FontZoom != 1.3 {
		t.Fatalf("FontZoom = %v, want 1.3", cfg.FontZoom)
	}
	back, notes, err := project.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 0 {
		t.Fatalf("notes loading the file the UI wrote: %v", notes)
	}
	if back.FontZoom != 1.3 || back.FontZoomPercent() != 130 {
		t.Errorf("the file says %v", back.FontZoom)
	}
	if !u.resetZoom() {
		t.Error("the reset reported no move")
	}
	if back, _, err = project.LoadConfig(path); err != nil || back.FontZoom != 1.0 {
		t.Errorf("after the reset the file says %+v (%v)", back, err)
	}
	// The UI also keeps drawing: the readout is the same widget after a reset.
	if d := u.zoomReadout(gtx); d.Size.X == 0 {
		t.Errorf("the readout vanished: %v", d.Size)
	}
}

// TestAFailedSaveIsNotReportedAsSuccess: the zoom takes effect for the session
// even when the file cannot be written, but the status line must be the FAILURE.
// announceZoom printing "text size 110%" over saveConfig's error would tell the
// operator a setting is saved that is not — which is exactly what happens when
// --config names zen-cap's service file, or a portable folder is read-only.
func TestAFailedSaveIsNotReportedAsSuccess(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	foreign := `{"output_dir":"/tmp","hotkeys":{"screenshot":"Shift-F3"}}`
	if err := os.WriteFile(cfgPath, []byte(foreign), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, notes, err := project.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) == 0 {
		t.Fatal("LoadConfig accepted a foreign file without a note")
	}
	u := New(cfg, cfgPath, nil)
	u.Update(gtx)
	u.Layout(gtx)
	done()

	r.Queue(keyPressEvent("=", key.ModCtrl))
	u.Update(gtx)
	if u.cfg.FontZoom != 1.1 {
		t.Fatalf("the zoom did not move for this session: %v", u.cfg.FontZoom)
	}
	if !strings.Contains(u.status, "could not save the config") {
		t.Errorf("the status line hides the failed write: %q", u.status)
	}
	if u.statusSev != autodsl.SeverityError {
		t.Errorf("severity = %v, want Error", u.statusSev)
	}
	now, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(now) != foreign {
		t.Errorf("the foreign file was written anyway:\n%s", now)
	}
}
