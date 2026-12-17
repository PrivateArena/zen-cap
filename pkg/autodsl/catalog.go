package autodsl

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
)

// The action catalog is the machine-readable contract of the automation script
// language: the shapes GET /automation/actions answers with, and the per-action
// documentation the property forms of cmd/autopad are generated from.
//
// It is *derived*, not written prose: pkg/automation cross-checks the name set
// below against its dispatch tables (pkg/automation/catalog_drift_test.go,
// TestDSLActionSetMatchesDispatcher), so an action added to the engine without a
// doc entry — or documented but never dispatched — fails a test rather than
// drifting in silence. The engine keeps the NAME set (it knows what it can run);
// this module keeps the DATA (what each name means on the wire).

// FieldSpec documents one JSON field of a step.
type FieldSpec struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Description string   `json:"description"`
	Required    bool     `json:"required,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Default     string   `json:"default,omitempty"`
}

// ActionSpec documents one action.
type ActionSpec struct {
	Action  string `json:"action"`
	Summary string `json:"summary"`
	// Category is the palette group the editor files this action under (plan
	// §5-D6: "the palette groups by one added field"). Its value is always one
	// of Categories(), in that display order; the table lives in categoryOf and
	// TestCategoryMatchesTheApprovedTable is what makes changing one action's
	// group a deliberate act.
	//
	// Field POSITION is part of the contract: encoding/json emits struct fields
	// in declaration order, so `category` sits between `summary` and
	// `injects_input` in every GET /automation/actions entry — pinned by
	// catalog.raw.golden.json (TestCatalogRawGoldenMatchesHTTPBody).
	Category string `json:"category"`
	// InjectsInput marks the actions that move the real pointer or keyboard, and
	// are therefore refused when deny_api_input is true. It is also the flag that
	// decides whether a failed step needs a panic button release.
	InjectsInput bool        `json:"injects_input"`
	Fields       []FieldSpec `json:"fields"`
	// Returns is an example of the `data` payload, for actions that produce one.
	Returns json.RawMessage `json:"returns,omitempty"`
	// X11Only marks an action whose meaning requires an X window: a run whose
	// target is a non-X backend (adb, wda, vnc) is refused for it, at request
	// validation and at execution. `wait_until` is deliberately not flagged —
	// only its window/window_gone conditions need X; see its field docs.
	X11Only bool `json:"x11_only,omitempty"`
}

// docEntry is the documentation half of an action; the name half comes from
// the dispatch tables in pkg/automation. AnyOf lists alternative required fields ("at least one of").
type docEntry struct {
	summary      string
	category     string
	injectsInput bool
	fields       []FieldSpec
	anyOf        [][]string
	returns      interface{}
	x11Only      bool
}

// categoryOf is the action → palette-group map, DERIVED from the docEntry
// declarations so it cannot drift from them (the entries carry the value once,
// next to each summary). It exists for the palette's lookup —
// [ActionsInCategory] — and for the tests that assert the approved grouping.
var categoryOf = func() map[string]string {
	out := make(map[string]string, len(actionDocs))
	for name, doc := range actionDocs {
		out[name] = doc.category
	}
	return out
}()

// categoryOrder is the DISPLAY order of the palette groups — the order the
// left sidebar expands them in (plan §7's sketch: pointer, keyboard, waiting,
// vision, window, flow, system). It is a user-visible decision, not a sort.
var categoryOrder = []string{"pointer", "keyboard", "waiting", "vision", "window", "flow", "system"}

// Categories returns the palette groups in display order — the order of the
// left sidebar's sections. Every entry has at least one action and every
// documented action has a category in this list (TestEveryActionIsCategorised);
// a new group is added by editing categoryOrder AND the docEntries together.
func Categories() []string {
	return append([]string{}, categoryOrder...)
}

// ActionsInCategory returns the sorted action names of one palette group (the
// palette pane renders exactly this list under each heading). The comparison is
// case-insensitive on the category, and an unknown group yields nil.
func ActionsInCategory(category string) []string {
	var out []string
	for name, c := range categoryOf {
		if strings.EqualFold(c, strings.TrimSpace(category)) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// commonFields are valid on every step.
var commonFields = []FieldSpec{
	{Name: "label", Type: "string", Description: "Jump target for a `goto` in the same step list."},
	{Name: "when", Type: "string", Description: "Condition expression; the step is skipped when it is false."},
	// `enabled` is the editor checkbox (plan §5-D4); read by engine.go's
	// executeStepWithControl through Step.IsEnabled, sorted between the others
	// by ActionSpecFor (required-first, then by name — all three are optional,
	// so no required field and no first validation error can move: validation
	// iterates ActionDoc's DECLARATION order, which never sees commonFields).
	{Name: "enabled", Type: "bool", Description: "false = the engine skips this step without running it (the editor's checkbox). Default true."},
	// `comment` is the clean alternative to a `#` block above the step: it
	// travels WITH the step through reorder/delete (a head comment does not —
	// it stays glued to the position, see source.go's attachment notes).
	// The engine ignores it, which is why it is in dynamicScanExcluded
	// (lint.go): a comment may quote a `${placeholder}` as prose.
	{Name: "comment", Type: "string", Description: "Authoring note shown by the editor (sequence row, hover card); the engine ignores it. Multi-line values are kept as YAML literal blocks; the viewer renders a markdown subset (headings, lists, **bold**, `code`)."},
}

