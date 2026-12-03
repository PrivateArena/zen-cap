package board

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Event is the classified input event, exactly the §4.3 field set — the JSON
// is the contract (api/schema.go will alias it). Every classification INPUT
// (moved, dist_px, drag_threshold_px, in_target, client, root, the press/
// release hits) travels with the classification so "why is this a click" is
// answerable from the event alone (§4.5).
//
// Seq is stamped by the OWNER (Board.NextSeq) before Append; the machine and
// the ring never invent one. Checks is stamped by the sandbox (row 21), not
// by board.
type Event struct {
	Seq  uint64 `json:"seq"`
	Kind string `json:"kind"` // press|release|click|double_click|drag|scroll|key|unmatched_press|pin_moved|scope_note
	// Scope "client"|"root": root means the click MISSED the board (§4.3).
	Scope              string       `json:"scope"`
	InWindow           bool         `json:"in_window"` // pointer/press inside the client drawable
	InTarget           bool         `json:"in_target"` // press_hit.found — did it land on a pin/zone at all
	Moved              bool         `json:"moved"`     // exceeded the drag threshold
	DistPx             int          `json:"dist_px"`   // press->release distance
	DragThresholdPx    int          `json:"drag_threshold_px"`
	MonoMS             int64        `json:"mono_ms"`
	Client             []int        `json:"client"`          // window-client px (space of Step.X/Y, window scope)
	Root               []int        `json:"root"`            // root px, FROM THE EVENT (space XTEST used)
	RootFromEvent      bool         `json:"root_from_event"` // true for client button events; false only for root scope
	Button             string       `json:"button,omitempty"`
	To                 []int        `json:"to_client,omitempty"`
	DurationMS         int64        `json:"duration_ms,omitempty"`
	PressHit           *Hit         `json:"press_hit,omitempty"`
	ReleaseHit         *Hit         `json:"release_hit,omitempty"`
	Trail              []TrailPoint `json:"trail,omitempty"`                  // capped + decimated
	GapFromPrevClickMS *int64       `json:"gap_from_prev_click_ms,omitempty"` // click_gap evidence
	Key                string       `json:"key,omitempty"`                    // keysym name; modifiers excluded (counted, see checks)
	ReleaseMS          *int64       `json:"release_ms,omitempty"`             // filled when the matching release arrives
	ScrollTicks        int          `json:"scroll_ticks,omitempty"`
	ScrollDir          string       `json:"scroll_dir,omitempty"` // up|down|left|right, zen-cap's convention
	State              uint16       `json:"state_mask,omitempty"`
	Held               []string     `json:"held"`   // buttons still down at report time: stuck-button evidence
	Checks             []string     `json:"checks"` // check ids active at this seq (stamped by sandbox, row 21)
	// Note carries the anomaly text the stdout protocol shows (note=...):
	// "unmatched" on a release with no pending press, "MISSED the board" on a
	// root-scope press (§4.4). §4.3's struct lacks the field but §4.4/§4.5
	// require the data; added here and reported as a deviation.
	Note string `json:"note,omitempty"`
}

// TrailPoint is one motion sample of a drag (the plan references TrailPoint
// in §4.3 without spelling it; shape chosen here — mono_ms + client px).
type TrailPoint struct {
	MonoMS int64 `json:"mono_ms"`
	Client []int `json:"client"`
}

// KindSet filters event kinds for Since/Wait. The zero value (nil) matches
// EVERY kind, which is what the API sends when ?kind= is absent.
type KindSet map[string]struct{}

// knownKind is the closed set from the Event.Kind comment; a function, not a
// package-level map, so nothing mutable exists at package scope (§1).
func knownKind(k string) bool {
	switch k {
	case "press", "release", "click", "double_click", "drag", "scroll",
		"key", "unmatched_press", "pin_moved", "scope_note":
		return true
	}
	return false
}

