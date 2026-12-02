package capture

import (
	"errors"
	"os"
	"testing"
)

// TestSpawnClipboardDaemonRefusesSelfReExec pins the guard on the bug that took the machine down on
// 2026-12-02. SpawnClipboardDaemon re-executed os.Executable() with a "clipboard-daemon" argument;
// under `go test` that file is the *test binary*, whose generated main ignores positional
// arguments and so re-ran the whole package — reaching the same call again. One generation per few
// milliseconds, each also forking a notify-send, until the session D-Bus ran out of file
// descriptors. A detached cmd.Start() that outlived the test binary is what made it unwatchable.
func TestSpawnClipboardDaemonRefusesSelfReExec(t *testing.T) {
	if !isSelfReplicating() {
		t.Fatal("inside `go test` this process must count as self-replicating; the guard is not armed")
	}
	if err := SpawnClipboardDaemon("--text", "payload"); !errors.Is(err, ErrClipboardDaemonUnavailable) {
		t.Fatalf("SpawnClipboardDaemon must refuse to re-exec a test binary, got %v", err)
	}
}

func TestIsTestImage(t *testing.T) {
	cases := map[string]bool{
		"zen-cap":           false,
		"Zen-Cap":           false,
		"capture.test":      true,
		"__pkg_pipeline.TE": false, // not a test binary: suffix must be exactly .test
		"":                  false,
		"pipeline.test":     true,
	}
	for base, want := range cases {
		if got := isTestImage(base); got != want {
			t.Errorf("isTestImage(%q) = %v, want %v", base, got, want)
		}
	}
}

func TestHasTestFlag(t *testing.T) {
	cases := []struct {
		args []string
		want bool
	}{
		{[]string{"clipboard-daemon", "--text", "x"}, false},
		{[]string{"-test.run=TestFoo", "-test.v"}, true},
		{[]string{"--test.v"}, true},
		{[]string{"-o", "/tmp/x"}, false},
		{nil, false},
	}
	for _, c := range cases {
		if got := hasTestFlag(c.args); got != c.want {
			t.Errorf("hasTestFlag(%q) = %v, want %v", c.args, got, c.want)
		}
	}
	// A renamed test binary is still caught through its arguments, not just its file name.
	if !hasTestFlag(os.Args[1:]) {
		t.Skip("launched without -test.* flags; argument path not exercisable here")
	}
}
