package automation

import (
	"image"
	_ "image/png" // the captures and templates are PNGs
	"os"
	"testing"
)

// TestDocScaleMarginsAreReproducible is the single source for every scale/state
// number quoted in AGENTS.md, AUTOMATION_API.md and automations/Auto_Save_Shopee.yaml.
// The docs are a machine contract (an agent sets thresholds from them), so a number
// the repo cannot re-derive is a bug: this test re-measures each one with the real
// matcher against the committed files, and fails if the matcher or the files move.
//
// Scenes: the two committed 372x767 frames of the live mirror, kept as test
// fixtures under testdata/ (see testdata/README for provenance) —
// shopee_plate_claimable.png (plate claimable, "Nhấn để nhận") and
// shopee_plate_claimed.png (already claimed, "Xem 10 mins để nhận").
// Templates: automations/templates/save_december_crop.png (the live one) and the
// two documentation exhibits under docs/examples/.
func TestDocScaleMarginsAreReproducible(t *testing.T) {
	load := func(t *testing.T, p string) image.Image {
		t.Helper()
		f, err := os.Open(p)
		if err != nil {
			// A fixture that cannot be opened is a hard failure, not a skip:
			// the doc numbers this test pins would then be unmeasured while the
			// suite still reports green. The fixtures are committed under
			// testdata/ precisely so this branch never has to excuse itself.
			t.Fatalf("the measured scene %s is not present; the doc numbers are attributed to it, do not re-quote them from memory", p)
		}
		defer f.Close()
		im, _, err := image.Decode(f)
		if err != nil {
			t.Fatal(err)
		}
		return im
	}
	const (
		claimable = "testdata/shopee_plate_claimable.png"
		claimed   = "testdata/shopee_plate_claimed.png"
	)
	frameA := load(t, claimable)
	frameB := load(t, claimed)
	deccember := load(t, "../../automations/templates/save_december_crop.png")
	readyLabel := load(t, "../../docs/examples/save_ready_label.png")
	unfinishedLabel := load(t, "../../docs/examples/save_unfinished_reward.png")

	score := func(t *testing.T, scene, tpl image.Image, scale float64) (s, corr float64, x, y int) {
		t.Helper()
		var d MatchDetail
		var err error
		if scale == 1 {
			d, err = FindImageDetail(scene, tpl, 0.0)
		} else {
			d, err = FindImageScaled(scene, tpl, 0.0, scale)
		}
		_ = err // threshold 0 never passes, the detail is the answer
		return d.Score, d.Correlation, d.X, d.Y
	}
	close := func(name string, got, want float64) {
		t.Helper()
		if d := got - want; d > -0.01 && d < 0.01 {
			return
		}
		t.Errorf("%s = %.4f, want %.4f (±0.01): a doc quotes this number; update the docs and this test together", name, got, want)
	}

	// The live template, on the frame it belongs to. 1:1 misses on geometry, not
	// content; the right factor (captureW/scale_ref = 372/682) matches.
	s, c, _, _ := score(t, frameA, deccember, 1)
	close("save_december_crop 1:1 on the claimable frame (score)", s, 0.3862)
	close("save_december_crop 1:1 on the claimable frame (correlation)", c, 0.1840)
	s, c, _, _ = score(t, frameA, deccember, 372.0/682.0)
	close("save_december_crop x0.545 on the claimable frame (score)", s, 0.9060)
	close("save_december_crop x0.545 on the claimable frame (correlation)", c, 0.9281)
	// The curve is steep: 0.05 off the right factor costs more than 0.2 of score.
	sLow, _, _, _ := score(t, frameA, deccember, 372.0/682.0-0.05)
	sHigh, _, _, _ := score(t, frameA, deccember, 372.0/682.0+0.05)
	if s-sLow < 0.2 || s-sHigh < 0.2 {
		t.Errorf("the steepness claim moved: x0.545=%.4f, x0.495=%.4f, x0.595=%.4f", s, sLow, sHigh)
	}
	// The state margin: the same crop, resampled the same way, on the frame where
	// the plate is already claimed — below 0.85, and by 0.20.
	sClaimed, _, _, _ := score(t, frameB, deccember, 372.0/682.0)
	close("save_december_crop x0.545 on the claimed frame (score)", sClaimed, 0.7036)
	if s < 0.85 || sClaimed >= 0.85 {
		t.Errorf("the two plate states must sit on opposite sides of 0.85: %.4f vs %.4f", s, sClaimed)
	}

	// The exhibits: each label crop belongs to ONE state, separated from the
	// other by the margin the docs quote — and each is only ~0.13 clear of the
	// 0.85 threshold in its own state, which is the reason they are exhibits and
	// not templates.
	sReady, _, _, _ := score(t, frameA, readyLabel, 1)
	close("save_ready_label on the claimable frame (score)", sReady, 0.9801)
	sReadyClaimed, _, _, _ := score(t, frameB, readyLabel, 1)
	close("save_ready_label on the claimed frame (score)", sReadyClaimed, 0.6995)
	sUnf, _, _, _ := score(t, frameB, unfinishedLabel, 1)
	close("save_unfinished_reward on its own frame (score)", sUnf, 1.0)
	sUnfA, _, _, _ := score(t, frameA, unfinishedLabel, 1)
	close("save_unfinished_reward on the claimable frame (score)", sUnfA, 0.7032)
	if sReady < 0.85 || sReadyClaimed >= 0.85 || sUnf < 0.85 || sUnfA >= 0.85 {
		t.Errorf("a label crop crossed 0.85 in the wrong state: ready %.4f/%.4f, unfinished %.4f/%.4f",
			sReady, sReadyClaimed, sUnf, sUnfA)
	}
}
