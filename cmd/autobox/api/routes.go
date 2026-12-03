// routes.go — THE table. Handler() registers exactly these patterns and
// GET /actions serves exactly these docs; the S13 completeness test walks
// the *http.ServeMux (Walk) and asserts the two sets are equal, so the
// catalog and the router cannot drift (one table, no drift).
package api

import "net/http"

// routeDef binds one pattern to its handler, its §4.3 barrier and its
// catalog doc. The barrier is deliberately NOT part of ActionDoc (§4.3 fixed
// the ActionDoc field set); it is here so the test report and humans can
// see Do/Peek/none per route.
type routeDef struct {
	pattern string // ServeMux pattern: "METHOD /path[{wildcard}]"
	barrier string // "Do" | "Peek" | "none"
	doc     ActionDoc
	h       http.HandlerFunc
}

func (s *Server) routes() []routeDef {
	return []routeDef{
		{"GET /actions", "none", ActionDoc{
			Method:          "GET",
			Path:            "/actions",
			Summary:         "self-describing catalog: every route, every param with its bound and default, a concrete example request and response, and the exact error codes (mirrors GET /automation/actions)",
			Params:          nil,
			Example:         `curl -s http://127.0.0.1:4446/actions`,
			ExampleResponse: `{"status":"success","count":23,"actions":[{"method":"GET","path":"/health","summary":"liveness, ready flag, counters, held_buttons, self-check ledger","params":[],"example":"curl -s http://127.0.0.1:4446/health","errors":["405"]}]}`,
			Errors:          []string{"405"},
		}, s.handleActions},

		{"GET /health", "Peek", ActionDoc{
			Method:          "GET",
			Path:            "/health",
			Summary:         "liveness, ready flag, counters, held_buttons, self-check ledger. Exempt from the not_ready gate.",
			Params:          nil,
			Example:         `curl -s http://127.0.0.1:4446/health`,
			ExampleResponse: `{"status":"ok","ready":true,"version":"0.1.0","display":":99","win_id":"0x3a00001","http":"127.0.0.1:4446","pid":4242,"uptime_ms":5120,"seq":4,"events":{"count":4,"cap":4096,"first_seq":0,"dropped":0,"ring_usage_pct":0.1},"pins":{"count":2},"modifier_key_events":2,"held_buttons":[],"checks":[]}`,
			Errors:          []string{"405", "504"},
		}, s.handleHealth},

		{"GET /geometry", "Peek", ActionDoc{
			Method:          "GET",
			Path:            "/geometry",
			Summary:         "client+frame rect, root size (live), capture_w, map_state, depth/bpp, focus, obscured-above window ids — re-read for THIS request (§2.3), never cached across a Peek",
			Params:          nil,
			Example:         `curl -s http://127.0.0.1:4446/geometry`,
			ExampleResponse: `{"win_id":"0x3a00001","client":[0,0,372,800],"frame":[0,0,372,800],"root_size":[0,0,1280,800],"capture_w":372,"map_state":"viewable","depth":24,"bpp":32,"focus_win":0,"focus_is_ours":false,"obscured_above":[]}`,
			Errors:          []string{"405", "503", "504"},
		}, s.handleGeometry},

		{"POST /board", "Do", ActionDoc{
			Method:  "POST",
			Path:    "/board",
			Summary: "replace the whole scene (same shape as the YAML file, JSON). 200 means the pixels are in the X server (write barrier)",
			Params: []ParamDoc{
				{Name: "window", In: "body", Type: "object", Bound: "width/height must match the live client size (0 = inherit)", Description: "scene frame; may be omitted"},
				{Name: "capture", In: "body", Type: "object", Default: `{"scope":"window"}`, Bound: "scope window|screen; screen requires width>=1"},
				{Name: "background", In: "body", Type: "object", Required: true, Bound: "mode flat|checker|noise|image; color 6 hex digits"},
				{Name: "pins", In: "body", Type: "array", Bound: "len <= Limits.MaxPins (default 64, flag -max-pins)", Description: "same pin shape as POST /pins"},
			},
			Example:         `curl -s -XPOST http://127.0.0.1:4446/board -d '{"background":{"mode":"flat","color":"202020"},"pins":[{"id":"plate","image":"autobox://imgs/shopee_plate_372.png","at":[0,40]}]}'`,
			ExampleResponse: `{"window":{"width":372,"height":800},"background":{"mode":"flat","color":"202020"},"pins":[{"id":"plate","image":"imgs/shopee_plate_372.png","at":[0,40]}]}`,
			Errors:          []string{"400", "405", "413", "415", "503", "504"},
		}, s.handlePostBoard},

		{"GET /board", "Peek", ActionDoc{
			Method:          "GET",
			Path:            "/board",
			Summary:         "current scene, JSON, the SAME shape POST /board accepts (uploaded pins come back as sha256:<12>; image_b64 is never echoed back)",
			Params:          nil,
			Example:         `curl -s http://127.0.0.1:4446/board`,
			ExampleResponse: `{"window":{"width":372,"height":800},"background":{"mode":"flat","color":"202020"},"pins":[{"id":"plate","image":"imgs/shopee_plate_372.png","at":[0,40],"fit":"engine_scale","visible":true,"zones":[{"id":"claim_btn","rect":[61,220,61,11]}]}]}`,
			Errors:          []string{"405", "503", "504"},
		}, s.handleGetBoard},

		{"POST /pins", "Do", ActionDoc{
			Method:  "POST",
			Path:    "/pins",
			Summary: "add or replace one pin; accepts image OR image_b64. 200 means the pixels are in the X server (write barrier): the very next capture cannot see a stale frame",
			Params: []ParamDoc{
				{Name: "id", In: "body", Type: "string", Required: true, Bound: "^[A-Za-z0-9_.:/-]{1,64}$ (Limits.MaxIDLen, flag -max-id-len)"},
				{Name: "image", In: "body", Type: "string", Bound: "resolves under autobox:// | --images-root | --upload-dir; see GET /images", Description: "exactly one of image/image_b64"},
				{Name: "image_b64", In: "body", Type: "string", Bound: "decoded bytes <= Limits.MaxImageBytes (default 32 MiB)", Description: "POST-only; never stored, never echoed back"},
				{Name: "at", In: "body", Type: "[2]int", Required: true, Bound: "len == 2, client px (may be partially off-board => checks.pinClipped)"},
				{Name: "fit", In: "body", Type: "string", Default: "engine_scale", Bound: "engine_scale|capture_width|exact|none"},
				{Name: "width", In: "body", Type: "int", Bound: "required > 0 iff fit=exact, rejected otherwise"},
				{Name: "scale_ref_w", In: "body", Type: "int", Default: "natural width", Bound: "> 0; PASS IT AS THE STEP's scale_ref"},
				{Name: "zones", In: "body", Type: "array", Bound: "len <= Limits.MaxZonesPerPin (default 256); each rect == [x,y,w,h] SOURCE px (4 numbers)"},
			},
			Example:         `curl -s -XPOST http://127.0.0.1:4446/pins -d '{"id":"december_crop","image_b64":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==","at":[0,40],"scale_ref_w":682,"zones":[{"id":"claim_btn","rect":[0,0,1,1]}]}'`,
			ExampleResponse: `{"id":"december_crop","image":"sha256:1f9a10181d08","image_origin":"http","natural":[1,1],"scale_ref_w":682,"at":[0,40],"render":[0,0],"fit":"engine_scale","render_scale":0.544574780058651,"engine_scale":0.5454545454545454,"at_engine_scale":false,"engine_scale_in_band":true,"visible":true,"client_rect":[0,40,0,0],"clipped":false,"zones":[{"id":"claim_btn","rect_source":[0,0,1,1],"rect_client":[0,40,0,0],"center_client":[0,40],"center_root":[0,40],"area_source_px":1}]}`,
			Errors:          []string{"400", "405", "413", "415", "503", "504"},
		}, s.handlePostPin},

		{"GET /pins/{id}", "Peek", ActionDoc{
			Method:  "GET",
			Path:    "/pins/{id}",
			Summary: "read ONE pinned pin as the exact ViewPin POST /pins returns (render, engine_scale, at_engine_scale, scale_ref_w, clipped, zones with center_client/center_root) — a Peek: no repaint, no upsert side effect, so a scale audit costs nothing",
			Params: []ParamDoc{
				{Name: "id", In: "path", Type: "string", Required: true, Bound: "^[A-Za-z0-9_.:/-]{1,64}$ (Limits.MaxIDLen, flag -max-id-len); must name an existing pin (else 404 listing known ids)", Description: "the same id POST /pins accepted; GET /board lists them"},
			},
			Example:         `curl -s http://127.0.0.1:4446/pins/december_crop`,
			ExampleResponse: `{"id":"december_crop","image":"imgs/save_december_crop.png","image_origin":"spec","natural":[112,20],"scale_ref_w":682,"at":[0,40],"render":[61,11],"fit":"engine_scale","render_scale":0.5446428571428571,"engine_scale":0.5454545454545454,"at_engine_scale":true,"engine_scale_in_band":true,"visible":true,"client_rect":[0,40,61,11],"clipped":false,"zones":[{"id":"claim_btn","rect_source":[61,220,61,11],"rect_client":[33,261,33,6],"center_client":[49,264],"center_root":[49,264],"area_source_px":671}]}`,
			Errors:          []string{"400", "404", "405", "503", "504"},
		}, s.handleGetPin},

		{"DELETE /pins/{id}", "Do", ActionDoc{
			Method:  "DELETE",
			Path:    "/pins/{id}",
			Summary: "remove a pin (its vacated client rect repaints to background). Unknown id -> 404 naming the id AND every known id",
			Params: []ParamDoc{
				{Name: "id", In: "path", Type: "string", Required: true, Bound: "must name an existing pin (else 404 listing known ids)"},
			},
			Example:         `curl -s -XDELETE http://127.0.0.1:4446/pins/december_crop`,
			ExampleResponse: `{"removed":"december_crop","status":"success"}`,
			Errors:          []string{"404", "405", "503", "504"},
		}, s.handleUnpin},

		{"POST /zones", "Do", ActionDoc{
			Method:  "POST",
			Path:    "/zones",
			Summary: "add one hit-zone to an existing pin; the rect is in the SOURCE image's own px so it survives every rescale",
			Params: []ParamDoc{
				{Name: "pin_id", In: "body", Type: "string", Required: true, Bound: "must name an existing pin (else 404 listing known ids)"},
				{Name: "zone.id", In: "body", Type: "string", Required: true, Bound: "^[A-Za-z0-9_.:/-]{1,64}$"},
				{Name: "zone.rect", In: "body", Type: "[4]int", Required: true, Bound: "len == 4; [x,y,w,h] in SOURCE px"},
				{Name: "zone.note", In: "body", Type: "string", Bound: "free text (optional)", Description: "human note shown in hit-test answers"},
			},
			Example:         `curl -s -XPOST http://127.0.0.1:4446/zones -d '{"pin_id":"december_crop","zone":{"id":"claim_btn","rect":[61,4,40,11],"note":"the CLAIM glyph"}}'`,
			ExampleResponse: `{"id":"claim_btn","rect_source":[61,4,40,11],"rect_client":[33,42,21,6],"center_client":[43,45],"center_root":[43,45],"area_source_px":440}`,
			Errors:          []string{"400", "404", "405", "413", "503", "504"},
		}, s.handlePostZone},

		{"PATCH /pins/{id}", "Do", ActionDoc{
			Method:  "PATCH",
			Path:    "/pins/{id}",
			Summary: "hide or show a pin without losing its zones; an invisible pin is excluded from painting and every hit-test",
			Params: []ParamDoc{
				{Name: "id", In: "path", Type: "string", Required: true, Bound: "must name an existing pin (else 404 listing known ids)"},
				{Name: "visible", In: "body", Type: "bool", Required: true, Bound: "true|false (null rejected)"},
			},
			Example:         `curl -s -XPATCH http://127.0.0.1:4446/pins/december_crop -d '{"visible":false}'`,
			ExampleResponse: `{"id":"december_crop","image":"imgs/save_december_crop.png","image_origin":"spec","natural":[112,20],"scale_ref_w":682,"at":[0,40],"render":[61,11],"fit":"engine_scale","render_scale":0.5446,"engine_scale":0.5455,"at_engine_scale":true,"engine_scale_in_band":true,"visible":false,"client_rect":[0,40,61,11],"clipped":false}`,
			Errors:          []string{"400", "404", "405", "503", "504"},
		}, s.handlePatchPin},

		{"POST /images", "none", ActionDoc{
			Method:  "POST",
			Path:    "/images",
			Summary: "store one uploaded image under --upload-dir so a frame SEQUENCE is uploaded once and pinned by name; the dir is created on first upload (read-only checkout with zero flags works)",
			Params: []ParamDoc{
				{Name: "name", In: "body", Type: "string", Required: true, Bound: "clean relative path; \"..\"/absolute/NUL refused (image_not_permitted)"},
				{Name: "image_b64", In: "body", Type: "string", Required: true, Bound: "decoded bytes <= Limits.MaxImageBytes (default 32 MiB); header must be decodable and within MaxImageDim/MaxImagePixels"},
			},
			Example:         `curl -s -XPOST http://127.0.0.1:4446/images -d '{"name":"frames/f017.png","image_b64":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="}'`,
			ExampleResponse: `{"bytes":70,"name":"frames/f017.png","origin":"upload:frames/f017.png","status":"success"}`,
			Errors:          []string{"400", "405", "413", "415"},
		}, s.handleUpload},

		{"GET /images", "none", ActionDoc{
			Method:          "GET",
			Path:            "/images",
			Summary:         "list readable sources under --images-root (origin file) and --upload-dir (origin upload)",
			Params:          nil,
			Example:         `curl -s http://127.0.0.1:4446/images`,
			ExampleResponse: `{"status":"success","count":1,"images":[{"name":"frames/f017.png","origin":"upload","bytes":70}]}`,
			Errors:          []string{"405"},
		}, s.handleListImages},

		{"POST /reset", "Peek", ActionDoc{
			Method:  "POST",
			Path:    "/reset",
			Summary: "clear events (and pins with ?pins=all); returns cleared_through_seq. NEVER repaints (Peek). seq is process-monotonic and NOT reset",
			Params: []ParamDoc{
				{Name: "pins", In: "query", Type: "string", Default: "'' (events only)", Bound: `empty | "all"`},
			},
			Example:         `curl -s -XPOST 'http://127.0.0.1:4446/reset?pins=all'`,
			ExampleResponse: `{"cleared_through_seq":4}`,
			Errors:          []string{"400", "405", "504"},
		}, s.handleReset},

		{"DELETE /events", "Peek", ActionDoc{
			Method:          "DELETE",
			Path:            "/events",
			Summary:         "clear events only (same cursor semantics as POST /reset); returns cleared_through_seq",
			Params:          nil,
			Example:         `curl -s -XDELETE http://127.0.0.1:4446/events`,
			ExampleResponse: `{"cleared_through_seq":4}`,
			Errors:          []string{"405", "504"},
		}, s.handleDeleteEvents},

		{"GET /events", "Peek", ActionDoc{
			Method:  "GET",
			Path:    "/events",
			Summary: "stored events with seq >= since (INCLUSIVE: since == the seq the NEXT event will get, == health.seq), oldest first; every element carries client, root, in_target, press_hit/release_hit — one jq expression asserts a click",
			Params: []ParamDoc{
				{Name: "since", In: "query", Type: "uint", Default: "0", Bound: ">= 0"},
				{Name: "kind", In: "query", Type: "csv", Default: "all kinds", Bound: "press|release|click|double_click|drag|scroll|key|unmatched_press|pin_moved|scope_note"},
				{Name: "limit", In: "query", Type: "int", Default: "100", Bound: "1..500"},
			},
			Example:         `curl -s 'http://127.0.0.1:4446/events?since=0&kind=click&limit=10'`,
			ExampleResponse: `{"events":[{"seq":4,"kind":"click","scope":"client","in_window":true,"in_target":true,"moved":false,"dist_px":0,"drag_threshold_px":3,"mono_ms":12345,"client":[186,220],"root":[186,220],"root_from_event":true,"button":"1","held":[],"checks":[]}],"first_seq":0,"next_seq":5,"dropped":0}`,
			Errors:          []string{"400", "405", "504"},
		}, s.handleEvents},

		{"GET /events/last", "Peek", ActionDoc{
			Method:          "GET",
			Path:            "/events/last",
			Summary:         "the newest stored event, or 404 code no_events — 'nothing AT ALL this session', distinct from 408 no_event_yet ('nothing yet') and from an evicted seq (§2.1)",
			Params:          nil,
			Example:         `curl -s http://127.0.0.1:4446/events/last`,
			ExampleResponse: `{"seq":4,"kind":"click","scope":"client","in_window":true,"in_target":true,"client":[186,220],"root":[186,220],"root_from_event":true,"button":"1","held":[],"checks":[]}`,
			Errors:          []string{"404", "405", "504"},
		}, s.handleEventsLast},

		{"GET /events/wait", "Peek parked", ActionDoc{
			Method:  "GET",
			Path:    "/events/wait",
			Summary: "block until >= min matching events with seq >= since exist. Wakes on: a matching event, timeout, the client going away, and POST /shutdown. The sequence-cursor read path (§2.1): seq_before=$(GET /health).seq; run the step; wait?since=$seq_before",
			Params: []ParamDoc{
				{Name: "since", In: "query", Type: "uint", Default: "0", Bound: ">= 0"},
				{Name: "kind", In: "query", Type: "csv", Default: "all kinds", Bound: "press|release|click|double_click|drag|scroll|key|unmatched_press|pin_moved|scope_note"},
				{Name: "min", In: "query", Type: "int", Default: "1", Bound: "1..500"},
				{Name: "timeout", In: "query", Type: "duration", Default: "10s", Bound: "1ms..5m"},
			},
			Example:         `curl -s 'http://127.0.0.1:4446/events/wait?since=4&kind=click,drag&min=1&timeout=3s'`,
			ExampleResponse: `{"events":[{"seq":4,"kind":"click","client":[186,220],"root":[186,220],"in_target":true,"press_hit":{"found":true,"pin":"plate","zone":"claim_btn","center":[184,221],"offset":[2,-1],"distance_px":2}}],"first_seq":0,"next_seq":5,"dropped":0}  (408 on timeout: {"status":"no_event_yet","last_seq":3,"waited_ms":3000})`,
			Errors:          []string{"400", "405", "408", "503", "504"},
		}, s.handleEventsWait},

		{"GET /pointer", "Peek", ActionDoc{
			Method:          "GET",
			Path:            "/pointer",
			Summary:         "XQueryPointer: root px, client px (TranslateCoordinates of that root point), in_window (the pointer is over our client area — containment, NOT QueryPointer's child field, which is 0 for a childless board) — the cursor position the next capture may composite in (FM15)",
			Params:          nil,
			Example:         `curl -s http://127.0.0.1:4446/pointer`,
			ExampleResponse: `{"root":[186,220],"client":[186,220],"in_window":true}`,
			Errors:          []string{"405", "503", "504"},
		}, s.handlePointer},

		{"GET /board.png", "Peek", ActionDoc{
			Method:          "GET",
			Path:            "/board.png",
			Summary:         "exactly what composite produced (content layer, no overlay) as PNG",
			Params:          nil,
			Example:         `curl -s -o board.png http://127.0.0.1:4446/board.png`,
			ExampleResponse: `binary image/png body (client-size RGBA of the content layer)`,
			Errors:          []string{"405", "503", "504"},
		}, s.handleBoardPNG},

		{"GET /frame.png", "Peek", ActionDoc{
			Method:          "GET",
			Path:            "/frame.png",
			Summary:         "content + overlay as PNG; 409 naming -overlay when the overlay is off (there are no distinct frame bytes to show)",
			Params:          nil,
			Example:         `curl -s -o frame.png http://127.0.0.1:4446/frame.png`,
			ExampleResponse: `binary image/png body, or 409 {"status":"error","error":"the overlay is off ... -overlay ...","code":"overlay_off"}`,
			Errors:          []string{"405", "409", "503", "504"},
		}, s.handleFramePNG},

		{"GET /truth.png", "Peek", ActionDoc{
			Method:          "GET",
			Path:            "/truth.png",
			Summary:         "XGetImage of our own client drawable — the pixels the engine's next capture WILL see, as PNG",
			Params:          nil,
			Example:         `curl -s -o truth.png http://127.0.0.1:4446/truth.png`,
			ExampleResponse: `binary image/png body (readback of the client area)`,
			Errors:          []string{"405", "503", "504"},
		}, s.handleTruthPNG},

		{"GET /compare", "Peek", ActionDoc{
			Method:  "GET",
			Path:    "/compare",
			Summary: "/board.png vs /truth.png over ?rect= or a whole client area (?zone=id narrows to one zone's client rect). Both sides read inside ONE Peek, so a read can never interleave a Present (FM2)",
			Params: []ParamDoc{
				{Name: "rect", In: "query", Type: "csv4", Default: "whole client area", Bound: "x,y,w,h client px; w,h >= 1; a rect with no pixel inside the client area is 400, a partial one is clamped (the reply's rect is what was compared)"},
				{Name: "zone", In: "query", Type: "string", Bound: "must name a zone on some pin (else 404 listing known zones)"},
			},
			Example:         `curl -s 'http://127.0.0.1:4446/compare?zone=claim_btn'`,
			ExampleResponse: `{"status":"identical","identical":true,"max_channel_diff":0,"diff_pixels":0,"rect":[33,42,21,6]}`,
			Errors:          []string{"400", "404", "405", "503", "504"},
		}, s.handleCompare},

		{"POST /shutdown", "none", ActionDoc{
			Method:          "POST",
			Path:            "/shutdown",
			Summary:         "cancel the run context: replies and flushes FIRST, then flushes -report/log, Broadcasts the event ring (releasing every parked /events/wait, FM31) and cancels — the same orderly teardown as SIGTERM (no os.Exit from a handler)",
			Params:          nil,
			Example:         `curl -s -XPOST http://127.0.0.1:4446/shutdown`,
			ExampleResponse: `{"status":"success","action":"shutdown"}`,
			Errors:          []string{"405"},
		}, s.handleShutdown},
	}
}
