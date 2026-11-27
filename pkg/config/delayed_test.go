package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeDelayedProfiles(t *testing.T) {
	tests := []struct {
		name  string
		input []int
		want  []int
	}{
		{"nil keeps off only", nil, []int{0}},
		{"default order", []int{0, 1, 2, 3}, []int{0, 1, 2, 3}},
		{"unsorted", []int{3, 0, 1}, []int{0, 1, 3}},
		{"duplicates removed", []int{2, 2, 0, 2}, []int{0, 2}},
		{"negatives dropped", []int{-5, 4}, []int{0, 4}},
		{"off implied", []int{5, 10}, []int{0, 5, 10}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeDelayedProfiles(tc.input)
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestNextDelayedProfile(t *testing.T) {
	profiles := []int{0, 1, 3}
	tests := []struct {
		name    string
		current int
		want    int
	}{
		{"off to shortest", 0, 1},
		{"up the list", 1, 3},
		{"longest wraps to off", 3, 0},
		{"stale value restarts at off", 2, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := NextDelayedProfile(profiles, tc.current); got != tc.want {
				t.Fatalf("NextDelayedProfile(%v, %d) = %d, want %d", profiles, tc.current, got, tc.want)
			}
		})
	}
}

func TestNextDelayedProfileFullCycle(t *testing.T) {
	// Every profile is reachable exactly once before the cycle closes on "off".
	profiles := []int{0, 1, 2, 3}
	seen := map[int]bool{0: true} // "off" is where every cycle starts
	for cur := NextDelayedProfile(profiles, 0); ; {
		seen[cur] = true
		next := NextDelayedProfile(profiles, cur)
		if next == 0 {
			if len(seen) != len(profiles) {
				t.Fatalf("cycle visited %v, want all of %v", seen, profiles)
			}
			return
		}
		cur = next
	}
}

func TestDefaultDelayedProfiles(t *testing.T) {
	for name, cfg := range map[string]*Config{
		"default":  DefaultConfig(),
		"portable": DefaultPortableConfig(t.TempDir()),
	} {
		t.Run(name, func(t *testing.T) {
			if got := cfg.DelayedProfiles; len(got) != 4 || got[0] != 0 || got[3] != 3 {
				t.Errorf("expected [0 1 2 3], got %v", got)
			}
			if cfg.CurrentDelayedProfile != 0 {
				t.Errorf("expected delay to start off, got %ds", cfg.CurrentDelayedProfile)
			}
			if cfg.Hotkeys.DelayedCycleScreenshot != "Shift-Mod1-grave" {
				t.Errorf("expected Shift-Mod1-grave, got %q", cfg.Hotkeys.DelayedCycleScreenshot)
			}
		})
	}
}

// A config written before the feature existed must gain the defaults, and one
// that sets the keys must survive a reload untouched.
func TestDelayedProfileConfigFallbacks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	write := func(payload map[string]any) {
		t.Helper()
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func() *Config {
		t.Helper()
		cfg, err := readConfig(path, dir, false)
		if err != nil {
			t.Fatalf("readConfig: %v", err)
		}
		return cfg
	}

	write(map[string]any{
		"output_dir": dir,
		"hotkeys":    map[string]string{"screenshot": "Shift-F3"},
	})
	cfg := read()
	if cfg.Hotkeys.DelayedCycleScreenshot != "Shift-Mod1-grave" {
		t.Errorf("missing hotkey not defaulted: %q", cfg.Hotkeys.DelayedCycleScreenshot)
	}
	if got := cfg.DelayedProfiles; len(got) != 4 || got[0] != 0 {
		t.Errorf("missing delayed_profiles not defaulted: %v", got)
	}

	write(map[string]any{
		"output_dir":              dir,
		"delayed_profiles":        []int{0, 5},
		"current_delayed_profile": 5,
		"hotkeys":                 map[string]string{"delayed_cycle_screenshot": "Mod4-p"},
	})
	cfg = read()
	if cfg.CurrentDelayedProfile != 5 {
		t.Errorf("armed delay overwritten on load: %d", cfg.CurrentDelayedProfile)
	}
	if len(cfg.DelayedProfiles) != 2 || cfg.DelayedProfiles[1] != 5 {
		t.Errorf("configured profiles overwritten: %v", cfg.DelayedProfiles)
	}
	if cfg.Hotkeys.DelayedCycleScreenshot != "Mod4-p" {
		t.Errorf("configured hotkey overwritten: %q", cfg.Hotkeys.DelayedCycleScreenshot)
	}

	// Saving re-emits the armed value, so the cycle survives a service restart.
	cfg.CurrentDelayedProfile = 0
	if err := SaveConfig(cfg, path); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if got := read(); got.CurrentDelayedProfile != 0 {
		t.Errorf("expected armed delay 0 to round-trip, got %d", got.CurrentDelayedProfile)
	}
}