func field(name, typ, desc string, extra ...string) FieldSpec {
	fs := FieldSpec{Name: name, Type: typ, Description: desc}
	for _, e := range extra {
		switch {
		case e == "required":
			fs.Required = true
		case strings.HasPrefix(e, "default="):
			fs.Default = strings.TrimPrefix(e, "default=")
		default:
			fs.Enum = strings.Split(e, "|")
		}
	}
	return fs
}

// coordField is `field` with the integer type pre-filled; a helper keeps the
// coordinate-heavy entries below readable.
func coordField(name, desc string, extra ...string) FieldSpec {
	return field(name, "integer", desc, extra...)
}

// buttonField has no Enum on purpose: pkg/target's resolveButton accepts any raw X
// button number too ("8" for browser Back), and an enum that only listed the three
// named buttons would turn a legal request into a 400.
var buttonField = FieldSpec{
	Name:        "button",
	Type:        "string",
	Description: "Which button: left, middle, right, or a raw X button number such as \"8\" (browser Back).",
	Default:     "left",
}

// The two scale fields are documented in three action lists each, and the wording is
// not free: the lint (lintScaleFields), the engine (templateScale) and a script author
// reading the HTTP catalog must be told the same band and the same failure mode. One
// pair of consts, so they cannot drift apart.
const (
	scaleRefFieldDoc = "Width (px) the template was cropped from: the template is resampled to the current capture width, so --max-size / -r stop deciding whether it can be found. The factor (capture width / scale_ref) must be inside 0.4–2.5, and the resampled template must fit the image it is searched in; either being false is a script error and the step fails immediately instead of polling to its timeout and reporting 'not found'."

	autoScaleFieldDoc = "true = when the exact (or scale_ref-resampled) pass misses, re-measure the crop at every size of a fixed ladder (x0.5 to x2.0, ~x1.12 apart) and take the best score. Use it when you know what the button looks like but not at what size the crop was taken; use scale_ref when you do know, because a known factor is exact where a sweep is a search. A miss pays the ladder on every probe; a hit costs nothing extra. The size that won is logged, returned in the step data and reported by `zen-cap template-check`. Widens false positives: a plate that must stay below threshold at 1:1 can clear it at another size, so keep the region narrow."
)

