package board

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Row-6 gate, clause 1: append cap+10 -> len==cap, dropped==10, first_seq
// advanced to the oldest SURVIVOR.
func TestRingEviction(t *testing.T) {
	const cap = 10
	r := NewEventRing(cap)
	for i := 0; i < cap+10; i++ {
		r.Append(Event{Seq: uint64(i), Kind: "key", Key: string(rune('a' + i%26))})
	}
	st := r.Stat()
	if st.Count != cap {
		t.Errorf("len = %d, want %d", st.Count, cap)
	}
	if st.Dropped != 10 {
		t.Errorf("dropped = %d, want 10", st.Dropped)
	}
	// Events 0..9 were evicted; the oldest survivor is seq 10.
	if st.FirstSeq != 10 {
		t.Errorf("first_seq = %d, want 10 (advanced past the evicted head)", st.FirstSeq)
	}
	// The surviving window is exactly seqs 10..19, oldest first.
	evs, next := r.Since(0, nil, 0)
	if len(evs) != cap {
		t.Fatalf("Since(0) len = %d, want %d", len(evs), cap)
	}
	for i, e := range evs {
		if want := uint64(10 + i); e.Seq != want {
			t.Fatalf("evs[%d].Seq = %d, want %d (order/window)", i, e.Seq, want)
		}
	}
	if next != cap+10 {
		t.Errorf("next cursor = %d, want %d", next, cap+10)
	}
	// An evicted seq read directly returns nothing but the ring still says
	// where the window starts (evicted != never-existed, §2.1).
	if evs, _ := r.Since(1000, nil, 0); len(evs) != 0 {
		t.Error("Since beyond the head must be empty")
	}
}

func TestRingFirstSeqAndLast(t *testing.T) {
	r := NewEventRing(4)
	if _, ok := r.Last(); ok {
		t.Error("empty ring reported Last")
	}
	r.Append(Event{Seq: 3, Kind: "click"})
	r.Append(Event{Seq: 4, Kind: "drag"})
	if st := r.Stat(); st.FirstSeq != 3 {
		t.Errorf("first_seq = %d, want 3", st.FirstSeq)
	}
	last, ok := r.Last()
	if !ok || last.Kind != "drag" {
		t.Errorf("Last = %+v,%v", last, ok)
	}
}

func TestRingSinceCursorAndKinds(t *testing.T) {
	r := NewEventRing(8)
	seqs := []Event{
		{Seq: 0, Kind: "press"},
		{Seq: 1, Kind: "click"},
		{Seq: 2, Kind: "key"},
		{Seq: 3, Kind: "click"},
		{Seq: 4, Kind: "drag"},
	}
	for _, e := range seqs {
		r.Append(e)
	}
	// since is INCLUSIVE (Board.NextSeq contract).
	evs, next := r.Since(3, nil, 0)
	if len(evs) != 2 || evs[0].Seq != 3 || evs[1].Seq != 4 {
		t.Fatalf("Since(3) = %+v, want seqs 3,4 (inclusive)", evs)
	}
	if next != 5 {
		t.Errorf("next = %d, want 5", next)
	}
	ks, err := ParseKinds("click,drag")
	if err != nil {
		t.Fatal(err)
	}
	evs, next = r.Since(0, ks, 0)
	if len(evs) != 3 {
		t.Fatalf("kind-filtered len = %d, want 3 (click,click,drag)", len(evs))
	}
	if next != 5 {
		t.Errorf("next = %d, want 5", next)
	}
	evs, _ = r.Since(0, ks, 2)
	if len(evs) != 2 {
		t.Errorf("limit=2 gave %d", len(evs))
	}
	// Empty cursor return keeps the cursor.
	evs, next = r.Since(99, ks, 0)
	if len(evs) != 0 || next != 99 {
		t.Errorf("Since(99) = %d events, next %d; want 0, 99", len(evs), next)
	}
}

func TestParseKinds(t *testing.T) {
	ks, err := ParseKinds("click,drag")
	if err != nil || len(ks) != 2 {
		t.Fatalf("ParseKinds = %v, %v", ks, err)
	}
	if ks, err := ParseKinds(""); err != nil || ks != nil {
		t.Errorf("empty list = %v,%v; want nil,nil (match-all)", ks, err)
	}
	if _, err := ParseKinds("click,explode"); err == nil {
		t.Error("unknown kind must error")
	} else if !contains2(err.Error(), "press") { // names the accepted set
		t.Errorf("error should list accepted kinds: %v", err)
	}
	if !KindSet(nil).Matches("anything") {
		t.Error("nil KindSet must match all")
	}
}

