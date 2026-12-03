package xwindow

import (
	"fmt"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgbutil/keybind"
)

// KeyMap decodes key events without keybind.Initialize and without xevent
// (plan §4.5): Initialize installs an xevent.MappingNotify handler that only
// fires under xu.EventLoop() — which this program never runs, because the
// Pump owns the event stream — and keybind.KeysymGet would then dereference a
// nil keymap. Everything here is loaded once via two core requests and read
// as a pure table afterwards.
//
// Keymap changes mid-session are a documented limitation: the Pump reports a
// MappingNotify as a NOTE and keeps decoding with this table.
type KeyMap struct {
	first      uint8 // first keycode covered by syms (Setup.MinKeycode)
	perKeycode uint8 // keysyms per keycode (usually 2 or 4)
	syms       []xproto.Keysym
	modMap     map[xproto.Keycode]uint16 // keycode -> modifier mask bits
}

// LoadKeyMap fetches the keyboard mapping (MinKeycode..MaxKeycode from the
// live setup) and the modifier mapping. Owner goroutine only (requests).
func LoadKeyMap(c *xgb.Conn) (*KeyMap, error) {
	setup := xproto.Setup(c)
	if setup == nil {
		return nil, fmt.Errorf("xwindow: LoadKeyMap: no setup info")
	}
	first := uint8(setup.MinKeycode)
	count := uint8(int(setup.MaxKeycode) - int(setup.MinKeycode) + 1)
	if count == 0 {
		return nil, fmt.Errorf("xwindow: LoadKeyMap: server reports MaxKeycode < MinKeycode")
	}
	kmReply, err := xproto.GetKeyboardMapping(c, xproto.Keycode(first), count).Reply()
	if err != nil {
		return nil, fmt.Errorf("xwindow: GetKeyboardMapping: %w", err)
	}
	if kmReply.KeysymsPerKeycode == 0 {
		return nil, fmt.Errorf("xwindow: GetKeyboardMapping: keysyms-per-keycode 0")
	}
	modReply, err := xproto.GetModifierMapping(c).Reply()
	if err != nil {
		return nil, fmt.Errorf("xwindow: GetModifierMapping: %w", err)
	}
	km := &KeyMap{
		first:      first,
		perKeycode: kmReply.KeysymsPerKeycode,
		syms:       kmReply.Keysyms,
		modMap:     map[xproto.Keycode]uint16{},
	}
	// The reply is 8 modifier slots (Shift, Lock, Control, Mod1..Mod5), each
	// with KeycodesPerModifier keycodes (0 = unused). Mask bit i = 1<<i, the
	// KeyButMask* numbering.
	per := int(modReply.KeycodesPerModifier)
	for i := 0; i < 8; i++ {
		for j := 0; j < per; j++ {
			idx := i*per + j
			if idx >= len(modReply.Keycodes) {
				break
			}
			if k := modReply.Keycodes[idx]; k != 0 {
				km.modMap[k] |= 1 << uint(i)
			}
		}
	}
	return km, nil
}

// Keysym returns the keysym for a keycode under the given state mask.
// Column rule (plan §4.5): column = shift?1:0, plus 2 when Lock is on. That
// composition is what makes CapsLock behave: with per=2 groups, shift+lock is
// (1+2)%2 = 1 — Shift under CapsLock types the *unshifted* shifted column,
// exactly like the server does. Out-of-range keycodes return 0 (NoSymbol).
func (k *KeyMap) Keysym(keycode uint8, state uint16) xproto.Keysym {
	if k == nil || k.perKeycode == 0 {
		return 0
	}
	i := int(keycode) - int(k.first)
	if i < 0 || i*int(k.perKeycode) >= len(k.syms) {
		return 0
	}
	col := 0
	if state&xproto.KeyButMaskShift != 0 {
		col = 1
	}
	if state&xproto.KeyButMaskLock != 0 {
		col += 2
	}
	col %= int(k.perKeycode)
	sym := k.syms[i*int(k.perKeycode)+col]
	// A column past the per-keycode keylist (some servers list 1 sym for
	// digits etc.) is already handled by the modulo; a NoSymbol entry is
	// returned as-is (Name falls back).
	return sym
}

// Name is the human name of the key ("a", "Return", "shiftleft"→"Shift_L"?
// no: keybind.KeysymToStr returns the X names — "a", "Return", "Shift_L").
// Unknown keysyms fall back to "keysym=0x%x" so a Raw event always carries
// something falsifiable instead of the empty string.
func (k *KeyMap) Name(keycode uint8, state uint16) string {
	sym := k.Keysym(keycode, state)
	if sym == 0 {
		return ""
	}
	if s := keybind.KeysymToStr(sym); s != "" {
		return s
	}
	return fmt.Sprintf("keysym=0x%x", uint32(sym))
}

// IsModifier reports whether the keycode is bound to any modifier (the
// machine counts these separately from the event ring, §4.5).
func (k *KeyMap) IsModifier(keycode uint8) bool {
	if k == nil {
		return false
	}
	_, ok := k.modMap[xproto.Keycode(keycode)]
	return ok
}

// KeycodeForSym returns the first keycode whose ANY column produces sym. It
// exists for the Live key-injection test (row 34): xgbutil's keybind package
// has no KeysymToKeycode helper in this version (verified: keybind.go lists
// only ParseString/StrToKeycodes, which need an initialized xu and a running
// event loop), and the plan forbids keybind.Initialize — so the lookup walks
// the table we already loaded. (Deviation, reported.)
func (k *KeyMap) KeycodeForSym(sym xproto.Keysym) (uint8, bool) {
	if k == nil || k.perKeycode == 0 {
		return 0, false
	}
	for i, s := range k.syms {
		if s == sym {
			return uint8(int(k.first) + i/int(k.perKeycode)), true
		}
	}
	return 0, false
}
