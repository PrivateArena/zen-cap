package xwindow

import (
	"context"
	"errors"
	"fmt"
	"image"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"

	"autobox/board"
)

// ErrServerGone is returned by Pump, EXACTLY ONCE, when the X connection
// dies: xgb's WaitForEvent returns (nil, nil) — not an error — and every
// later call returns (nil, nil) too. Treating that as "an event we do not
// know" is the FM24 incident (dummytarget wrote 1.8 GB of log before it was
// caught). The owner (rows 19/28) cancels its context and exits on this.
//
// (Named exported, not errServerGone as the task sketch has it, because the
// Live tests live in package main of cmd/autobox and must match it with
// errors.Is. Deviation, reported.)
var ErrServerGone = errors.New("xwindow: X server connection closed (WaitForEvent returned no event and no error)")

// maxPumpAsyncNotes rate-limits the NOTE lines for async X errors, the
// dummytarget/main.go:147-152 pattern (an unbounded NOTE writer on a wedged
// connection is how that harness filled gigabytes of log).
const maxPumpAsyncNotes = 8

// Pump forwards every X event to out as a board.Raw. It runs on ONE goroutine
// and calls ONLY Conn.WaitForEvent — never a request (the owner goroutine
// owns requests, plan §1; xgb is thread-safe, doc.go:7, so the two may share
// the connection).
//
// Coordinate rule (FM10): Root comes STRAIGHT from the event
// (ButtonPressEvent.RootX/RootY), never derived from a cached origin — the
// whole point of the fixture is that "the engine's client→root translation
// was right" stays falsifiable. Client comes from EventX/EventY; for events
// selected on the ROOT (a press that MISSED the board, FM8) Scope is "root"
// and Client is left zero, per board.Raw's documented convention.
//
// Structure events (Map/Unmap/Configure) carry SIZE ONLY — ConfigureNotify's
// x/y are parent-relative under a reparenting WM and using them as root
// coordinates is FM11; the origin lives in LiveGeometry/TranslateCoordinates.
//
// Shutdown semantics, stated exactly, because xgb v1.3.0 has NO
// WaitForEventWithTimeout (verified against the module source: xgb.go:649
// WaitForEvent / xgb.go:657 PollForEvent are the only event-read APIs):
//
//   - ctx cancellation is observed BEFORE each WaitForEvent and while
//     sending to out, so a Pump that is receiving events or backed-up exits
//     promptly;
//   - a Pump parked in WaitForEvent on an IDLE connection exits when the
//     owner closes the connection — Window.Close() (row 14) is the ordered
//     shutdown step in row 28 ("on ctx done: ... xwindow.Close") and
//     Conn.Close makes WaitForEvent return (nil,nil); Pump then returns
//     ErrServerGone. Callers that cancel ctx and wait for Pump WITHOUT
//     closing must expect the last event to be the wake-up; the sandbox loop
//     always closes.
//   - on server death Pump returns ErrServerGone exactly once and does not
//     spin (the return itself is the anti-spin: there is no retry loop).
//
// Events received by New (the MapNotify wait) are replayed first, so the
// owner sees its own MapNotify through Pump and never as a lost event.
func (w *Window) Pump(ctx context.Context, out chan<- board.Raw) error {
	w.mu.Lock()
	pre := w.pre
	w.pre = nil
	w.mu.Unlock()
	for _, ev := range pre {
		if err := w.emit(ev, out, ctx); err != nil {
			return err
		}
	}

	asyncNotes := 0
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		ev, xerr := w.conn.WaitForEvent()
		if ev == nil && xerr == nil {
			// (nil,nil) means the connection is closed — terminal, once,
			// no spin (FM24).
			return ErrServerGone
		}
		if xerr != nil {
			// Async X error routed to the event stream (unchecked request
			// gone wrong). Not our event to deliver; NOTE it, rate-limited.
			if asyncNotes < maxPumpAsyncNotes {
				asyncNotes++
				fmt.Printf("NOTE pump: async X error: %v\n", xerr)
				if asyncNotes == maxPumpAsyncNotes {
					fmt.Println("NOTE pump: (further async X error notes suppressed)")
				}
			}
			continue
		}
		if err := w.emit(ev, out, ctx); err != nil {
			return err
		}
	}
}

