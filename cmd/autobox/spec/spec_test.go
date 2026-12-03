package spec

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"autobox/board"
)

// ---- helpers ----

// pngChunk writes one length-prefixed, CRC'd PNG chunk.
func pngChunk(b *bytes.Buffer, typ string, data []byte) {
	var ln [4]byte
	binary.BigEndian.PutUint32(ln[:], uint32(len(data)))
	b.Write(ln[:])
	b.WriteString(typ)
	b.Write(data)
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crcIEEE(typ, data))
	b.Write(crc[:])
}

func crcIEEE(typ string, data []byte) uint32 {
	// PNG chunk CRC: standard CRC-32 over type+data (the SAME checksum the
	// png decoder verifies — a wrong one is "invalid checksum", so this must
	// be the real thing, not a hand-rolled table).
	c := crc32.NewIEEE()
	c.Write([]byte(typ))
	c.Write(data)
	return c.Sum32()
}

// headerOnlyPNG builds a syntactically valid PNG whose IDAT is never
// inflated by image.DecodeConfig: signature + IHDR(w,h,8,truecolor-alpha) +
// one garbage IDAT + IEND. w x h is therefore PROBE-visible but decoding it
// fully would allocate w*h*4 bytes — exactly the 45 GB class.
func headerOnlyPNG(w, h int) []byte {
	var b bytes.Buffer
	b.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:], uint32(h))
	ihdr[8] = 8 // bit depth
	ihdr[9] = 6 // color type: truecolor + alpha
	chunk := func(t string, d []byte) { pngChunk(&b, t, d) }
	chunk("IHDR", ihdr)
	chunk("IDAT", []byte{0x00}) // garbage; DecodeConfig stops at this header
	chunk("IEND", nil)
	return b.Bytes()
}

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return b.Bytes()
}

const minSpec = `
window:
  width: 100
  height: 200
pins:
  - id: a
    image: autobox://imgs/play_button.png
    at: [1, 2]
`

func mustParse(t *testing.T, y string) *File {
	t.Helper()
	f, err := Parse([]byte(y), "", DefaultLimits())
	if err != nil {
		t.Fatalf("Parse valid spec: %v", err)
	}
	return f
}

// ---- row 8 gate: strict YAML, ids, at ----

func TestParseUnknownKeyRejected(t *testing.T) {
	bad := `
window:
  width: 100
  height: 200
  bogus_key: 1
pins: []
`
	_, err := Parse([]byte(bad), "", DefaultLimits())
	if err == nil {
		t.Fatal("unknown key accepted; want error")
	}
	if !strings.Contains(err.Error(), "bogus_key") {
		t.Errorf("error must name the unknown key; got: %v", err)
	}
}

func TestParseUnknownKeyInPinRejected(t *testing.T) {
	bad := `
window: {width: 100, height: 200}
pins:
  - id: a
    image: autobox://imgs/play_button.png
    at: [0, 0]
    scle_ref_w: 682
`
	_, err := Parse([]byte(bad), "", DefaultLimits())
	if err == nil || !strings.Contains(err.Error(), "scle_ref_w") {
		t.Fatalf("want error naming scle_ref_w; got %v", err)
	}
}

func TestParseTwoDocumentsRejected(t *testing.T) {
	y := minSpec + "---\nwindow: {width: 1, height: 1}\npins: []\n"
	_, err := Parse([]byte(y), "", DefaultLimits())
	if err == nil || !strings.Contains(err.Error(), "more than one YAML document") {
		t.Fatalf("want multi-document refusal; got %v", err)
	}
}

func TestValidateDuplicatePinID(t *testing.T) {
	y := `
window: {width: 100, height: 200}
pins:
  - {id: a, image: autobox://imgs/play_button.png, at: [0,0]}
  - {id: a, image: autobox://imgs/grid_sprite.png, at: [1,1]}
`
	_, err := Parse([]byte(y), "", DefaultLimits())
	if err == nil || !strings.Contains(err.Error(), "duplicate pin id") {
		t.Fatalf("want duplicate-id error; got %v", err)
	}
}

