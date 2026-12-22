package screencast

import (
	"encoding/json"
	"errors"
	"math"
)

// inputMsg is one message of the input WebSocket, as JSON text:
//
//	{"t":"move","x":0.5,"y":0.25}              pointer position, fractions of the screen
//	{"t":"button","b":0,"down":true,"x":..,"y":..}  0 left, 1 middle, 2 right
//	{"t":"wheel","dx":0,"dy":100}              CSS pixels
//	{"t":"key","key":"a","code":"KeyA","down":true}   KeyboardEvent.key and .code
//	{"t":"text","s":"hello"}                   typed text (on-screen keyboards)
//	{"t":"ping","n":1}                         answered with {"t":"pong","n":1}
type inputMsg struct {
	T    string   `json:"t"`
	X    *float64 `json:"x,omitempty"`
	Y    *float64 `json:"y,omitempty"`
	B    int      `json:"b,omitempty"`
	Down bool     `json:"down,omitempty"`
	DX   float64  `json:"dx,omitempty"`
	DY   float64  `json:"dy,omitempty"`
	Key  string   `json:"key,omitempty"`
	Code string   `json:"code,omitempty"`
	S    string   `json:"s,omitempty"`
	N    int64    `json:"n,omitempty"`
}

const maxInputText = 4096

// applyInput hands one message to the injector. It returns a reply to send
// back, if any. Unknown and malformed messages are errors: the viewer is
// this package's own page.
func applyInput(in injector, raw []byte) ([]byte, error) {
	var m inputMsg
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, errors.New("malformed input message")
	}
	pos := func() bool {
		if m.X == nil || m.Y == nil || math.IsNaN(*m.X) || math.IsNaN(*m.Y) {
			return false
		}
		in.move(*m.X, *m.Y)
		return true
	}
	switch m.T {
	case "move":
		if !pos() {
			return nil, errors.New("move without a position")
		}
	case "button":
		if m.B < 0 || m.B > 2 {
			return nil, errors.New("unknown button")
		}
		pos() // optional: where the button is pressed
		in.button(m.B, m.Down)
	case "wheel":
		if math.IsNaN(m.DX) || math.IsNaN(m.DY) || math.Abs(m.DX) > 1e5 || math.Abs(m.DY) > 1e5 {
			return nil, errors.New("implausible wheel distance")
		}
		in.wheel(m.DX, m.DY)
	case "key":
		sym, ok := keysymFor(m.Key, m.Code)
		if !ok {
			return nil, nil // dead keys, lock keys: nothing to forward
		}
		in.key(sym, m.Code, m.Down)
	case "text":
		if len(m.S) > maxInputText {
			return nil, errors.New("text too long")
		}
		in.text(m.S)
	case "ping":
		return json.Marshal(inputMsg{T: "pong", N: m.N})
	default:
		return nil, errors.New("unknown input message")
	}
	return nil, nil
}
