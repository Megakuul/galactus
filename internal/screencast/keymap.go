package screencast

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// X11/xkb keysyms of the keys a browser names in KeyboardEvent.key.
var namedKeysyms = map[string]uint32{
	"Backspace": 0xff08, "Tab": 0xff09, "Enter": 0xff0d, "Escape": 0xff1b, "Delete": 0xffff,
	"Home": 0xff50, "ArrowLeft": 0xff51, "ArrowUp": 0xff52, "ArrowRight": 0xff53, "ArrowDown": 0xff54,
	"PageUp": 0xff55, "PageDown": 0xff56, "End": 0xff57, "Insert": 0xff63, "ContextMenu": 0xff67,
	"PrintScreen": 0xff61, "Pause": 0xff13, "ScrollLock": 0xff14,
	"F1": 0xffbe, "F2": 0xffbf, "F3": 0xffc0, "F4": 0xffc1, "F5": 0xffc2, "F6": 0xffc3,
	"F7": 0xffc4, "F8": 0xffc5, "F9": 0xffc6, "F10": 0xffc7, "F11": 0xffc8, "F12": 0xffc9,
	"Shift": symShiftL, "Control": symControlL, "Alt": symAltL, "Meta": symSuperL, "OS": symSuperL,
}

const (
	symShiftL   = 0xffe1
	symShiftR   = 0xffe2
	symControlL = 0xffe3
	symControlR = 0xffe4
	symAltL     = 0xffe9
	symSuperL   = 0xffeb
)

// keysymFor translates KeyboardEvent.key (and .code, to tell left from
// right) to a keysym. ok is false for keys that are not forwarded: dead
// keys, lock keys and AltGr, whose effect already shows in the key values
// of the keys typed with them.
func keysymFor(key, code string) (uint32, bool) {
	if sym, ok := namedKeysyms[key]; ok {
		switch code {
		case "ShiftRight":
			return symShiftR, true
		case "ControlRight":
			return symControlR, true
		}
		return sym, true
	}
	if r, n := utf8.DecodeRuneInString(key); n == len(key) && n > 0 && r != utf8.RuneError {
		return runeKeysym(r), true
	}
	return 0, false
}

func runeKeysym(r rune) uint32 {
	switch {
	case r == '\n' || r == '\r':
		return 0xff0d
	case r == '\t':
		return 0xff09
	case r >= 0x20 && r <= 0x7e, r >= 0xa0 && r <= 0xff:
		return uint32(r)
	}
	return 0x01000000 | uint32(r)
}

// usKeys places keysyms where a US keyboard has them: evdev key code,
// unshifted, shifted. Software that reads scan codes instead of symbols
// (games, mostly) then sees the key a US keyboard user would have pressed.
var usKeys = [][3]uint32{
	{1, 0xff1b, 0}, {14, 0xff08, 0}, {15, 0xff09, 0}, {28, 0xff0d, 0}, {57, ' ', 0},
	{2, '1', '!'}, {3, '2', '@'}, {4, '3', '#'}, {5, '4', '$'}, {6, '5', '%'}, {7, '6', '^'},
	{8, '7', '&'}, {9, '8', '*'}, {10, '9', '('}, {11, '0', ')'}, {12, '-', '_'}, {13, '=', '+'},
	{16, 'q', 'Q'}, {17, 'w', 'W'}, {18, 'e', 'E'}, {19, 'r', 'R'}, {20, 't', 'T'}, {21, 'y', 'Y'},
	{22, 'u', 'U'}, {23, 'i', 'I'}, {24, 'o', 'O'}, {25, 'p', 'P'}, {26, '[', '{'}, {27, ']', '}'},
	{30, 'a', 'A'}, {31, 's', 'S'}, {32, 'd', 'D'}, {33, 'f', 'F'}, {34, 'g', 'G'}, {35, 'h', 'H'},
	{36, 'j', 'J'}, {37, 'k', 'K'}, {38, 'l', 'L'}, {39, ';', ':'}, {40, '\'', '"'}, {41, '`', '~'},
	{43, '\\', '|'}, {44, 'z', 'Z'}, {45, 'x', 'X'}, {46, 'c', 'C'}, {47, 'v', 'V'}, {48, 'b', 'B'},
	{49, 'n', 'N'}, {50, 'm', 'M'}, {51, ',', '<'}, {52, '.', '>'}, {53, '/', '?'},
	{42, symShiftL, 0}, {54, symShiftR, 0}, {29, symControlL, 0}, {97, symControlR, 0},
	{56, symAltL, 0}, {125, symSuperL, 0},
	{59, 0xffbe, 0}, {60, 0xffbf, 0}, {61, 0xffc0, 0}, {62, 0xffc1, 0}, {63, 0xffc2, 0}, {64, 0xffc3, 0},
	{65, 0xffc4, 0}, {66, 0xffc5, 0}, {67, 0xffc6, 0}, {68, 0xffc7, 0}, {87, 0xffc8, 0}, {88, 0xffc9, 0},
	{102, 0xff50, 0}, {103, 0xff52, 0}, {104, 0xff55, 0}, {105, 0xff51, 0}, {106, 0xff53, 0},
	{107, 0xff57, 0}, {108, 0xff54, 0}, {109, 0xff56, 0}, {110, 0xff63, 0}, {111, 0xffff, 0},
	{99, 0xff61, 0}, {119, 0xff13, 0}, {70, 0xff14, 0}, {127, 0xff67, 0},
}