func TestValidateBadIDCharset(t *testing.T) {
	for _, id := range []string{"bad id", "no spaces!", "emoji😀", ""} {
		y := "window: {width: 100, height: 200}\npins:\n  - {id: " + quoteYAML(id) +
			", image: autobox://imgs/play_button.png, at: [0,0]}\n"
		_, err := Parse([]byte(y), "", DefaultLimits())
		if err == nil || !strings.Contains(err.Error(), "[A-Za-z0-9_.:/-]") {
			t.Errorf("id %q: want charset error naming the accepted set; got %v", id, err)
		}
	}
	// The allowed charset itself must pass.
	y := "window: {width: 100, height: 200}\npins:\n  - {id: \"A-Za-z0-9_.:/-\", image: autobox://imgs/play_button.png, at: [0,0]}\n"
	if _, err := Parse([]byte(y), "", DefaultLimits()); err != nil {
		t.Errorf("legal id rejected: %v", err)
	}
}

func quoteYAML(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

func TestValidateIDTooLong(t *testing.T) {
	long := strings.Repeat("x", 65)
	y := "window: {width: 100, height: 200}\npins:\n  - {id: " + long +
		", image: autobox://imgs/play_button.png, at: [0,0]}\n"
	_, err := Parse([]byte(y), "", DefaultLimits())
	if err == nil || !strings.Contains(err.Error(), "MaxIDLen") {
		t.Fatalf("want MaxIDLen error; got %v", err)
	}
}

func TestValidateAtWrongLength(t *testing.T) {
	for _, at := range []string{"[1]", "[1,2,3]", "[]"} {
		y := "window: {width: 100, height: 200}\npins:\n  - {id: a, image: autobox://imgs/play_button.png, at: " + at + "}\n"
		_, err := Parse([]byte(y), "", DefaultLimits())
		if err == nil || !strings.Contains(err.Error(), "exactly 2 numbers") {
			t.Errorf("at %s: want wrong-length error; got %v", at, err)
		}
	}
}

func TestValidateZoneRectWrongLength(t *testing.T) {
	y := `
window: {width: 100, height: 200}
pins:
  - {id: a, image: autobox://imgs/play_button.png, at: [0,0],
     zones: [{id: z, rect: [1,2,3]}]}
`
	_, err := Parse([]byte(y), "", DefaultLimits())
	if err == nil || !strings.Contains(err.Error(), "exactly 4 numbers") {
		t.Fatalf("want rect length error; got %v", err)
	}
}

func TestValidateZoneZeroAreaRejected(t *testing.T) {
	y := `
window: {width: 100, height: 200}
pins:
  - {id: a, image: autobox://imgs/play_button.png, at: [0,0],
     zones: [{id: z, rect: [0,0,0,5]}]}
`
	_, err := Parse([]byte(y), "", DefaultLimits())
	if err == nil || !strings.Contains(err.Error(), "zoneZeroArea") {
		t.Fatalf("want zoneZeroArea-worded error; got %v", err)
	}
	// negative w/h too
	y2 := `
window: {width: 100, height: 200}
pins:
  - {id: a, image: autobox://imgs/play_button.png, at: [0,0],
     zones: [{id: z, rect: [0,0,4,-5]}]}
`
	if _, err := Parse([]byte(y2), "", DefaultLimits()); err == nil || !strings.Contains(err.Error(), "zoneZeroArea") {
		t.Fatalf("negative-h: want zoneZeroArea-worded error; got %v", err)
	}
}

// ---- row 8 gate: every enum typo lists the accepted set ----

func TestEnumTyposNameAcceptedSet(t *testing.T) {
	cases := []struct{ yaml, wantSub string }{
		{"window: {width: 100, height: 200}\npins:\n  - {id: a, image: autobox://imgs/play_button.png, at: [0,0], fit: engine_scalee}\n",
			"engine_scale, capture_width, exact, none"},
		{"window: {width: 100, height: 200}\ncapture: {scope: windoww}\npins: []\n", "window, screen"},
		{"window: {width: 100, height: 200}\nbackground: {mode: flatr}\npins: []\n", "flat, checker, noise, image"},
		{"window: {width: 100, height: 200}\noverlay: {mode: eventz}\npins: []\n", "off, events"},
		{"window: {width: 100, height: 200}\noverlay: {resample: catromull}\npins: []\n",
			"catmullrom, bilinear, approx_bilinear, nearest"},
	}
	for i, c := range cases {
		_, err := Parse([]byte(c.yaml), "", DefaultLimits())
		if err == nil || !strings.Contains(err.Error(), c.wantSub) {
			t.Errorf("case %d: want error listing %q; got %v", i, c.wantSub, err)
		}
	}
}

func TestFitExactNeedsWidth(t *testing.T) {
	y := `
window: {width: 100, height: 200}
pins:
  - {id: a, image: autobox://imgs/play_button.png, at: [0,0], fit: exact}
`
	_, err := Parse([]byte(y), "", DefaultLimits())
	if err == nil || !strings.Contains(err.Error(), "positive width") {
		t.Fatalf("want width error; got %v", err)
	}
}

func TestWidthIgnoredOutsideExact(t *testing.T) {
	y := `
window: {width: 100, height: 200}
pins:
  - {id: a, image: autobox://imgs/play_button.png, at: [0,0], fit: engine_scale, width: 50}
`
	_, err := Parse([]byte(y), "", DefaultLimits())
	if err == nil || !strings.Contains(err.Error(), "fit \"exact\"") {
		t.Fatalf("want error pointing at fit:exact; got %v", err)
	}
}

func TestFitNoneNegativeScaleRejected(t *testing.T) {
	y := `
window: {width: 100, height: 200}
pins:
  - {id: a, image: autobox://imgs/play_button.png, at: [0,0], fit: none, scale: -1}
`
	_, err := Parse([]byte(y), "", DefaultLimits())
	if err == nil || !strings.Contains(err.Error(), "scale >= 0") {
		t.Fatalf("want scale bound error; got %v", err)
	}
}

func TestWindowBounds(t *testing.T) {
	if _, err := Parse([]byte("window: {height: 200}\npins: []\n"), "", DefaultLimits()); err == nil ||
		!strings.Contains(err.Error(), "window.width") {
		t.Fatalf("missing width: %v", err)
	}
	if _, err := Parse([]byte("window: {width: 100000, height: 200}\npins: []\n"), "", DefaultLimits()); err == nil ||
		!strings.Contains(err.Error(), "MaxWindowDim") {
		t.Fatalf("huge width: %v", err)
	}
}

func TestScreenScopeNeedsWidth(t *testing.T) {
	_, err := Parse([]byte("window: {width: 100, height: 200}\ncapture: {scope: screen}\npins: []\n"), "", DefaultLimits())
	if err == nil || !strings.Contains(err.Error(), "capture.width") {
		t.Fatalf("want capture.width error; got %v", err)
	}
}

func TestLimitsCaps(t *testing.T) {
	l := DefaultLimits()
	l.MaxPins = 1
	y := `
window: {width: 100, height: 200}
pins:
  - {id: a, image: autobox://imgs/play_button.png, at: [0,0]}
  - {id: b, image: autobox://imgs/grid_sprite.png, at: [0,0]}
`
	if _, err := Parse([]byte(y), "", l); err == nil || !strings.Contains(err.Error(), "MaxPins") {
		t.Fatalf("want MaxPins error; got %v", err)
	}
	zl := DefaultLimits()
	zl.MaxZonesPerPin = 1
	zy := `
window: {width: 100, height: 200}
pins:
  - {id: a, image: autobox://imgs/play_button.png, at: [0,0],
     zones: [{id: z1, rect: [0,0,2,2]}, {id: z2, rect: [0,0,2,2]}]}
`
	if _, err := Parse([]byte(zy), "", zl); err == nil || !strings.Contains(err.Error(), "MaxZonesPerPin") {
		t.Fatalf("want MaxZonesPerPin error; got %v", err)
	}
	nl := DefaultLimits()
	nl.MaxIDLen = -1
	if err := nl.Validate(); err == nil || !strings.Contains(err.Error(), "MaxIDLen") {
		t.Fatalf("want negative-limit error; got %v", err)
	}
}

func TestDefaultsAppliedByValidate(t *testing.T) {
	f := mustParse(t, minSpec)
	if f.Window.Name != "Autobox" || f.Window.Class != "Autobox" {
		t.Errorf("window defaults: %+v", f.Window)
	}
	if f.Capture.Scope != "window" {
		t.Errorf("capture.scope default: %q", f.Capture.Scope)
	}
	if f.Background.Mode != "flat" || f.Overlay.Mode != "off" || f.Overlay.Resample != "catmullrom" {
		t.Errorf("bg/overlay defaults: %+v %+v", f.Background, f.Overlay)
	}
	if f.Pins[0].Fit != board.FitEngineScale {
		t.Errorf("pin fit default: %q", f.Pins[0].Fit)
	}
	// scale_ref_w is deliberately NOT defaulted here: the natural size is
	// only known after decode (board.NewPin substitutes). See Validate doc.
	if f.Pins[0].ScaleRefW != 0 {
		t.Errorf("scale_ref_w must stay 0 through Validate, got %d", f.Pins[0].ScaleRefW)
	}
}

// ---- row 8 gate: ProbeAndDecode refuses BEFORE allocating ----

func TestProbeAndDecodeRefuses8193HeaderWithoutAllocating(t *testing.T) {
	data := headerOnlyPNG(8193, 8193) // 8193² RGBA would be ~253 MB
	src := NewBodySource("huge.png", data)

	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	_, err := ProbeAndDecode(src, DefaultLimits())
	runtime.ReadMemStats(&m1)

	if err == nil {
		t.Fatal("8193x8193 accepted; want refusal")
	}
	if !strings.Contains(err.Error(), "MaxImageDim") || !strings.Contains(err.Error(), "8192") {
		t.Errorf("error must name the limit (MaxImageDim / 8192); got: %v", err)
	}
	delta := int64(m1.HeapAlloc) - int64(m0.HeapAlloc)
	t.Logf("heap delta across the refused call: %d bytes", delta)
	if delta >= 8<<20 {
		t.Errorf("refused call grew the heap by %d bytes (>= 8 MB): it allocated instead of refusing", delta)
	}
	// A decode WOULD have been observable: sanity that the probe path
	// itself is what refused, not a later step — the message says so.
	if !strings.Contains(err.Error(), "refused BEFORE decoding") {
		t.Errorf("error should state it refused before decoding; got: %v", err)
	}
}

func TestProbeAndDecodeRefusesPixelCapUnderDimCap(t *testing.T) {
	data := headerOnlyPNG(8000, 2100) // both dims <= 8192; 16,800,000 px > 16<<20
	_, err := ProbeAndDecode(NewBodySource("wide.png", data), DefaultLimits())
	if err == nil {
		t.Fatal("8000x2100 accepted; want refusal")
	}
	if !strings.Contains(err.Error(), "MaxImagePixels") {
		t.Errorf("error must name MaxImagePixels; got: %v", err)
	}
}

func TestProbeAndDecodeSmallPNG(t *testing.T) {
	srcImg := image.NewRGBA(image.Rect(0, 0, 2, 3))
	srcImg.Set(0, 0, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	srcImg.Set(1, 2, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	data := encodePNG(t, srcImg)
	sum := sha256.Sum256(data)

	pi, err := ProbeAndDecode(NewBodySource("small.png", data), DefaultLimits())
	if err != nil {
		t.Fatalf("small PNG refused: %v", err)
	}
	if pi.W != 2 || pi.H != 3 {
		t.Errorf("natural size: got %dx%d want 2x3", pi.W, pi.H)
	}
	if want := hex.EncodeToString(sum[:]); pi.SHA256 != want {
		t.Errorf("sha256: got %s want %s", pi.SHA256, want)
	}
	if pi.Origin != "body:small.png" {
		t.Errorf("origin: %q", pi.Origin)
	}
	if got := pi.RGBA.At(1, 2); got != srcImg.At(1, 2) {
		t.Errorf("pixel round-trip: got %v", got)
	}
}

func TestProbeAndDecodeConvertsNonRGBA(t *testing.T) {
	// A Gray source decodes to *image.Gray — NOT safe to index as RGBA.
	// ProbeAndDecode must normalise via image/draw. (Row 9's composite.ToRGBA
	// will later own the shared converter; spec keeps its private twin.)
	g := image.NewGray(image.Rect(0, 0, 4, 2))
	g.Set(3, 1, color.Gray{Y: 123})
	data := encodePNG(t, g)
	pi, err := ProbeAndDecode(NewBodySource("gray.png", data), DefaultLimits())
	if err != nil {
		t.Fatalf("gray PNG refused: %v", err)
	}
	if pi.RGBA == nil {
		t.Fatal("PinImage.RGBA is nil — non-RGBA source was not normalised")
	}
	want := color.RGBA{R: 123, G: 123, B: 123, A: 0xff} // gray -> rgba via draw.Src
	if got := pi.RGBA.At(3, 1); got != want {
		t.Errorf("gray->rgba: got %v want %v", got, want)
	}
}

func TestProbeAndDecodeEmbedNoFS(t *testing.T) {
	pi, err := ProbeAndDecode(Source{Scheme: SchemeEmbed, Name: "imgs/shopee_plate_372.png"}, DefaultLimits())
	if err != nil {
		t.Fatalf("embedded plate refused: %v", err)
	}
	if pi.W != 372 || pi.H != 767 {
		t.Errorf("plate natural size: got %dx%d want 372x767", pi.W, pi.H)
	}
	if pi.Origin != "embed:imgs/shopee_plate_372.png" {
		t.Errorf("origin: %q", pi.Origin)
	}
}

func TestReadBytesCap(t *testing.T) {
	l := DefaultLimits()
	l.MaxImageBytes = 16
	_, err := NewBodySource("b.png", make([]byte, 17)).ReadBytes(l)
	if err == nil || !strings.Contains(err.Error(), "MaxImageBytes") {
		t.Fatalf("want MaxImageBytes error; got %v", err)
	}
}

// ---- row 8 gate: path resolution ----

func TestResolveImageEscapeNamesEveryRoot(t *testing.T) {
	_, err := ResolveImage("/srv/images", "/srv/uploads", "../evil.png")
	if err == nil {
		t.Fatal(".. accepted; want image_not_permitted")
	}
	msg := err.Error()
	for _, want := range []string{"image_not_permitted", "/srv/images", "/srv/uploads", "autobox://"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message must contain %q; got: %s", want, msg)
		}
	}
	t.Logf("image_not_permitted message: %s", msg)
	// absolute paths and deep escapes too
	for _, p := range []string{"/etc/passwd", "a/../../etc/passwd", ".."} {
		if _, err := ResolveImage("/srv/images", "/srv/uploads", p); err == nil ||
			!strings.Contains(err.Error(), "image_not_permitted") {
			t.Errorf("path %q: want image_not_permitted; got %v", p, err)
		}
	}
}

func TestResolveImageEmbedDoesNoFilesystemLookup(t *testing.T) {
	tmp := t.TempDir()
	missingRoot := filepath.Join(tmp, "no-such-root")
	missingUpload := filepath.Join(tmp, "no-such-upload")
	for _, d := range []string{missingRoot, missingUpload} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Fatalf("fixture dir %s must not exist (err=%v)", d, err)
		}
	}
	src, err := ResolveImage(missingRoot, missingUpload, "autobox://imgs/shopee_plate_372.png")
	if err != nil {
		t.Fatalf("embedded asset refused although no root exists: %v", err)
	}
	if src.Scheme != SchemeEmbed || src.Name != "imgs/shopee_plate_372.png" {
		t.Errorf("got %+v want embed:imgs/shopee_plate_372.png", src)
	}
	// Load with the same non-existent root must work: the embedded spec's
	// pins are all autobox:// so no filesystem is touched anywhere.
	if _, err := Load("autobox://specs/shopee_plate.yaml", missingRoot, DefaultLimits()); err != nil {
		t.Errorf("Load of embedded spec with missing --images-root: %v", err)
	}
}