// ParseKinds parses the API's comma list ("click,drag"). An empty/blank-only
// list yields a nil KindSet (match-all). An unknown name is an error naming
// the accepted set, so the handler can turn it into the plan's 400.
func ParseKinds(s string) (KindSet, error) {
	parts := strings.Split(s, ",")
	ks := KindSet{}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !knownKind(p) {
			return nil, fmt.Errorf("unknown event kind %q (accepted: press, release, click, double_click, drag, scroll, key, unmatched_press, pin_moved, scope_note)", p)
		}
		ks[p] = struct{}{}
	}
	if len(ks) == 0 {
		return nil, nil
	}
	return ks, nil
}

// Matches reports whether kind passes the filter. nil == match-all.
func (ks KindSet) Matches(kind string) bool {
	if ks == nil {
		return true
	}
	_, ok := ks[kind]
	return ok
}

// errRingClosed is the sentinel Wait returns once Broadcast() has run;
// ErrRingClosed is the exported handle to the SAME error so a later api
// package can errors.Is it without string-matching.
var (
	ErrRingClosed = errors.New("event ring closed")
	errRingClosed = ErrRingClosed
)

// EventRing is a fixed-capacity ring of classified events, guarded by its
// own mutex — the ONE piece of board state a non-owner goroutine may touch
// (a parked /events/wait reader; §2.3). Seqs are assigned by the owner and
// are process-monotonic and never reset; the ring only stores them.
//
// Eviction: appending to a full ring overwrites the OLDEST event, advances
// firstSeq to the seq of the next survivor and increments dropped, so an
// evicted seq is distinguishable from one that never existed (§2.1).
type EventRing struct {
	mu           sync.Mutex
	buf          []Event
	n, next, cap int    // n = live count, next = write cursor
	firstSeq     uint64 // seq of the oldest event still stored
	dropped      uint64 // events evicted (never returned to a reader)
	// --- machinery required by Wait/Broadcast/MarkButton (not in the row-6
	// field sketch, which lists the semantic state only):
	closed bool          // set by Broadcast; sticky
	wake   chan struct{} // closed+replaced on every Append / Broadcast
	held   map[byte]bool // physical button state (MarkButton)
}

// NewEventRing builds a ring of the given capacity; cap <= 0 selects
// DefaultRingCap (4096, the --max-events default, FM19).
func NewEventRing(cap int) *EventRing {
	if cap <= 0 {
		cap = DefaultRingCap
	}
	return &EventRing{
		buf:  make([]Event, cap),
		cap:  cap,
		wake: make(chan struct{}),
		held: make(map[byte]bool),
	}
}

// Append stores e (oldest evicted on overflow) and wakes parked waiters.
func (r *EventRing) Append(e Event) {
	r.mu.Lock()
	if r.n == r.cap {
		// Evict the oldest: it sits AT the write cursor (next == read pos
		// when full). first_seq advances to the seq of the next survivor.
		second := (r.next + 1) % r.cap
		r.firstSeq = r.buf[second].Seq
		r.dropped++
		r.n--
	} else if r.n == 0 {
		r.firstSeq = e.Seq
	}
	r.buf[r.next] = e
	r.next = (r.next + 1) % r.cap
	r.n++
	// Wake every parked waiter (they re-check their predicate).
	wake := r.wake
	r.wake = make(chan struct{})
	close(wake)
	r.mu.Unlock()
}

// Since returns stored events with Seq >= since (INCLUSIVE — the cursor is
// "the next seq you have not read yet", see Board.NextSeq), oldest first,
// passing the kinds filter, at most limit (limit <= 0 == no cap; the api
// layer enforces 1..500 per its own bound). The second return is the cursor
// to pass NEXT: last returned seq + 1, or `since` unchanged if nothing was
// returned.
func (r *EventRing) Since(seq uint64, kinds KindSet, limit int) ([]Event, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sinceLocked(seq, kinds, limit)
}

func (r *EventRing) sinceLocked(seq uint64, kinds KindSet, limit int) ([]Event, uint64) {
	out := []Event{}
	next := seq
	start := (r.next - r.n + r.cap) % r.cap
	for i := 0; i < r.n; i++ {
		e := r.buf[(start+i)%r.cap]
		if e.Seq < seq || !kinds.Matches(e.Kind) {
			continue
		}
		if limit > 0 && len(out) >= limit {
			break
		}
		out = append(out, e)
		next = e.Seq + 1
	}
	return out, next
}

