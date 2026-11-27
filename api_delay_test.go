package main

import (
	"testing"
	"time"

	"zen-cap/pkg/config"
)

func TestRequestDelay(t *testing.T) {
	cfg := config.DefaultConfig() // api_max_run_duration_seconds = 60

	tests := []struct {
		name    string
		seconds float64
		want    time.Duration
		wantErr bool
	}{
		{"absent means no wait", 0, 0, false},
		{"whole seconds", 2, 2 * time.Second, false},
		{"sub second is honoured", 0.5, 500 * time.Millisecond, false},
		{"at the limit", 60, 60 * time.Second, false},
		{"over the limit", 61, 0, true},
		{"negative", -1, 0, true},
		{"absurd", 3600, 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := requestDelay(tc.seconds, cfg)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected an error for %g seconds", tc.seconds)
				}
				return
			}
			if err != nil {
				t.Fatalf("requestDelay(%g): %v", tc.seconds, err)
			}
			if got != tc.want {
				t.Fatalf("requestDelay(%g) = %v, want %v", tc.seconds, got, tc.want)
			}
		})
	}
}

// api_max_run_duration_seconds <= 0 is "unbounded" rather than "nothing allowed",
// so a hand-edited config cannot silently reject every delayed capture.
func TestRequestDelayWithoutCap(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.APIMaxRunDurationSeconds = 0

	got, err := requestDelay(120, cfg)
	if err != nil {
		t.Fatalf("requestDelay: %v", err)
	}
	if got != 2*time.Minute {
		t.Fatalf("got %v, want 2m", got)
	}
}
