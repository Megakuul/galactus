package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/core"
)

// termConn carries binary frames with terminal bytes; a text frame from the
// browser is a control message (resize), as docs/API.md describes.
type termConn struct {
	c *websocket.Conn
	r *http.Request
}

func acceptTerminal(w http.ResponseWriter, r *http.Request) *termConn {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return nil
	}
	return &termConn{c, r}
}

func (t *termConn) write(s string) error {
	return t.c.Write(t.r.Context(), websocket.MessageBinary, []byte(s))
}

// read returns typed bytes, or a resize (cols > 0).
func (t *termConn) read() (data []byte, cols, rows int, err error) {
	typ, data, err := t.c.Read(t.r.Context())
	if err != nil {
		return nil, 0, 0, err
	}
	if typ == websocket.MessageText {
		var m struct {
			Type       string `json:"type"`
			Cols, Rows int
		}
		if json.Unmarshal(data, &m) == nil && m.Type == "resize" {
			return nil, m.Cols, m.Rows, nil
		}
		return nil, 0, 0, nil
	}
	return data, 0, 0, nil
}

// fakeTerminal echoes what is typed, like a very dumb shell, and reports
// resizes, so the terminal view can be exercised end to end.
func fakeTerminal(w http.ResponseWriter, r *http.Request, what string) {
	t := acceptTerminal(w, r)
	if t == nil {
		return
	}
	defer t.c.CloseNow()
	t.write(fmt.Sprintf("\x1b[1mGalactus devserver fake terminal\x1b[0m: %s\r\nsize %sx%s. Type something; it is echoed. \x1b[33mexit\x1b[0m closes, \x1b[33mcolors\x1b[0m prints a test card.\r\n\x1b[32m❯\x1b[0m ",
		what, r.URL.Query().Get("cols"), r.URL.Query().Get("rows")))
	var line []byte
	for {
		data, cols, rows, err := t.read()
		if err != nil {
			return
		}
		if cols > 0 {
			t.write(fmt.Sprintf("\r\n\x1b[2m[resized to %dx%d]\x1b[0m\r\n\x1b[32m❯\x1b[0m %s", cols, rows, line))
			continue
		}
		for _, b := range data {
			switch b {
			case '\r':
				cmd := strings.TrimSpace(string(line))
				line = line[:0]
				out := "\r\n"
				switch cmd {
				case "":
				case "exit":
					t.write("\r\nbye\r\n")
					t.c.Close(websocket.StatusNormalClosure, "exited")
					return
				case "colors":
					for i := 0; i < 16; i++ {
						out += fmt.Sprintf("\x1b[48;5;%dm  ", i)
					}
					out += "\x1b[0m\r\n\x1b[1mbold\x1b[0m \x1b[3mitalic\x1b[0m \x1b[4munderline\x1b[0m \x1b[7minverse\x1b[0m \x1b[38;2;255;128;0mtruecolor\x1b[0m\r\n"
				default:
					out += "you typed: " + cmd + "\r\n"
				}
				t.write(out + "\x1b[32m❯\x1b[0m ")
			case 0x7f:
				if len(line) > 0 {
					line = line[:len(line)-1]
					t.write("\b \b")
				}
			case 0x03:
				line = line[:0]
				t.write("^C\r\n\x1b[32m❯\x1b[0m ")
			default:
				if b >= 0x20 {
					line = append(line, b)
					t.write(string([]byte{b}))
				}
			}
		}
	}
}

// loginTerminal plays a CLI login: it prints a URL, waits for Enter (or a
// pasted code and Enter), reports success and closes. done runs on success.
func loginTerminal(w http.ResponseWriter, r *http.Request, provider core.AgentKind, done func()) {
	t := acceptTerminal(w, r)
	if t == nil {
		return
	}
	defer t.c.CloseNow()
	cmd, url := "claude auth login --claudeai", "https://claude.ai/oauth/authorize?code=true&client_id=9d1c250a-e61b-44d9-88ed-5944d1962f5e&response_type=code&scope=user%3Ainference+user%3Aprofile&state="+b64(randBytes(18))
	switch provider {
	case core.AgentCodex:
		cmd, url = "codex login --device-auth", "https://auth.openai.com/codex/device"
	case core.AgentGemini, core.AgentAntigravity:
		cmd, url = "agy auth login", "https://accounts.google.com/o/oauth2/v2/auth?client_id=681255809395-dev.apps.googleusercontent.com&response_type=code&state="+b64(randBytes(18))
	}
	t.write("\x1b[2m$ " + cmd + "\x1b[0m\r\n\r\n")
	time.Sleep(400 * time.Millisecond)
	t.write("Open this URL in a browser to sign in:\r\n\r\n  \x1b[4;36m" + url + "\x1b[0m\r\n\r\n")
	if provider == core.AgentCodex {
		t.write("and enter the one-time code \x1b[1mQ7KD-2XMV\x1b[0m\r\n\r\n")
	}
	t.write("\x1b[2m(devserver: nothing is contacted. Press Enter to pretend you signed in.)\x1b[0m\r\nPaste the code here if prompted > ")
	for {
		data, _, _, err := t.read()
		if err != nil {
			return
		}
		if bytes.ContainsAny(data, "\r\n") {
			break
		}
		for _, b := range data {
			if b >= 0x20 && b != 0x7f {
				t.write("*")
			}
		}
	}
	t.write("\r\n\r\nVerifying…")
	time.Sleep(900 * time.Millisecond)
	t.write("\r\n\x1b[1;32mLogged in\x1b[0m as owner@example.org. You can close this window.\r\n")
	done()
	time.Sleep(300 * time.Millisecond)
	t.c.Close(websocket.StatusNormalClosure, "logged in")
}

// fakeScreenshot draws a desktop with one window. tick moves the window a
// little, so two captures in a row visibly differ.
func fakeScreenshot(tick int64) []byte {
	const w, h = 1280, 720
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{uint8(18 + x/16), uint8(22 + y/12), 64, 255})
		}
	}
	rect := func(x0, y0, x1, y1 int, c color.RGBA) {
		for y := max(y0, 0); y < min(y1, h); y++ {
			for x := max(x0, 0); x < min(x1, w); x++ {
				img.SetRGBA(x, y, c)
			}
		}
	}
	rect(0, 0, w, 28, color.RGBA{12, 14, 22, 255}) // top bar
	ox, oy := 260+int(tick%7)*12, 130+int(tick%5)*8
	rect(ox+6, oy+6, ox+766, oy+466, color.RGBA{0, 0, 0, 90}) // shadow
	rect(ox, oy, ox+760, oy+460, color.RGBA{238, 239, 243, 255})
	rect(ox, oy, ox+760, oy+34, color.RGBA{57, 73, 212, 255}) // title bar
	for i := 0; i < 9; i++ {                                  // lines of "text"
		rect(ox+28, oy+70+i*38, ox+28+420+(i*97)%260, oy+84+i*38, color.RGBA{180, 184, 198, 255})
	}
	rect(ox+560, oy+380, ox+720, oy+424, color.RGBA{34, 160, 107, 255}) // a button
	var buf bytes.Buffer
	png.Encode(&buf, img)
	return buf.Bytes()
}