// emit translates one xgb event and, if it is ours to report, sends it to
// out (honouring ctx). It returns a non-nil error only to STOP the pump:
// ctx cancellation or server death while blocked on the send (back-pressure:
// a dropped press is a missing click, so we block the reader instead of
// dropping — plan §3).
func (w *Window) emit(ev xgb.Event, out chan<- board.Raw, ctx context.Context) error {
	r, ok := w.translate(ev)
	if !ok {
		return nil
	}
	select {
	case out <- r:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// translate is the pure event->Raw mapping (no I/O), shared by the replay of
// the pre-pump events and the live loop. ok=false means "not forwarded":
// events on foreign windows, and the structural ones we do not model.
func (w *Window) translate(ev xgb.Event) (board.Raw, bool) {
	switch e := ev.(type) {
	// NOTE: event VALUES, not pointers — xgb v1.3.0 registers value
	// constructors (.scratch/xvfb-lab/README.md finding 4); a
	// `case *xproto.ButtonPressEvent:` would silently never match.
	case xproto.ButtonPressEvent:
		scope, ok := w.scope(e.Event, e.Child)
		if !ok {
			return board.Raw{}, false
		}
		r := board.Raw{Kind: board.RawPress, Scope: scope, Detail: uint8(e.Detail),
			Root: image.Point{X: int(e.RootX), Y: int(e.RootY)}, State: e.State,
			T: time.Now()}
		if scope == "client" {
			r.Client = image.Point{X: int(e.EventX), Y: int(e.EventY)}
		}
		return r, true
	case xproto.ButtonReleaseEvent:
		scope, ok := w.scope(e.Event, e.Child)
		if !ok {
			return board.Raw{}, false
		}
		r := board.Raw{Kind: board.RawRelease, Scope: scope, Detail: uint8(e.Detail),
			Root: image.Point{X: int(e.RootX), Y: int(e.RootY)}, State: e.State,
			T: time.Now()}
		if scope == "client" {
			r.Client = image.Point{X: int(e.EventX), Y: int(e.EventY)}
		}
		return r, true
	case xproto.MotionNotifyEvent:
		scope, ok := w.scope(e.Event, e.Child)
		if !ok {
			return board.Raw{}, false
		}
		r := board.Raw{Kind: board.RawMotion, Scope: scope,
			Root: image.Point{X: int(e.RootX), Y: int(e.RootY)}, State: e.State,
			T: time.Now()}
		if scope == "client" {
			r.Client = image.Point{X: int(e.EventX), Y: int(e.EventY)}
		}
		return r, true
	case xproto.KeyPressEvent:
		return w.keyRaw(board.RawKeyPress, uint8(e.Detail), e.State, e.RootX, e.RootY, e.EventX, e.EventY, e.Event)
	case xproto.KeyReleaseEvent:
		return w.keyRaw(board.RawKeyRelease, uint8(e.Detail), e.State, e.RootX, e.RootY, e.EventX, e.EventY, e.Event)
	case xproto.ExposeEvent:
		if xproto.Window(e.Window) != w.win {
			return board.Raw{}, false
		}
		return board.Raw{Kind: board.RawExpose, Scope: "client",
			Region: image.Rect(int(e.X), int(e.Y), int(e.X)+int(e.Width), int(e.Y)+int(e.Height)),
			T:      time.Now()}, true
	case xproto.MapNotifyEvent:
		if xproto.Window(e.Window) != w.win {
			return board.Raw{}, false // helper map is bookkeeping, not board state
		}
		// MapNotify carries no size; the owner re-reads it via LiveGeometry
		// (row 20's MarkAll + repaint), so Region stays zero — SIZE ONLY
		// means "whatever it is now", never e.X/e.Y.
		return board.Raw{Kind: board.RawMap, Scope: "client", T: time.Now()}, true
	case xproto.UnmapNotifyEvent:
		if xproto.Window(e.Window) != w.win {
			return board.Raw{}, false
		}
		return board.Raw{Kind: board.RawMap, Scope: "client", T: time.Now()}, true
	case xproto.ConfigureNotifyEvent:
		if xproto.Window(e.Window) != w.win {
			return board.Raw{}, false
		}
		// SIZE ONLY (FM11): e.X/e.Y are parent-relative under a reparenting
		// WM; forwarding them as root coordinates would bake the frame
		// offset into the board. The Region here is (0,0,w,h).
		return board.Raw{Kind: board.RawConfigure, Scope: "client",
			Region: image.Rect(0, 0, int(e.Width), int(e.Height)), T: time.Now()}, true
	case xproto.MappingNotifyEvent:
		// Documented limitation (§4.5): the keymap is NOT reloaded; report a
		// NOTE so the ledger sees the drift, keep decoding with the startup
		// table.
		fmt.Printf("NOTE keymap changed on the server (request=%d first_keycode=%d count=%d); autobox keeps the keymap loaded at startup (documented limitation, plan §4.5)\n",
			e.Request, uint8(e.FirstKeycode), e.Count)
		return board.Raw{}, false
	default:
		return board.Raw{}, false
	}
}

// keyRaw decodes a key event; unknown keycodes (no keysym / outside the
// loaded range) are NOT skipped — they arrive with Key left empty and the
// raw keycode in Detail, because "a key we cannot name" is still evidence
// the engine typed something. (The plan's "skip unknown keycodes gracefully"
// means "do not fail", not "drop the event".)
func (w *Window) keyRaw(kind board.RawKind, keycode uint8, state uint16, rootX, rootY, evX, evY int16, eventWin xproto.Window) (board.Raw, bool) {
	scope, ok := w.scope(eventWin, 0)
	if !ok {
		return board.Raw{}, false
	}
	r := board.Raw{Kind: kind, Scope: scope, Detail: keycode, State: state,
		Root: image.Point{X: int(rootX), Y: int(rootY)}, T: time.Now()}
	if scope == "client" {
		r.Client = image.Point{X: int(evX), Y: int(evY)}
	}
	if w.km != nil {
		r.Key = w.km.Name(keycode, state)
	}
	return r, true
}

// scope classifies the window an event was delivered to: "client" for our
// window (or the helper twin — same board, same reporting bucket), "root"
// for events selected on the root (a press that MISSED the board, §2.2).
// Anything else (a foreign window selected the event; not ours to report)
// returns ok=false.
func (w *Window) scope(eventWin, child xproto.Window) (string, bool) {
	switch eventWin {
	case w.win:
		return "client", true
	case w.root:
		return "root", true
	case w.helper:
		if w.helper != 0 {
			return "client", true
		}
		return "", false
	default:
		_ = child
		return "", false
	}
}
