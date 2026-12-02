package main

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"

	"zen-cap/pkg/automation"
)

// TestOrDashTruncatesRunesNotBytes pins the TITLE column's cut. The old code sliced at
// byte 22; the window titles on this desktop are Vietnamese, so the cut landed inside a
// multi-byte rune and the table printed half of one (the 2026-12-02 review). "Bản ghi
// màn hình đang chạy" is the case that used to come out as invalid UTF-8 — its 23rd
// byte is the lead byte of a rune whose tail was thrown away.
func TestOrDashTruncatesRunesNotBytes(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"", "-"},
		{"scrcpy", "scrcpy"},
		// Exactly the limit: untouched.
		{"Cài đặt cửa hàng Shope", "Cài đặt cửa hàng Shope"},
		// Past it: the first 22 runes, not the first 22 bytes (which would cut this to
		// "Cài đặt cửa hàn").
		{"Cài đặt cửa hàng Shopee đang chạy rồi nhé", "Cài đặt cửa hàng Shope"},
		// The mojibake case: a byte cut here ends on a lead byte.
		{"Bản ghi màn hình đang chạy", "Bản ghi màn hình đang "},
	}
	for _, tc := range cases {
		got := orDash(tc.in)
		if got != tc.want {
			t.Errorf("orDash(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if tc.in == "" {
			continue
		}
		if !utf8.ValidString(got) {
			t.Errorf("orDash(%q) = %q, which is not valid UTF-8", tc.in, got)
		}
		if n := utf8.RuneCountInString(got); n > titleColumnRunes {
			t.Errorf("orDash(%q) kept %d runes, the column allows %d", tc.in, n, titleColumnRunes)
		}
		if !strings.HasPrefix(tc.in, got) {
			t.Errorf("orDash(%q) = %q, which is not a prefix of the title — the cut split a rune", tc.in, got)
		}
	}
}

// C15 pins: the -class/-title flags are a conjunction, "no matching window" is a
// non-zero exit, and the map-state column is labelled after what it prints.
func TestWindowsFiltersAreAConjunctionAndEmptyIsAnError(t *testing.T) {
	list := []automation.WindowInfo{
		{IDHex: "0x1", Class: "scrcpy", Instance: "scrcpy", Title: "Pixel 3a", MapState: "IsViewable"},
		{IDHex: "0x2", Class: "firefox", Instance: "Navigator", Title: "Pixel map", MapState: "IsUnMapped"},
		{IDHex: "0x3", Class: "scrcpy", Instance: "scrcpy", Title: "Galaxy", MapState: "IsViewable"},
	}
	// AND: both flags must hold — the HTTP selector would keep 0x2 and 0x3 too.
	kept := filterWindows(list, "scrcpy", "Pixel")
	if len(kept) != 1 || kept[0].IDHex != "0x1" {
		t.Fatalf("filter kept %v, want only 0x1", kept)
	}
	var buf bytes.Buffer
	if err := reportWindows(&buf, kept, list, "scrcpy", "Pixel", false, ":0"); err != nil {
		t.Fatalf("a non-empty listing must succeed: %v", err)
	}
	if !strings.Contains(buf.String(), "MAP_STATE") {
		t.Errorf("table header does not name the state column honestly: %q", buf.String())
	}
	if strings.Contains(buf.String(), "\tMAPPED") {
		t.Errorf("the old MAPPED header (printing map_state strings) is back: %q", buf.String())
	}
	// Filter matched nothing: an error (cli.go: exit 1), not a printed line with 0.
	buf.Reset()
	none := filterWindows(list, "scrcpy", "no-such-title")
	if len(none) != 0 {
		t.Fatalf("expected an empty filter result")
	}
	err := reportWindows(&buf, none, list, "scrcpy", "no-such-title", false, ":0")
	if err == nil || !strings.Contains(err.Error(), "no window matches") {
		t.Errorf("empty filter result returned %v, want a naming error (exit non-zero)", err)
	}
	// The JSON form still emits the empty body, then reports the miss.
	buf.Reset()
	if err := reportWindows(&buf, none, list, "scrcpy", "no-such-title", true, ":0"); err == nil {
		t.Error("JSON form claimed success on an empty filter result")
	}
	if !strings.Contains(buf.String(), `"count": 0`) {
		t.Errorf("JSON body missing from the empty answer: %q", buf.String())
	}
}
