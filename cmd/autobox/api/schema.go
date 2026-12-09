// Package api is blueprint rows 23-26 (plan §4.3): the HTTP/JSON face of
// autobox. Every handler is `decode → limits → sb.Do/Peek(closure captures
// the reply) → writeJSON` — no geometry logic (it lives in board), no X
// access except through Ctx.P inside the owner. The success/error envelope
// copies the parent's shape (api_automation.go:1432/:1443, READ ONLY, never
// imported): {"status":"error","error":...,"code":...}.
//
// Barrier contract (§2.1): a 200 from a Do-backed endpoint (POST /board,
// POST /pins, DELETE /pins/{id}, POST /zones, PATCH /pins/{id}) means the
// pixels are in the X server — the next capture cannot observe a stale
// frame. Peek-backed endpoints never repaint but are still serialised on the
// owner, so a Readback can never interleave a chunked Present (FM2).
//
// Coordinate-space rule (§4.3): `*_client`/`client` is window-client space
// (== Step.X/Y for a window-scoped run); `*_root`/`root` is root space (==
// what XTEST received) and comes from the event itself. 1 client px == 1
// root px == 1 Step.X unit; there is no device-independent pixel here.
package api

import (
	"autobox/board"
	"autobox/checks"
)

// ONE definition per type (D3): Event, Hit and Geometry are board's; Check
// is checks'. The api aliases them so a response can never drift from the
// producer's shape, and so the schema-lock golden proves it.
type (
	Event    = board.Event
	Hit      = board.Hit
	Geometry = board.Geometry
	Check    = checks.Check
)

// ViewPin is §4.3's ViewPin verbatim, plus one ADDITIVE field: `visible`
// (GET /board must echo what POST /board accepts — the round-trip would
// otherwise lose a hidden pin, and board/snapshot.go's PinView carries the
// flag for exactly this reason).
type ViewPin struct {
	ID                string     `json:"id"`
	Image             string     `json:"image"`        // source path, or "sha256:<12>" for uploads
	ImageOrigin       string     `json:"image_origin"` // "spec"|"http"|"flag" (scheme mapped in handlers.go)
	Natural           []int      `json:"natural"`      // decoded file size
	ScaleRefW         int        `json:"scale_ref_w"`  // PASS THIS AS THE STEP's scale_ref
	At                []int      `json:"at"`           // client px
	Render            []int      `json:"render"`       // px actually painted
	Fit               string     `json:"fit"`
	RenderScale       float64    `json:"render_scale"`         // Render[0]/Natural[0]
	EngineScale       float64    `json:"engine_scale"`         // capture_w/scale_ref_w
	AtEngineScale     bool       `json:"at_engine_scale"`      // false => checks has pinNotAtEngineScale(error)
	EngineScaleInBand bool       `json:"engine_scale_in_band"` // false => the engine WILL refuse (pkg/autodsl/consts.go)
	Visible           bool       `json:"visible"`              // additive (see above)
	ClientRect        []int      `json:"client_rect"`          // [x,y,w,h] client px
	Clipped           bool       `json:"clipped"`              // true => part of the pin is outside the client area
	Zones             []ViewZone `json:"zones,omitempty"`
}

// ViewZone is §4.3's ViewZone verbatim.
type ViewZone struct {
	ID           string `json:"id"`
	RectSource   []int  `json:"rect_source"`    // what was asked (source px)
	RectClient   []int  `json:"rect_client"`    // what it became (client px)
	CenterClient []int  `json:"center_client"`  // a window-scoped script clicks THIS
	CenterRoot   []int  `json:"center_root"`    // XTEST lands HERE (client origin + center_client)
	AreaSourcePx int    `json:"area_source_px"` // 0 => checks emits zoneZeroArea
}

// EventsResponse is the shape of GET /events and the 200 of GET /events/wait
// (§4.3): {"events":[...],"first_seq":F,"next_seq":N,"dropped":D,
// "cleared_through_seq":C}. dropped counts RING EVICTIONS only; a soft clear
// (DELETE /events / POST /reset) is expressed by cleared_through_seq.
type EventsResponse struct {
	Events            []Event `json:"events"`
	FirstSeq          uint64  `json:"first_seq"`
	NextSeq           uint64  `json:"next_seq"`
	Dropped           uint64  `json:"dropped"`
	ClearedThroughSeq uint64  `json:"cleared_through_seq"`
}

