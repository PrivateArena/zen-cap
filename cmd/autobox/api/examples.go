// examples.go — the ExampleResponse documents of GET /actions, GENERATED
// from real values (D11: /actions is the machine-readable contract an agent
// trusts over prose, so a drifted example is the same bug class as a wrong
// endpoint). Every example that is a serialization of a code-owned shape
// (ViewPin, ViewZone, Geometry, Health, EventsResponse, the spec.File scene)
// is built HERE from a fixture run through the SAME mappers the handlers use
// — viewPinFrom, sceneFromView, encoding/json — and the routes() table embeds
// the resulting string. A field added to ViewPin or a rounding rule changed
// therefore rewrites its own example; nothing can drift silently.
//
// The fixtures model the DEFAULT board the examples' requests assume: the
// 372x800 shopee_plate scene at capture.scope window (capture_w 372), the
// window at root (0,0). TestActionsPinExamplesMatchRealCalls replays the
// documented requests against a live test board of exactly that size and
// compares the handler's answer to the documented example BYTE FOR BYTE.
package api

import (
	"encoding/json"

	"autobox/board"
	"autobox/spec"
)

// exampleW/H/CaptureW are the geometry of the board every example documents.
const (
	exampleW        = 372
	exampleH        = 800
	exampleCaptureW = 372
)

// example1x1B64 is the 1×1 PNG the POST /pins example uploads (70 bytes,
// sha256 c414cd0e204d…).
const example1x1B64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic("api: example fixture does not marshal: " + err.Error())
	}
	return string(b)
}

func must(err error) {
	if err != nil {
		panic("api: example fixture: " + err.Error())
	}
}

// exampleBoard returns the fixture board: 372x800, capture_w 372, flat
// 202020 — the board `./box.sh up` boots.
func exampleBoard() *board.Board {
	bg, err := spec.Background{Mode: "flat", Color: "202020"}.BackgroundToBoard()
	must(err)
	return board.New(exampleW, exampleH, exampleCaptureW, bg)
}

// pinFrom builds a board.Pin exactly the way the handlers do:
// source → spec.ProbeAndDecode → spec.ToPinOpts → board.NewPin →
// ResolveRender(board.CaptureW). It is NOT attached to the board.
func pinFrom(b *board.Board, sp spec.Pin) *board.Pin {
	lim := spec.DefaultLimits()
	var src spec.Source
	var err error
	if sp.ImageB64 != "" {
		src, err = sp.ImageB64ToSource(lim)
	} else {
		src, err = spec.ResolveImage("", "", sp.Image)
	}
	must(err)
	pi, err := spec.ProbeAndDecode(src, lim)
	must(err)
	opts, err := sp.ToPinOpts()
	must(err)
	pin, err := board.NewPin(sp.ID, pi, opts)
	must(err)
	must(pin.ResolveRender(b.CaptureW))
	return pin
}

// cropPinSpec is the 112x20 embedded crop (a real asset, "embed" origin →
// image_origin "spec") the GET /pins/{id}, PATCH and POST /zones examples
// document: at [0,40], scale_ref_w 682, one whole-sprite zone.
func cropPinSpec(visible bool) spec.Pin {
	p := spec.Pin{
		ID:        "december_crop",
		Image:     "autobox://imgs/save_december_crop.png",
		ScaleRefW: 682,
		At:        []int{0, 40},
		Zones:     []spec.Zone{{ID: "claim_btn", Rect: []int{0, 0, 112, 20}}},
	}
	p.Visible = &visible
	return p
}

// exampleViewPin is the ViewPin the GET /pins/{id} example documents.
func exampleViewPin(visible bool) ViewPin {
	b := exampleBoard()
	pin := pinFrom(b, cropPinSpec(visible))
	must(b.Upsert(pin))
	return viewPinFrom(b.ViewAt(Geometry{}).Pins[0])
}