func contains2(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// Row-6 gate, clause 2: Wait returns the instant a matching event appears.
// The append happens 10 ms later; the wait must finish in far under the
// 5-second ctx budget (a missed wake-up would hit the deadline and fail).
func TestRingWaitReturnsInstantlyOnMatchingAppend(t *testing.T) {
	r := NewEventRing(8)
	go func() {
		time.Sleep(10 * time.Millisecond)
		r.Append(Event{Seq: 7, Kind: "click"})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	evs, err := r.Wait(ctx, 7, nil, 1)
	el := time.Since(start)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if len(evs) != 1 || evs[0].Kind != "click" {
		t.Fatalf("Wait gave %+v", evs)
	}
	if el > 1*time.Second {
		t.Errorf("Wait took %v; must wake on the append, not poll slowly", el)
	}
	// Already-satisfied predicate returns without parking.
	evs, err = r.Wait(ctx, 7, KindSet{"click": {}}, 1)
	if err != nil || len(evs) != 1 {
		t.Errorf("pre-satisfied Wait = %v, %v", evs, err)
	}
}

// Row-6 gate, clause 3: Wait -> context.DeadlineExceeded on timeout.
func TestRingWaitDeadlineExceeded(t *testing.T) {
	r := NewEventRing(8)
	go func() {
		time.Sleep(10 * time.Millisecond)
		r.Append(Event{Seq: 1, Kind: "key"}) // non-matching kind
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := r.Wait(ctx, 0, KindSet{"click": {}}, 1)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

// Row-6 gate, clause 4 (FM31): Broadcast() while parked -> errRingClosed the
// moment it runs. A parked waiter must never hold the process open.
func TestRingWaitErrRingClosed(t *testing.T) {
	r := NewEventRing(8)
	go func() {
		time.Sleep(10 * time.Millisecond)
		r.Broadcast()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	_, err := r.Wait(ctx, 0, nil, 1)
	if !errors.Is(err, errRingClosed) {
		t.Fatalf("err = %v, want errRingClosed", err)
	}
	if el := time.Since(start); el > 1*time.Second {
		t.Errorf("waited %v after Broadcast; must wake immediately", el)
	}
	// After close, a fresh Wait with an unsatisfiable predicate returns the
	// closed error at once (never parks again).
	if _, err := r.Wait(ctx, 0, nil, 1); !errors.Is(err, errRingClosed) {
		t.Errorf("post-close Wait = %v, want errRingClosed", err)
	}
	// But an already-true predicate still answers (shutdown must not swallow
	// evidence that is already in the ring).
	r.Append(Event{Seq: 2, Kind: "click"})
	if evs, err := r.Wait(ctx, 2, nil, 1); err != nil || len(evs) != 1 {
		t.Errorf("post-close satisfied Wait = %v, %v; want the event", evs, err)
	}
}

// Row-6 gate, clause 5: HeldButtons/MarkButton round-trip.
func TestRingHeldButtonsRoundTrip(t *testing.T) {
	r := NewEventRing(4)
	if h := r.HeldButtons(); len(h) != 0 {
		t.Fatalf("fresh ring held = %v", h)
	}
	r.MarkButton(4, true)
	r.MarkButton(1, true)
	h := r.HeldButtons()
	// sorted decimal X button numbers, ["1","4"] (FM21's spelling).
	if len(h) != 2 || h[0] != "1" || h[1] != "4" {
		t.Fatalf("held = %v, want [1 4]", h)
	}
	r.MarkButton(1, false)
	h = r.HeldButtons()
	if len(h) != 1 || h[0] != "4" {
		t.Fatalf("held after release = %v, want [4]", h)
	}
	// Releasing a button that was never down is a no-op, not a negative.
	r.MarkButton(2, false)
	if h := r.HeldButtons(); len(h) != 1 {
		t.Errorf("stray release changed held to %v", h)
	}
}

// The ring is the ONE mutex-guarded board structure: exercise it under
// -race with concurrent appenders/readers/waiters.
func TestRingConcurrentAccess(t *testing.T) {
	r := NewEventRing(64)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	for g := 0; g < 4; g++ {
		go func(g int) {
			defer func() { done <- struct{}{} }()
			for i := 0; i < 200; i++ {
				r.Append(Event{Seq: uint64(g*1000 + i), Kind: "key"})
				r.MarkButton(byte(g), i%2 == 0)
				r.Stat()
				r.Since(0, nil, 8)
				r.Last()
			}
		}(g)
	}
	go func() {
		defer func() { done <- struct{}{} }()
		_, _ = r.Wait(ctx, 1_000_000, nil, 1) // never satisfied; cancelled below
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	for g := 0; g < 5; g++ {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("goroutine did not finish")
		}
	}
}