// HealthEvents wraps board.RingStat (ONE definition rule — the ring owns
// count/cap/first_seq/dropped) and adds the §4.3 key `ring_usage_pct`,
// computed HERE, not in board: board must not know that the api promises a
// percentage (§2.3 keeps presentation out of state). The outer Count
// shadows RingStat.Count: with the api-level soft clear (see handlers.go
// resetEventCursor) the VISIBLE count is the honest one.
type HealthEvents struct {
	board.RingStat
	Count             int     `json:"count"` // events still visible to GET /events
	ClearedThroughSeq uint64  `json:"cleared_through_seq"`
	RingUsagePct      float64 `json:"ring_usage_pct"`
}

// CountStat is the `pins` object of Health. §4.3 names the type but not its
// fields; {"count":N} is the minimal honest shape (deviation: stated).
type CountStat struct {
	Count int `json:"count"`
}

// Health is §4.3's Health verbatim.
type Health struct {
	Status       string       `json:"status"`
	Ready        bool         `json:"ready"`
	Version      string       `json:"version"`
	Display      string       `json:"display"`
	WinID        string       `json:"win_id"`
	HTTP         string       `json:"http"`
	PID          int          `json:"pid"`
	UptimeMS     int64        `json:"uptime_ms"`
	Seq          uint64       `json:"seq"`
	Events       HealthEvents `json:"events"`
	Pins         CountStat    `json:"pins"`
	ModifierKeys uint64       `json:"modifier_key_events"`
	HeldButtons  []string     `json:"held_buttons"`
	Checks       []Check      `json:"checks"`
}

// Compare is §4.3's Compare verbatim.
type Compare struct {
	Status         string `json:"status"`
	Identical      bool   `json:"identical"`
	MaxChannelDiff int    `json:"max_channel_diff"`
	DiffPixels     int    `json:"diff_pixels"`
	Rect           []int  `json:"rect"`
	Note           string `json:"note,omitempty"`
}

// NoEventYet is the 408 body of GET /events/wait, exactly §2.1's:
// {"status":"no_event_yet","last_seq":M,"waited_ms":3000}. It deliberately
// does NOT wear the error envelope: "not yet" is not an error, and the
// distinct status string is what keeps 408/404/evicted three different
// answers (§2.1).
type NoEventYet struct {
	Status   string `json:"status"`
	LastSeq  uint64 `json:"last_seq"`
	WaitedMS int64  `json:"waited_ms"`
}

// PointerReply is GET /pointer's answer (§4.3: XQueryPointer — root, client,
// in_window).
type PointerReply struct {
	Root     []int `json:"root"`
	Client   []int `json:"client"`
	InWindow bool  `json:"in_window"`
}

// ParamDoc documents one parameter of one route: where it lives, its bound
// and its default (D11: an agent holding only a port must not guess).
type ParamDoc struct {
	Name        string `json:"name"`
	In          string `json:"in"` // "path"|"query"|"body"
	Type        string `json:"type"`
	Required    bool   `json:"required,omitempty"`
	Bound       string `json:"bound,omitempty"`
	Default     string `json:"default,omitempty"`
	Description string `json:"description,omitempty"`
}

// ActionDoc is one entry of the GET /actions catalog (§4.3/D11): every
// route, every param with its bound and default, a CONCRETE example request
// and example response, and the exact error codes the route can return.
type ActionDoc struct {
	Method          string     `json:"method"`
	Path            string     `json:"path"`
	Summary         string     `json:"summary"`
	Params          []ParamDoc `json:"params"`
	Example         string     `json:"example"`
	ExampleResponse string     `json:"example_response"`
	Errors          []string   `json:"errors"`
}

// ActionsResponse wraps the catalog so the body stays an object (jq-friendly
// and extensible), mirroring the parent's catalog answer.
type ActionsResponse struct {
	Status  string      `json:"status"`
	Count   int         `json:"count"`
	Actions []ActionDoc `json:"actions"`
}