const (
	// Key codes without a place on a keyboard hold whatever else is typed:
	// accented letters, symbols of other layouts, emoji.
	spareFirst = 130
	spareCount = 110
)

type keyPlace struct {
	code    uint32
	shifted bool
	levels  int
}

// keyTable maps keysyms to key codes of a keymap it generates. Symbols a
// US keyboard does not have, or has on the other shift level than the one
// the user is holding, get a spare one-level key; the keymap then changes
// and must be given to the compositor again.
type keyTable struct {
	fixed map[uint32]keyPlace
	spare [spareCount]uint32
	slot  map[uint32]int
	next  int
	held  map[uint32]int // key code -> times pressed
}

func newKeyTable() *keyTable {
	t := &keyTable{fixed: map[uint32]keyPlace{}, slot: map[uint32]int{}, held: map[uint32]int{}}
	for _, k := range usKeys {
		if k[2] == 0 {
			t.fixed[k[1]] = keyPlace{code: k[0], levels: 1}
			continue
		}
		t.fixed[k[1]] = keyPlace{code: k[0], levels: 2}
		t.fixed[k[2]] = keyPlace{code: k[0], levels: 2, shifted: true}
	}
	return t
}

// resolve returns the evdev key code that produces sym while shift is or
// is not held. changed reports that the keymap was extended.
func (t *keyTable) resolve(sym uint32, shift bool) (code uint32, changed bool) {
	if p, ok := t.fixed[sym]; ok && (p.levels == 1 || p.shifted == shift) {
		return p.code, false
	}
	if i, ok := t.slot[sym]; ok {
		return spareFirst + uint32(i), false
	}
	// Take the next slot that is not held down right now.
	for range spareCount {
		i := t.next
		t.next = (t.next + 1) % spareCount
		if t.held[spareFirst+uint32(i)] > 0 {
			continue
		}
		if old := t.spare[i]; old != 0 {
			delete(t.slot, old)
		}
		t.spare[i] = sym
		t.slot[sym] = i
		return spareFirst + uint32(i), true
	}
	return 0, false
}

// keymap is the xkb source of the table. Key codes in xkb are evdev + 8.
func (t *keyTable) keymap() string {
	var codes, syms strings.Builder
	add := func(code uint32, levels string) {
		fmt.Fprintf(&codes, "<K%d> = %d;\n", code, code+8)
		fmt.Fprintf(&syms, "key <K%d> { [ %s ] };\n", code, levels)
	}
	for _, k := range usKeys {
		if k[2] == 0 {
			add(k[0], fmt.Sprintf("0x%x", k[1]))
		} else {
			add(k[0], fmt.Sprintf("0x%x, 0x%x", k[1], k[2]))
		}
	}
	for i, sym := range t.spare {
		if sym != 0 {
			add(spareFirst+uint32(i), fmt.Sprintf("0x%x", sym))
		}
	}
	return "xkb_keymap {\n" +
		"xkb_keycodes \"galactus\" {\nminimum = 8;\nmaximum = 255;\n" + codes.String() + "};\n" +
		"xkb_types \"galactus\" { include \"complete\" };\n" +
		"xkb_compatibility \"galactus\" { include \"complete\" };\n" +
		"xkb_symbols \"galactus\" {\n" + syms.String() +
		"modifier_map Shift { <K42>, <K54> };\n" +
		"modifier_map Control { <K29>, <K97> };\n" +
		"modifier_map Mod1 { <K56> };\n" +
		"modifier_map Mod4 { <K125> };\n" +
		"};\n};\n"
}

func isShift(sym uint32) bool { return sym == symShiftL || sym == symShiftR }