// examplePinJSONs are the generated example responses (package-level: a
// broken fixture panics at init, i.e. at every test run, never in the wild).
var (
	// postPinExampleJSON: the POST /pins example body (1×1 upload, at [0,40],
	// scale_ref_w 682, one 1×1 zone) applied to the 372-wide example board.
	// render [1,1] (round(1*372/682)=1), render_scale 1, engine_scale
	// 372/682, at_engine_scale true, image sha256 of the uploaded bytes.
	postPinExampleJSON = func() string {
		b := exampleBoard()
		sp := spec.Pin{
			ID:        "december_crop",
			ImageB64:  example1x1B64,
			At:        []int{0, 40},
			ScaleRefW: 682,
			Zones:     []spec.Zone{{ID: "claim_btn", Rect: []int{0, 0, 1, 1}}},
		}
		pin := pinFrom(b, sp)
		must(b.Upsert(pin))
		return mustJSON(viewPinFrom(b.ViewAt(Geometry{}).Pins[0]))
	}()

	getPinExampleJSON   = mustJSON(exampleViewPin(true))
	patchPinExampleJSON = mustJSON(exampleViewPin(false))

	// postZonesExampleJSON: the zone of the POST /zones example request
	// ([61,4,40,11] SOURCE px on the 112x20 crop rendered 61x11) mapped
	// through the same board.Pin.MapRect the painter and hit-test use.
	postZonesExampleJSON = func() string {
		b := exampleBoard()
		sp := cropPinSpec(true)
		sp.Zones = []spec.Zone{{ID: "claim_btn", Rect: []int{61, 4, 40, 11}}}
		pin := pinFrom(b, sp)
		must(b.Upsert(pin))
		pv := b.ViewAt(Geometry{}).Pins[0]
		for _, z := range pv.ZonesOut {
			if z.ID == "claim_btn" {
				return mustJSON(viewZoneFrom(z))
			}
		}
		panic("api: example zone vanished")
	}()

	// postBoardExampleJSON / getBoardExampleJSON: the sceneFromView answers
	// for the scenes the two example requests describe (POST /board: the
	// plate only; GET /board: plate + crop, the booted shopee_plate scene).
	postBoardExampleJSON = func() string {
		b := exampleBoard()
		must(b.Upsert(pinFrom(b, spec.Pin{
			ID:    "plate",
			Image: "autobox://imgs/shopee_plate_372.png",
			At:    []int{0, 40},
		})))
		return mustJSON(sceneFromView(b.ViewAt(Geometry{})))
	}()

	getBoardExampleJSON = func() string {
		b := exampleBoard()
		must(b.Upsert(pinFrom(b, spec.Pin{
			ID:    "plate_frame",
			Image: "autobox://imgs/shopee_plate_372.png",
			At:    []int{0, 40},
		})))
		must(b.Upsert(pinFrom(b, cropPinSpec(true))))
		return mustJSON(sceneFromView(b.ViewAt(Geometry{})))
	}()

	// exampleGeometry is the GET /geometry answer on the example board
	// (window-scoped: capture_w == client width).
	exampleGeometryJSON = mustJSON(Geometry{
		WinID:         "0x3a00001",
		Client:        board.Rect{X: 0, Y: 0, W: exampleW, H: exampleH},
		Frame:         board.Rect{X: 0, Y: 0, W: exampleW, H: exampleH},
		RootSize:      board.Rect{W: 1280, H: 800},
		CaptureW:      exampleCaptureW,
		MapState:      "viewable",
		Depth:         24,
		BPP:           32,
		ObscuredAbove: []uint32{},
	})

	// exampleClick is the click event the /events endpoints' examples share.
	exampleClick = Event{
		Seq: 4, Kind: "click", Scope: "client",
		InWindow: true, InTarget: true,
		DragThresholdPx: 3, MonoMS: 12345,
		Client:        []int{186, 220},
		Root:          []int{186, 220},
		RootFromEvent: true,
		Button:        "1",
		Held:          []string{},
		Checks:        []string{},
	}

	exampleEventsResponseJSON = mustJSON(EventsResponse{
		Events:   []Event{exampleClick},
		FirstSeq: 0, NextSeq: 5, Dropped: 0, ClearedThroughSeq: 0,
	})

	exampleEventsLastJSON = mustJSON(exampleClick)

	// exampleEventsWaitJSON: the same shape plus the press_hit evidence.
	exampleEventsWaitJSON = mustJSON(EventsResponse{
		Events: func() []Event {
			e := exampleClick
			e.PressHit = &Hit{
				Found: true, Pin: "plate", Zone: "claim_btn",
				Center: []int{184, 221}, Offset: []int{2, -1}, Distance: 2,
			}
			return []Event{e}
		}(),
		FirstSeq: 0, NextSeq: 5, Dropped: 0, ClearedThroughSeq: 0,
	})

	exampleHealthJSON = mustJSON(Health{
		Status: "ok", Ready: true, Version: "0.1.0", Display: ":99",
		WinID: "0x3a00001", HTTP: "127.0.0.1:4446", PID: 4242, UptimeMS: 5120, Seq: 4,
		Events: HealthEvents{
			RingStat:          board.RingStat{Count: 4, Cap: 4096, FirstSeq: 0, Dropped: 0},
			Count:             4,
			ClearedThroughSeq: 0,
			RingUsagePct:      0.1,
		},
		Pins:         CountStat{Count: 2},
		ModifierKeys: 2,
		HeldButtons:  []string{},
		Checks:       []Check{},
	})

	examplePointerJSON = mustJSON(PointerReply{
		Root: []int{186, 220}, Client: []int{186, 220}, InWindow: true,
	})

	exampleCompareJSON = mustJSON(Compare{
		Status: "identical", Identical: true, MaxChannelDiff: 0, DiffPixels: 0,
		Rect: []int{33, 42, 21, 5},
	})
)

// exampleActionsResponseJSON: the /actions example shows the FIRST doc of a
// real catalog call; it is inherently truncated (one of 23), so it is built
// from the SAME ActionDoc the routes() table carries for GET /health — the
// only honest way to keep the nested params/errors from drifting.
func exampleActionsResponseJSON(healthDoc ActionDoc) string {
	return mustJSON(ActionsResponse{
		Status:  "success",
		Count:   23,
		Actions: []ActionDoc{healthDoc},
	})
}
