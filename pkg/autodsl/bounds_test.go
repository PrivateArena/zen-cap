package autodsl

import (
	"math"
	"testing"
)

// TestTargetBoundsMessages pins the EXACT refusal strings of
// ValidateTargetBounds (plan §8 bounds.go row). These messages are observable
// contracts: they surface in HTTP 400 bodies and in `automation-run` /
// `automation-list` errors, so the move from pkg/automation had to carry them
// verbatim. A golden list, not a Contains: the wording, the range formatting
// (%g of 0.05..4) and the field names are all part of the contract.
func TestTargetBoundsMessages(t *testing.T) {
	long := make([]byte, MaxTargetStringLen+1)
	for i := range long {
		long[i] = 'x'
	}
	cases := []struct {
		name string
		tc   TargetConfig
		want string
	}{
		{"vfb_width high", TargetConfig{VFBWidth: 99999},
			"vfb_width 99999 is outside 64..7680 px (the virtual display Xvfb allocates up front)"},
		{"vfb_width low", TargetConfig{VFBWidth: 63},
			"vfb_width 63 is outside 64..7680 px (the virtual display Xvfb allocates up front)"},
		{"vfb_height high", TargetConfig{VFBHeight: 9000},
			"vfb_height 9000 is outside 64..4320 px (the virtual display Xvfb allocates up front)"},
		{"scale NaN", TargetConfig{Scale: math.NaN()},
			"scale NaN is not a non-negative number"},
		{"scale negative", TargetConfig{Scale: -1},
			"scale -1 is not a non-negative number"},
		{"scale high", TargetConfig{Scale: 100},
			"scale 100 is outside 0.05..4 (it resizes every capture of the run)"},
		{"scale low", TargetConfig{Scale: 0.001},
			"scale 0.001 is outside 0.05..4 (it resizes every capture of the run)"},
		{"port high", TargetConfig{Port: 70000},
			"port 70000 is not a TCP port (1..65535)"},
		{"port low", TargetConfig{Port: -1},
			"port -1 is not a TCP port (1..65535)"},
		{"display string", TargetConfig{Display: string(long)},
			"target display is 257 bytes, over the 256-byte bound (these strings reach exec argv and socket dials)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateTargetBounds(c.tc)
			if err == nil {
				t.Fatalf("no refusal for %+v", c.tc)
			}
			if got := err.Error(); got != c.want {
				t.Errorf("message mismatch:\n got %q\nwant %q", got, c.want)
			}
		})
	}
	if err := ValidateTargetBounds(TargetConfig{VFBWidth: 7680, VFBHeight: 4320, Scale: 0.5, Port: 5900}); err != nil {
		t.Errorf("a target at the documented bounds was refused: %v", err)
	}
}