var actionDocs = map[string]docEntry{
	// --- pointer and keyboard: the actions deny_api_input refuses ---
	"click": {
		category: "pointer",
		summary:  "Click at a point (defaults to the previous match, else the centre of the target).", injectsInput: true,
		fields: []FieldSpec{
			coordField("x", "Client-area x; pixels, or a share of the frame like '58%'; omit to use the last match."),
			coordField("y", "Client-area y; pixels, or a share of the frame like '80%'; omit to use the last match."),
			buttonField,
			field("clicks", "integer", "Press/release pairs at one warp: 2 is a real double-click.", "default=1"),
			field("click_gap", "string", "Gap between repeats; a duration like \"40ms\".", "default=40ms"),
			field("no_activate", "bool", "true = do not raise+activate the window first. Over HTTP the default raises and focuses, which is what a later `type` needs; YAML runs never activate."),
		},
	},
	"move": {
		category: "pointer",
		summary:  "Warp the pointer without clicking.", injectsInput: true,
		fields: []FieldSpec{coordField("x", "Client-area x."), coordField("y", "Client-area y.")},
	},
	"hold": {
		category: "pointer",
		summary:  "Press and keep a button down at a point (start of a manual drag).", injectsInput: true,
		fields: []FieldSpec{coordField("x", "Client-area x."), coordField("y", "Client-area y."), buttonField},
	},
	"release": {
		category: "pointer",
		summary:  "Release a button at a point (end of a manual drag). Releasing an unheld button is a no-op.", injectsInput: true,
		fields: []FieldSpec{coordField("x", "Client-area x."), coordField("y", "Client-area y."), buttonField},
	},
	"drag": {
		category: "pointer",
		summary:  "Press, move through interpolated points, release. Start equals end means a long press.", injectsInput: true,
		fields: []FieldSpec{
			coordField("x", "Start x; pixels, or a share of the frame like '58%'."), coordField("y", "Start y; pixels, or a share like '80%'."),
			coordField("x2", "End x; defaults to x; pixels or a share like '58%'."), coordField("y2", "End y; defaults to y; pixels or a share."),
			field("duration", "string", "Total gesture time, so targets that track movement see motion.", "default=300ms"),
			buttonField,
		},
	},
	"type": {
		category: "keyboard",
		summary:  "Type text through XTEST. Chunked so a long paste stays cancellable.", injectsInput: true,
		fields: []FieldSpec{
			field("text", "string", "The literal text.", "required"),
			field("delay", "string", "Per-key delay.", "default=12ms"),
			field("chunk_runes", "integer", "Runes per XTEST batch; the abort channel is checked between batches.", "default=200"),
		},
	},
	"key": {
		category: "keyboard",
		summary:  "Press a key chord, e.g. \"ctrl-c\", \"Return\", \"alt+F4\".", injectsInput: true,
		fields: []FieldSpec{field("keys", "string", "The chord.", "required")},
	},
	"scroll": {
		category: "pointer",
		summary:  "Scroll wheel clicks at a point (X buttons 4-7).", injectsInput: true,
		fields: []FieldSpec{
			field("direction", "string", "Scroll direction.", "up|down|left|right", "required"),
			field("amount", "integer", "Ticks, clamped to 50.", "default=3"),
			coordField("x", "Client-area x; defaults to the last match, then the centre."),
			coordField("y", "Client-area y; defaults to the last match, then the centre."),
		},
	},

	// --- waiting ---
	"wait": {
		category: "waiting",
		summary:  "Sleep. Cancellable.",
		fields:   []FieldSpec{field("duration", "string", "How long.", "default=1s")},
	},
	"wait_until": {
		category: "waiting",
		summary:  "Block until a condition holds, instead of the agent polling over HTTP. Bounded by `timeout` and by the run's hard ceiling.",
		fields: []FieldSpec{
			field("wait_for", "string", "What to wait for. window and window_gone need an x11 or vfb backend; image/text/pixel work on every backend.", "window|window_gone|image|text|pixel", "required"),
			field("timeout", "string", "Give up after this long.", "default=10s"),
			field("window", "object", "{title,class} selector, for wait_for window/window_gone. Defaults to the script's own window selector."),
			field("image", "string", "Template path, for wait_for image."),
			field("target", "string", "Alias for image/text, depending on wait_for."),
			field("scale_ref", "int", "Width (px) the template was cropped from (see `find_image`): the factor it implies is checked against the plausible band and a bad one fails the step at once."),
			field("auto_scale", "bool", "Sweep template sizes after a miss (see `find_image`)."),
			field("text", "string", "Text to look for, for wait_for text."),
			field("confidence", "float", "Match threshold for wait_for image.", "default=0.9"),
			field("similarity", "float", "Alias of confidence."),
			coordField("x", "Pixel x, for wait_for pixel: pixels, or a share of the frame like '58%'."), coordField("y", "Pixel y, for wait_for pixel: pixels or a share."),
			field("color", "string", "#rrggbb, for wait_for pixel."),
			field("tolerance", "integer", "Per-channel colour distance.", "default=0"),
			field("region", "string", "Restrict the search area (see `screenshot`)."),
		},
		anyOf: [][]string{{"window", "image", "text", "color", "target"}},
	},

	// --- capture and reading ---
	"screenshot": {
		category: "vision",
		summary:  "Capture the target to a PNG. Runs no pipeline: no clipboard, no upload, no overlay.",
		fields: []FieldSpec{
			field("output", "string", "Path under the output dir, or an absolute path. Empty = dated file in <output_dir>/automations/."),
			field("region", "string", "\"x,y,w,h\" or a shorthand (TL/BR/full…) resolved against the captured area."),
			field("inline", "bool", "Also return the PNG as base64 in the step data, capped by api_max_inline_bytes (over the cap the step says so and keeps the path). Once the run's 16 MiB trace byte budget is spent, the trace entry keeps path/size and `data_dropped_bytes` instead of the image."),
		},
		returns: map[string]interface{}{"path": "/abs/shot.png", "width": 1920, "height": 1080, "bytes": 41233, "encoding": "base64", "base64": "…", "truncated": false},
	},
	"window_state": {
		category: "vision",
		summary:  "Read back what the window manager actually did: geometry, mapped state, _NET_WM_STATE atoms.",
		fields:   []FieldSpec{field("window", "object", "{title,class} selector; defaults to the run's window.")},
		x11Only:  true,
		returns:  map[string]interface{}{"id": 4194305, "id_hex": "0x400001", "title": "Preview", "geometry": map[string]int{"x": 100, "y": 100, "w": 800, "h": 600}, "state": map[string]interface{}{"fullscreen": true}},
	},
	"find_image": {
		category: "vision",
		summary:  "Poll the screen for a template image; sets the coordinate used by later unpositioned steps.",
		fields: []FieldSpec{
			field("image", "string", "Template PNG path (relative to the script or automation dir).", "required"),
			field("confidence", "float", "Match threshold.", "default=0.9"),
			field("similarity", "float", "Alias of confidence."),
			field("timeout", "string", "Search budget.", "default=10s"),
			field("region", "string", "Restrict the search area."),
			field("scale_ref", "int", scaleRefFieldDoc),
			field("auto_scale", "bool", autoScaleFieldDoc),
			field("then", "string", "Act on the match immediately.", "click|move|none", "default=none"),
			field("offset_x", "integer", "x offset applied to a `then` action."),
			field("offset_y", "integer", "y offset applied to a `then` action."),
			field("button", "string", "Button for `then: click`."),
		},
		returns: map[string]interface{}{"x": 812, "y": 233, "confidence": 0.97, "scale": 1.0},
	},
	"find_text": {
		category: "vision",
		summary:  "Poll the screen with OCR for a string.",
		fields: []FieldSpec{
			field("text", "string", "String to find.", "required"),
			field("timeout", "string", "Search budget.", "default=10s"),
			field("language", "string", "OCR language override."),
			field("region", "string", "Restrict the search area."),
			field("then", "string", "Act on the match immediately.", "click|move|none", "default=none"),
			field("offset_x", "integer", "x offset applied to a `then` action."),
			field("offset_y", "integer", "y offset applied to a `then` action."),
			field("button", "string", "Button for `then: click`."),
		},
		returns: map[string]interface{}{"x": 812, "y": 233, "confidence": 0.91},
	},
	"ocr": {
		category: "vision",
		summary:  "Like find_text but with the model selection exposed, and an optional crop of the matched text box.",
		fields: []FieldSpec{
			field("text", "string", "String to find (or `target`)."),
			field("target", "string", "Alias for text."),
			field("model", "string", "OCR model override."),
			field("language", "string", "OCR language override."),
			field("output", "string", "Write the matched text box image here."),
			field("timeout", "string", "Search budget.", "default=10s"),
			field("region", "string", "Restrict the search area."),
			field("then", "string", "Act on the match immediately.", "click|move|none", "default=none"),
			field("offset_x", "integer", "x offset applied to a `then` action."),
			field("offset_y", "integer", "y offset applied to a `then` action."),
			field("button", "string", "Button for `then: click`."),
		},
		anyOf:   [][]string{{"text", "target"}},
		returns: map[string]interface{}{"x": 812, "y": 233, "confidence": 0.91, "bounds": map[string]int{"x": 800, "y": 220, "w": 60, "h": 20}},
	},

	// --- window management ---
	"window": {
		category: "window",
		summary:  "Mutate a window (needs an x11 target). Every mode is read-back verified, so a WM that ignored the request is an error, not a silent success.",
		x11Only:  true,
		fields: []FieldSpec{
			field("mode", "string", "What to do.", "activate|close|minimize|maximize|fullscreen|restore|raise|lower|geometry", "required"),
			field("window", "object", "{title,class} selector; defaults to the run's window."),
			coordField("x", "Client x, for mode geometry."), coordField("y", "Client y, for mode geometry."),
			field("offset_x", "integer", "Width, for mode geometry."),
			field("offset_y", "integer", "Height, for mode geometry."),
		},
	},

	// --- everything else ---
	"notify": {
		category: "system",
		summary:  "Desktop notification (notify-send).",
		fields:   []FieldSpec{field("title", "string", "Notification title.", "default=Zen-Cap"), field("message", "string", "Body.", "default=Action complete.")},
	},
	"log": {
		category: "system",
		summary:  "Append a line to the run log (returned as `log`).",
		fields: []FieldSpec{
			field("message", "string", "The text (or `text`)."),
			field("text", "string", "Alias of message."),
		},
	},
	"run": {
		category: "system",
		summary:  "Run a shell command with bash -c. NOT covered by deny_api_input: it injects no X input.",
		fields: []FieldSpec{
			field("command", "string", "The command line.", "required"),
			field("timeout", "string", "Kill the command after this long.", "default=10s"),
			field("output", "string", "Variable to store the command's output in (the first 8 KiB; the step data names it `output_truncated` when the rest was dropped). The step data carries the output either way; this only sets the variable."),
		},
	},
	"clipboard": {
		category: "system",
		summary:  "Write or read the clipboard. NOT covered by deny_api_input.",
		fields: []FieldSpec{
			field("mode", "string", "Read or write.", "write|read", "default=write"),
			field("text", "string", "Payload for mode write."),
			field("name", "string", "Variable to store the clipboard contents in, for mode read."),
		},
	},
	"file": {
		category: "system",
		summary:  "Read or write a file relative to the script directory. NOT covered by deny_api_input.",
		fields: []FieldSpec{
			field("target", "string", "File path.", "required"),
			field("mode", "string", "File operation.", "write|read|append", "default=write"),
			field("text", "string", "Payload for write/append."),
			field("name", "string", "Variable to store the file contents in, for mode read."),
		},
	},

	// --- control flow (executeStepWithControl) ---
	"loop": {
		category: "flow",
		summary:  "Repeat `steps` count times, or forever with `forever: true`.",
		fields: []FieldSpec{
			field("count", "integer", "Iterations.", "default=1"),
			field("forever", "boolean", "Loop until the run is aborted (Ctrl+C, /automation/abort). Ignores count."),
			field("steps", "array", "The body."),
		},
	},
	"if_found": {
		category: "flow",
		summary:  "Poll for a match and run `steps` on a hit, `else` otherwise. Never fails on a miss.",
		fields: []FieldSpec{
			field("find", "string", "What to look for.", "image|text|ocr"),
			field("type", "string", "Alias of find."),
			field("image", "string", "Template path, for find image."),
			field("text", "string", "String, for find text."),
			field("target", "string", "Alias of image/text: the value to look for when neither names it."),
			field("confidence", "float", "Image match threshold.", "default=0.9"),
			field("similarity", "float", "Alias of confidence."),
			field("scale_ref", "int", scaleRefFieldDoc),
			field("auto_scale", "bool", autoScaleFieldDoc),
			field("wait_timeout", "string", "Search budget."),
			field("region", "string", "Restrict the search area."),
			field("language", "string", "OCR language override, for find text/ocr."),
			field("model", "string", "OCR model override, for find text/ocr."),
			field("output", "string", "Write the matched text box image here, for find text/ocr (best-effort debug dump, like `ocr`)."),
			field("steps", "array", "Run when found."),
			field("else", "array", "Run when not found."),
		},
		anyOf: [][]string{{"find", "type"}, {"image", "text", "target"}},
	},
	"if_pixel": {
		category: "flow",
		summary:  "Compare one pixel and run `steps` or `else`.",
		fields: []FieldSpec{
			coordField("x", "Pixel x.", "required"), coordField("y", "Pixel y.", "required"),
			field("color", "string", "#rrggbb expected colour.", "required"),
			field("tolerance", "integer", "Per-channel distance.", "default=0"),
			field("steps", "array", "Run on a match."),
			field("else", "array", "Run otherwise."),
		},
	},
	"if_window": {
		category: "window",
		summary:  "Wait for a window to appear (or, with mode absent, disappear) and branch.",
		x11Only:  true,
		fields: []FieldSpec{
			field("window", "object", "{title,class} selector.", "required"),
			field("mode", "string", "absent inverts the condition.", "absent|not_exists"),
			field("wait_timeout", "string", "Search budget."),
			field("timeout", "string", "Alias of wait_timeout, used when wait_timeout is absent."),
			field("steps", "array", "Run when the condition holds."),
			field("else", "array", "Run otherwise."),
		},
	},
	"var": {
		category: "flow",
		summary:  "Set a variable, readable as ${name} by later steps in the same request.",
		fields: []FieldSpec{
			field("name", "string", "Variable name.", "required"),
			field("value", "any", "Value; strings may reference other variables."),
		},
	},
	"call": {
		category: "flow",
		summary:  "Invoke a function from the script's `functions` map (YAML only: an HTTP request has no function table).",
		fields: []FieldSpec{
			field("target", "string", "Function name.", "required"),
			field("args", "object", "Argument variables, shadowed for the call."),
		},
	},
	"goto": {
		category: "flow",
		summary:  "Jump forward or back to a `label` in the same step list.",
		fields:   []FieldSpec{field("target", "string", "Label to jump to.", "required")},
	},
	"stop": {
		category: "flow",
		summary:  "End the run here. Reported as success with `stopped: true`. In a restarting run (`--loop`, or `loop: true` over HTTP) it ends the loop, not just the round: this is how a script says it is done for today.",
		fields:   []FieldSpec{field("message", "string", "Why.")},
	},
}