func TestResolveImageNotFoundNamesSchemeNameAndImagesRoute(t *testing.T) {
	_, err := ResolveImage("/srv/images", "/srv/uploads", "nope.png")
	if err == nil {
		t.Fatal("missing image accepted")
	}
	msg := err.Error()
	for _, want := range []string{"image_not_found", "nope.png", "GET /images"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message must contain %q; got: %s", want, msg)
		}
	}
}

func TestResolveImageOrderEmbedThenRootThenUpload(t *testing.T) {
	root := t.TempDir()
	up := t.TempDir()
	// file under root wins over a same-named upload
	if err := os.WriteFile(filepath.Join(root, "x.png"), []byte("R"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(up, "x.png"), []byte("U"), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := ResolveImage(root, up, "x.png")
	if err != nil || src.Scheme != SchemeFile {
		t.Fatalf("want file scheme, got %+v err %v", src, err)
	}
	// only-upload
	if err := os.WriteFile(filepath.Join(up, "u.png"), []byte("U"), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err = ResolveImage(root, up, "u.png")
	if err != nil || src.Scheme != SchemeUpload {
		t.Fatalf("want upload scheme, got %+v err %v", src, err)
	}
	// embedded asset addressed by bare name resolves to embed, no FS
	src, err = ResolveImage(root, up, "imgs/play_button.png")
	if err != nil || src.Scheme != SchemeEmbed {
		t.Fatalf("want embed scheme, got %+v err %v", src, err)
	}
	// a Source from ResolveImage round-trips through ReadBytes
	data, err := src.ReadBytes(DefaultLimits())
	if err != nil || len(data) == 0 {
		t.Fatalf("ReadBytes(embed): %v", err)
	}
	pi, err := ProbeAndDecode(src, DefaultLimits())
	if err != nil || pi.Origin != "embed:imgs/play_button.png" {
		t.Fatalf("ProbeAndDecode(embed): %v %+v", err, pi)
	}
}

func TestResolveImageFileRoundTrip(t *testing.T) {
	root := t.TempDir()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	data := encodePNG(t, img)
	if err := os.WriteFile(filepath.Join(root, "under.png"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := ResolveImage(root, "", "under.png")
	if err != nil || src.Scheme != SchemeFile {
		t.Fatalf("want file scheme; got %+v %v", src, err)
	}
	pi, err := ProbeAndDecode(src, DefaultLimits())
	if err != nil {
		t.Fatalf("decode file source: %v", err)
	}
	if pi.Origin != "file:under.png" {
		t.Errorf("origin %q", pi.Origin)
	}
}

func TestStoreUploadCreatesLazily(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "deep", "uploads") // does not exist yet
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("dir must start missing")
	}
	src, err := StoreUpload(dir, "a.png", []byte("bytes"), DefaultLimits())
	if err != nil {
		t.Fatalf("StoreUpload: %v", err)
	}
	if src.Scheme != SchemeUpload {
		t.Errorf("scheme %q", src.Scheme)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.png")); err != nil {
		t.Errorf("upload not written: %v", err)
	}
	// unsafe names are refused the same way reads are
	if _, err := StoreUpload(dir, "../escape.png", []byte("x"), DefaultLimits()); err == nil ||
		!strings.Contains(err.Error(), "image_not_permitted") {
		t.Fatalf("want image_not_permitted; got %v", err)
	}
}

func TestDefaultUploadDirIsPerPidAndLazy(t *testing.T) {
	d := DefaultUploadDir()
	if !strings.Contains(d, "autobox-uploads-") {
		t.Errorf("unexpected default upload dir %q", d)
	}
	// Merely asking for the default must not create anything new per call —
	// the dir appears only on StoreUpload. (It may pre-exist from another
	// test in this process, so check the pid suffix instead.)
	if want := filepath.Join(os.TempDir(), "autobox-uploads-"+strconv.Itoa(os.Getpid())); d != want {
		t.Errorf("DefaultUploadDir()=%q want %q", d, want)
	}
}

// ---- row 8 gate: the embedded shopee spec + the 61-render rule ----

func TestEmbeddedShopeeSpecValidatesAndCarriesTheScaleRule(t *testing.T) {
	f, err := Load("autobox://specs/shopee_plate.yaml", "", DefaultLimits())
	if err != nil {
		t.Fatalf("embedded shopee_plate.yaml must validate: %v", err)
	}
	if len(f.Pins) != 2 {
		t.Fatalf("pins: %d", len(f.Pins))
	}
	var crop, plate *Pin
	for i := range f.Pins {
		switch f.Pins[i].ID {
		case "december_crop":
			crop = &f.Pins[i]
		case "plate_frame":
			plate = &f.Pins[i]
		}
	}
	if crop == nil || plate == nil {
		t.Fatalf("expected december_crop + plate_frame, got %+v", f.Pins)
	}
	if crop.Fit != "engine_scale" || crop.ScaleRefW != 682 {
		t.Errorf("crop: want fit engine_scale + scale_ref_w 682, got %q/%d", crop.Fit, crop.ScaleRefW)
	}
	// plate_frame declares no scale_ref_w: Validate leaves it 0 ("natural,
	// filled at decode") — board.NewPin substitutes src.W.
	if plate.ScaleRefW != 0 {
		t.Errorf("plate scale_ref_w want 0 (deferred), got %d", plate.ScaleRefW)
	}

	// THE RULE, end to end through the spec -> PinOpts seam:
	//   round(112 * 372 / 682) = 61
	opts, err := crop.ToPinOpts()
	if err != nil {
		t.Fatalf("ToPinOpts: %v", err)
	}
	if opts.ScaleRefW != 682 || opts.Fit != board.FitEngineScale {
		t.Fatalf("PinOpts lost the scale contract: %+v", opts)
	}
	cropImg := &board.PinImage{W: 112, H: 20, Origin: crop.Image}
	p, err := board.NewPin(crop.ID, cropImg, opts)
	if err != nil {
		t.Fatalf("NewPin(crop): %v", err)
	}
	if err := p.ResolveRender(372); err != nil {
		t.Fatalf("ResolveRender(crop): %v", err)
	}
	if p.RenderW != 61 {
		t.Errorf("61-render rule: crop render_w = %d, want 61", p.RenderW)
	}

	// whole-frame case: 372-plate at capture_w 372 renders 1:1, and the
	// deferred scale_ref default happened in NewPin, not in Validate.
	popts, err := plate.ToPinOpts()
	if err != nil {
		t.Fatalf("ToPinOpts(plate): %v", err)
	}
	plateImg := &board.PinImage{W: 372, H: 767, Origin: plate.Image}
	pp, err := board.NewPin(plate.ID, plateImg, popts)
	if err != nil {
		t.Fatalf("NewPin(plate): %v", err)
	}
	if pp.ScaleRefW != 372 {
		t.Errorf("NewPin must default scale_ref_w to natural 372, got %d", pp.ScaleRefW)
	}
	if err := pp.ResolveRender(372); err != nil {
		t.Fatalf("ResolveRender(plate): %v", err)
	}
	if pp.RenderW != 372 {
		t.Errorf("plate render_w = %d, want 372", pp.RenderW)
	}
	// the zone from the spec survived the hop as a source-px board.Zone
	if len(pp.Zones) != 1 || pp.Zones[0].ID != "claim_btn" || pp.Zones[0].Rect != (board.Rect{X: 279, Y: 170, W: 61, H: 11}) {
		t.Errorf("claim_btn zone did not survive ToPinOpts: %+v", pp.Zones)
	}
}

// ---- Load plumbing ----

func TestLoadMissingEmbeddedSpecListsAvailable(t *testing.T) {
	_, err := Load("autobox://specs/nope.yaml", "", DefaultLimits())
	if err == nil || !strings.Contains(err.Error(), "specs/shopee_plate.yaml") {
		t.Fatalf("want listing of embedded specs; got %v", err)
	}
}

func TestLoadFilesystemSpecRootResolvesImages(t *testing.T) {
	dir := t.TempDir()
	spec := "window: {width: 10, height: 10}\npins:\n  - {id: a, image: mine.png, at: [0,0]}\n"
	if err := os.WriteFile(filepath.Join(dir, "s.yaml"), []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	// root without the image -> FM32 failure at load time
	if _, err := Load(filepath.Join(dir, "s.yaml"), dir, DefaultLimits()); err == nil ||
		!strings.Contains(err.Error(), "image_not_found") {
		t.Fatalf("want image_not_found for missing mine.png; got %v", err)
	}
	// with the image present, and root=="" for the pure-parse path
	if err := os.WriteFile(filepath.Join(dir, "mine.png"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(filepath.Join(dir, "s.yaml"), dir, DefaultLimits()); err != nil {
		t.Fatalf("load with resolvable image: %v", err)
	}
}

func TestBackgroundToBoard(t *testing.T) {
	b := Background{Color: "#1a2b3c", Seed: 9}
	bb, err := b.BackgroundToBoard()
	if err != nil {
		t.Fatal(err)
	}
	if bb.Color.R != 0x1a || bb.Color.G != 0x2b || bb.Color.B != 0x3c || bb.Color.A != 0xff || bb.Seed != 9 {
		t.Errorf("bad color/seed: %+v", bb)
	}
	if _, err := (Background{Color: "zzz"}).BackgroundToBoard(); err == nil {
		t.Error("bad color accepted")
	}
	if _, err := (Background{Mode: "image"}).BackgroundToBoard(); err == nil {
		t.Error("mode image without image accepted")
	}
}

func TestImageB64ToSource(t *testing.T) {
	p := Pin{ID: "a", ImageB64: "aGVsbG8="} // "hello"
	src, err := p.ImageB64ToSource(DefaultLimits())
	if err != nil || src.Scheme != SchemeBody || string(src.body) != "hello" {
		t.Fatalf("b64: %+v %v", src, err)
	}
	l := DefaultLimits()
	l.MaxImageBytes = 4
	if _, err := p.ImageB64ToSource(l); err == nil || !strings.Contains(err.Error(), "MaxImageBytes") {
		t.Fatalf("want decoded-size cap; got %v", err)
	}
}