// Last returns the newest stored event, or false on an empty ring.
func (r *EventRing) Last() (Event, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.n == 0 {
		return Event{}, false
	}
	return r.buf[(r.next-1+r.cap)%r.cap], true
}

// Wait blocks until at least min matching events with Seq >= since are
// available (min < 1 treated as 1) and returns them. It returns:
//
//   - the events, the instant enough matching events are appended;
//   - ctx.Err() (errors.Is(context.DeadlineExceeded) for a timeout) when the
//     context dies first;
//   - errRingClosed the moment Broadcast() runs while parked (FM31 — a
//     parked /events/wait must never hold the process open).
//
// Events already present satisfy the predicate BEFORE the closed check, so
// shutdown does not swallow an answer that is already true.
func (r *EventRing) Wait(ctx context.Context, since uint64, kinds KindSet, min int) ([]Event, error) {
	if min < 1 {
		min = 1
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r.mu.Lock()
		evs, _ := r.sinceLocked(since, kinds, min)
		closed := r.closed
		wake := r.wake
		r.mu.Unlock()
		if len(evs) >= min {
			return evs, nil
		}
		if closed {
			return nil, errRingClosed
		}
		select {
		case <-wake:
			// something changed; re-check the predicate
		case <-ctx.Done():
			// final check: an append may have raced the cancellation, and
			// an answer that is already true beats an error
			r.mu.Lock()
			evs2, _ := r.sinceLocked(since, kinds, min)
			closed2 := r.closed
			r.mu.Unlock()
			if len(evs2) >= min {
				return evs2, nil
			}
			if closed2 {
				return nil, errRingClosed
			}
			return nil, ctx.Err()
		}
	}
}

// Broadcast marks the ring closed and wakes every parked waiter with
// errRingClosed. Called on POST /shutdown and on run-context cancel, exactly
// once each; repeat calls are harmless. Appends still succeed after close
// (teardown still records events while flushing).
func (r *EventRing) Broadcast() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	wake := r.wake
	r.wake = make(chan struct{})
	close(wake)
}

// RingStat is the ring's health snapshot (api Health's `events` object minus
// ring_usage_pct, which the api layer derives from count/cap; named Stat per
// the task, since the plan calls the type RingStat in §4.3).
type RingStat struct {
	Count    int    `json:"count"`
	Cap      int    `json:"cap"`
	FirstSeq uint64 `json:"first_seq"`
	Dropped  uint64 `json:"dropped"`
}

// Stat reports {count, cap, first_seq, dropped} under lock.
func (r *EventRing) Stat() RingStat {
	r.mu.Lock()
	defer r.mu.Unlock()
	return RingStat{Count: r.n, Cap: r.cap, FirstSeq: r.firstSeq, Dropped: r.dropped}
}

// MarkButton records the physical state of a pointer button (1..7 as X
// numbers them: 1 left, 2 middle, 3 right, 4..7 wheel). down=true on press,
// false on release — the ring is the single source for Health.held_buttons,
// so ReleaseAllButtons-style engine cleanups and missed releases become
// visible stuck-button evidence instead of mystery.
func (r *EventRing) MarkButton(b byte, down bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if down {
		r.held[b] = true
	} else {
		delete(r.held, b)
	}
}

// HeldButtons lists the buttons currently down as decimal X button numbers
// ("1","4"), sorted ascending — Event.held uses the same spelling so a
// reader never meets two formats (the stdout `button=left` pretty-name is a
// row-21 formatting concern).
func (r *EventRing) HeldButtons() []string {
	r.mu.Lock()
	bs := make([]byte, 0, len(r.held))
	for b, down := range r.held {
		if down {
			bs = append(bs, b)
		}
	}
	r.mu.Unlock()
	sort.Slice(bs, func(i, j int) bool { return bs[i] < bs[j] })
	out := make([]string, 0, len(bs))
	for _, b := range bs {
		out = append(out, strconv.FormatUint(uint64(b), 10))
	}
	return out
}