// StepSchema describes the wire fields of a Step, derived from the struct tags —
// so the schema cannot claim a field the decoder would ignore.
func StepSchema() []FieldSpec {
	t := reflect.TypeOf(Step{})
	out := make([]FieldSpec, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		out = append(out, FieldSpec{Name: name, Type: jsonTypeOf(f.Type), Description: stepFieldDocs[name]})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// stepFieldDocs fills in the one-line meaning of a Step field for the schema
// dump; an empty string is tolerable, an unknown field name is not (the test).
var stepFieldDocs = map[string]string{
	"action": "What to do; see `actions`.", "x": "Primary x coordinate in the target space: pixels, or a share of the frame written like '58%' (a place on the phone, not a pixel count). `window: geometry` uses root pixels.",
	"y": "Primary y coordinate in the target space: pixels, or a share of the frame written like '80%'. `window: geometry` uses root pixels.", "x2": "Secondary x (drag end).",
	"y2": "Secondary y (drag end).", "button": "Pointer button.", "text": "Literal text payload.",
	"keys": "Key chord.", "duration": "Duration string, e.g. 500ms, 2s.",
	"image": "Template image path.", "timeout": "Deadline for this step.",
	"confidence": "Template match threshold, 0..1.", "then": "Act on a match: click or move.",
	"similarity": "Alias of confidence; `confidence` wins when both are set.",
	"offset_x":   "Offset applied to a `then` action; width for `window: geometry`.",
	"offset_y":   "Offset applied to a `then` action; height for `window: geometry`.",
	"relative":   "Interpret coordinates relative to the last match.",
	"output":     "Output file path.", "region": "Capture/search region.",
	"inline":     "Return the captured PNG as base64 in the step data (`screenshot`), capped by api_max_inline_bytes (the cap is measured on the base64 text, which is 4/3 of the file).",
	"scale_ref":  "Width (px) an image template was cut at; the matcher resamples it to the current capture width, so mirror/window size stops deciding whether a match is possible. A factor outside 0.4–2.5 is refused as a script error, not searched at 1:1.",
	"auto_scale": "true = after a miss, the matcher sweeps template sizes (x0.5 to x2.0) and keeps the best score: for a crop whose original size is unknown or changed. Costs a sweep per probe on a miss, nothing on a hit; the winning size is reported so it can be pinned as scale_ref.",
	"command":    "Shell command for `run`.", "mode": "Sub-operation selector.",
	"title": "Notification title.", "message": "Notification or log text.",
	"count": "Loop iterations.", "steps": "Nested step list.", "find": "What if_found looks for.",
	"forever": "Loop until aborted (unbounded `loop`).",
	"type":    "Alias of find.", "target": "Alias of image/text; also goto/call/file target.",
	"else": "Nested steps for the false branch.", "delay": "Per-key delay for `type`.",
	"wait_timeout": "Poll budget for the if_* actions.", "language": "OCR language.",
	"model": "OCR model.", "window": "{title,class} window selector.",
	"color": "Expected #rrggbb colour.", "tolerance": "Per-channel colour distance.",
	"label": "Jump target for goto.", "when": "Condition guarding the step.",
	"comment": "Authoring note shown by the editor; the engine ignores it.",
	"enabled": "false = the engine skips this step without running it (the editor's checkbox); absent = enabled.",
	"name":    "Variable name to store a result in.", "value": "Variable value.",
	"args": "Arguments for `call`.", "direction": "Scroll direction.",
	"amount": "Scroll tick count.", "clicks": "Click repeat count.",
	"click_gap": "Gap between repeated clicks.", "wait_for": "Condition for wait_until.",
	"no_activate": "Skip the raise+activate before a click.",
	"chunk_runes": "Runes per `type` batch.",
}

func jsonTypeOf(t reflect.Type) string {
	switch t.Kind() {
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "bool"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer"
	case reflect.Float32, reflect.Float64:
		return "float"
	case reflect.Slice, reflect.Array:
		return "array"
	case reflect.Map:
		return "object"
	case reflect.Struct:
		return "object"
	case reflect.Ptr:
		return jsonTypeOf(t.Elem())
	default:
		return "any"
	}
}

// Actions returns the DSL's authoritative, sorted action-name set: every name
// the catalog documents. pkg/automation asserts this equals its dispatch-table
// name set (TestDSLActionSetMatchesDispatcher); a name documented here but not
// dispatched, or dispatched but undocumented, fails that test.
func Actions() []string {
	names := make([]string, 0, len(actionDocs))
	for name := range actionDocs {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ActionSpecFor builds the spec for one documented action: the declared fields
// plus commonFields, sorted required-first then by name — exactly the field
// order and content the HTTP catalog has always emitted. ok is false for a
// name the DSL does not document; the caller decides what that means
// (pkg/automation's Catalog labels it "undocumented" so the endpoint stays
// honest while a doc entry is being written).
func ActionSpecFor(name string) (ActionSpec, bool) {
	doc, ok := actionDocs[name]
	if !ok {
		return ActionSpec{}, false
	}
	fields := append([]FieldSpec{}, doc.fields...)
	fields = append(fields, commonFields...)
	sort.SliceStable(fields, func(i, j int) bool {
		if fields[i].Required != fields[j].Required {
			return fields[i].Required
		}
		return fields[i].Name < fields[j].Name
	})
	spec := ActionSpec{
		Action:       name,
		Summary:      doc.summary,
		Category:     doc.category,
		InjectsInput: doc.injectsInput,
		X11Only:      doc.x11Only,
		Fields:       fields,
	}
	if doc.returns != nil {
		if b, err := json.Marshal(doc.returns); err == nil {
			spec.Returns = b
		}
	}
	return spec, true
}

// ActionInjectsInput reports the injectsInput flag of one documented action
// with a direct map read — no field copy, no sort. The HTTP path asks this per
// step (api_automation.go deny_api_input) and a failed run asks it per step as
// well; ActionSpecFor builds the whole spec (copies Fields, appends
// commonFields, sorts) and is the wrong tool for one bool.
func ActionInjectsInput(name string) bool {
	doc, ok := actionDocs[name]
	return ok && doc.injectsInput
}

// ActionDoc returns the DECLARED documentation of an action: its fields in
// declaration order (no commonFields appended, no sorting) and its anyOf
// groups. The validator's first-violation message depends on the declaration
// order, so this — not ActionSpecFor, whose fields are merged and sorted — is
// the view validation must iterate. The returned slices are copies. ok is
// false for a name the DSL does not document.
func ActionDoc(name string) (fields []FieldSpec, anyOf [][]string, ok bool) {
	doc, ok := actionDocs[name]
	if !ok {
		return nil, nil, false
	}
	f := append([]FieldSpec{}, doc.fields...)
	a := make([][]string, 0, len(doc.anyOf))
	for _, g := range doc.anyOf {
		a = append(a, append([]string{}, g...))
	}
	return f, a, true
}

// Catalog returns every documented action, sorted by name: the DSL's own view
// of the language. pkg/automation.Catalog layers the dispatch-table name set on
// top of ActionSpecFor; while the two name sets agree (the drift test), the two
// catalogs are byte-identical.
func Catalog() []ActionSpec {
	names := Actions()
	out := make([]ActionSpec, 0, len(names))
	for _, name := range names {
		spec, ok := ActionSpecFor(name)
		if !ok {
			continue // unreachable: the names come from actionDocs
		}
		out = append(out, spec)
	}
	return out
}

// CatalogJSON is the canonical {"actions":…,"step_schema":…} body: the shape
// GET /automation/actions answers with, and the shape of
// testdata/catalog.golden.json. pkg/automation keeps its own CatalogJSON (the
// HTTP endpoint derives names from the dispatch tables); this one exists so
// this module can be tested against the same contract without importing
// zen-cap.
func CatalogJSON() ([]byte, error) {
	return json.Marshal(map[string]interface{}{
		"actions":     Catalog(),
		"step_schema": StepSchema(),
	})
}
