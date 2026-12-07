package rfb

// X11 keysyms (keysymdef.h) for the keys that have no printable ASCII code.
// Key accepts any other keysym as a plain number.
const (
	KeyBackSpace uint32 = 0xff08
	KeyTab       uint32 = 0xff09
	KeyReturn    uint32 = 0xff0d
	KeyEscape    uint32 = 0xff1b
	KeyLeft      uint32 = 0xff51
	KeyUp        uint32 = 0xff52
	KeyRight     uint32 = 0xff53
	KeyDown      uint32 = 0xff54
	KeyShiftL    uint32 = 0xffe1
	KeyControlL  uint32 = 0xffe3
	KeyAltL      uint32 = 0xffe9
	KeySuperL    uint32 = 0xffeb
)

// Pointer button bits for Pointer; the wheel is two buttons.
const (
	ButtonLeft uint8 = 1 << iota
	ButtonMiddle
	ButtonRight
	ButtonWheelUp
	ButtonWheelDown
)

// Keysym returns the keysym that types r: a printable ASCII character is its
// own keysym, and newline, carriage return, tab, backspace and escape map to
// their keys. Everything else reports false; typing non-ASCII text belongs to
// the server (xdotool or the clipboard), not to this package.
func Keysym(r rune) (uint32, bool) {
	switch {
	case r >= 0x20 && r <= 0x7e:
		return uint32(r), true
	case r == '\n' || r == '\r':
		return KeyReturn, true
	case r == '\t':
		return KeyTab, true
	case r == '\b':
		return KeyBackSpace, true
	case r == 0x1b:
		return KeyEscape, true
	default:
		return 0, false
	}
}
