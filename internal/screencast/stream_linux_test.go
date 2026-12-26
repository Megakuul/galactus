package screencast

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// serve runs a stream of a display behind an HTTP server on localhost.
func serve(t *testing.T, o Options) (*Server, string) {
	t.Helper()
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() {
		ts.CloseClientConnections()
		s.Close()
		ts.Close()
	})
	return s, ts.URL
}

func getStatus(t *testing.T, url string) Status {
	t.Helper()
	resp, err := http.Get(url + "/status")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var st Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

// readBarcode is evaluated in the viewer: it reads the test client's time
// code from the canvas and returns [milliseconds, valid].
const readBarcodeJS = `(() => {
  const c = document.getElementById('screen');
  const row = c.getContext('2d').getImageData(0, Math.round(16 * c.height / 1080), c.width, 1).data;
  let ms = 0, sum = 0;
  const step = 32 * c.width / 1920;
  for (let i = 0; i < 48; i++) {
    const x = Math.floor(i * step + step / 2) * 4;
    const bit = (row[x] + row[x + 1] + row[x + 2]) / 3 > 128 ? 1 : 0;
    if (i < 44) ms = ms * 2 + bit; else sum = sum * 2 + bit;
  }
  let want = 5;
  for (let v = ms; v > 0; v = Math.floor(v / 16)) want ^= v % 16;
  return [ms, sum === want];
})()`

// installLatencyProbeJS makes the viewer record, at every painted frame,
// how old the time code in it is.
const installLatencyProbeJS = `(() => {
  window.__ages = [];
  const c = document.getElementById('screen');
  const ctx = c.getContext('2d');
  const draw = ctx.drawImage.bind(ctx);
  ctx.drawImage = (...args) => {
    draw(...args);
    const [ms, ok] = ` + readBarcodeJS + `;
    if (ok) window.__ages.push(Date.now() - ms);
  };
  return true;
})()`

func percentile(v []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return s[int(p*float64(len(s)-1))]
}

// TestViewerInChromium is the whole thing end to end: a virtual display
// with an animated program in it, the stream, the viewer page in a real
// browser under the page's Content-Security-Policy, and input from the
// browser back to the program.
func TestViewerInChromium(t *testing.T) {
	needTools(t, "sway", "ffmpeg")
	b := startBrowser(t)
	d := newDisplay(t, DisplayOptions{NoXwayland: true})
	c := startClient(t, d, "")
	for _, mode := range []string{"h264", "mjpeg"} {
		t.Run(mode, func(t *testing.T) {
			b.t = t
			s, url := serve(t, Options{Display: d, Encoder: os.Getenv("GALACTUS_SCREENCAST_TEST_ENCODER")})
			if st := s.Status(); !st.H264.Available || !st.Input.Available || st.Width != 1920 || st.Height != 1080 {
				t.Fatalf("status before the first viewer: %+v", st)
			}
			c.mark()
			b.navigate(url + "/?mode=" + mode)
			b.until("the viewer to show frames", fmt.Sprintf("window.screencast && window.screencast.mode === %q && window.screencast.frames > 5", mode))

			// The picture is the display's, and it changes.
			var size [2]int
			b.eval("[document.getElementById('screen').width, document.getElementById('screen').height]", &size)
			if size != [2]int{1920, 1080} {
				t.Errorf("canvas is %v, want 1920x1080", size)
			}
			var first, second struct {
				Ms float64
				Ok bool
			}
			read := func(out *struct {
				Ms float64
				Ok bool
			}) {
				var v [2]any
				b.eval(readBarcodeJS, &v)
				out.Ms, _ = v[0].(float64)
				out.Ok, _ = v[1].(bool)
			}
			b.until("the time code of the test client to be readable in the decoded picture", readBarcodeJS+"[1]")
			read(&first)
			b.until("the picture to change", fmt.Sprintf("%s[0] > %f", readBarcodeJS, first.Ms))
			read(&second)
			if age := float64(time.Now().UnixMilli()) - second.Ms; age < 0 || age > 5000 {
				t.Errorf("the picture shown is %.0f ms old", age)
			}

			// Latency from the program drawing a frame to the browser
			// having painted it.
			b.eval(installLatencyProbeJS, nil)
			// The built-in JPEG encoder is slow under the race detector.
			b.until("latency samples", fmt.Sprintf("window.__ages.length >= %d", map[string]int{"h264": 60, "mjpeg": 8}[mode]))
			var ages []float64
			b.eval("window.__ages", &ages)
			st := getStatus(t, url)
			t.Logf("%s (%s): glass-to-glass median %.0f ms, p95 %.0f ms over %d frames; %.1f fps, %d kbit/s",
				mode, map[string]string{"h264": st.H264.Encoder, "mjpeg": st.MJPEG.Encoder}[mode],
				percentile(ages, 0.5), percentile(ages, 0.95), len(ages), st.FPS, st.BitrateKbps)
			if st.Viewers != 1 || !st.Encoding {
				t.Errorf("status while viewing: viewers %d, encoding %v", st.Viewers, st.Encoding)
			}
			if p := percentile(ages, 0.5); p > 1000 {
				t.Errorf("median latency %.0f ms", p)
			}

			// A click in the browser reaches the program, at the place
			// that was clicked: the canvas is scaled to the window, the
			// program sees display coordinates.
			b.until("the input channel", "window.screencast.inputOpen")
			var rect struct{ X, Y, W, H float64 }
			b.eval("(() => { const r = document.getElementById('screen').getBoundingClientRect(); return {X: r.left, Y: r.top, W: r.width, H: r.height}; })()", &rect)
			fx, fy := 0.25, 0.5
			if mode == "mjpeg" {
				fx, fy = 0.75, 0.25
			}
			x, y := rect.X+rect.W*fx, rect.Y+rect.H*fy
			b.mouse("mouseMoved", x, y, "none")
			b.mouse("mousePressed", x, y, "left")
			b.mouse("mouseReleased", x, y, "left")
			wantX, wantY := 1920*fx, 1080*fy
			near := func(line string) bool {
				var btn, state int
				var px, py float64
				if n, _ := fmt.Sscanf(line, "button %d %d %f %f", &btn, &state, &px, &py); n != 4 {
					return false
				}
				return btn == 0x110 && state == 1 && abs(px-wantX) < 4 && abs(py-wantY) < 4
			}
			c.wait(t, fmt.Sprintf("a left click near %.0f,%.0f", wantX, wantY), near)

			// A key typed in the browser arrives as that key.
			c.wait(t, "keyboard focus", func(l string) bool { return l == "focus" })
			key, code, vk, sym, evdev := "a", "KeyA", 65, "0x61,0x41", 30
			if mode == "mjpeg" {
				// Not on a US keyboard: takes a spare key of the keymap.
				key, code, vk, sym, evdev = "ä", "Quote", 222, "0xe4", 0
			}
			b.key("keyDown", key, code, vk, key)
			b.key("keyUp", key, code, vk, "")
			line := c.wait(t, "the key "+key, func(line string) bool {
				return strings.HasPrefix(line, "key ") && strings.HasSuffix(line, " 1 "+sym)
			})
			if evdev != 0 && !strings.HasPrefix(line, fmt.Sprintf("key %d ", evdev)) {
				t.Errorf("key %q arrived as %q, want key code %d", key, line, evdev)
			}

			if got := b.complaints(); len(got) > 0 {
				t.Errorf("the page has complaints (Content-Security-Policy violations, errors): %v", got)
			}
			// Leaving the page ends the encoder.
			b.navigate("about:blank")
			waitFor(t, "the encoder to stop after the last viewer left", func() bool {
				st := s.Status()
				return !st.Encoding && st.Viewers == 0 && !hasChild(t, "ffmpeg")
			})
		})
	}
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func hasChild(t *testing.T, name string) bool {
	for _, c := range childProcesses(t) {
		if c == name {
			return true
		}
	}
	return false
}

// dialVideo opens the video WebSocket the way a browser would.
func dialVideo(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http")+"/video", nil)
	if err != nil {
		body := ""
		if resp != nil {
			b, _ := io.ReadAll(resp.Body)
			body = string(b)
		}
		t.Fatalf("video: %v %s", err, body)
	}
	ws.SetReadLimit(64 << 20)
	t.Cleanup(func() { ws.CloseNow() })
	return ws
}

func readVideo(t *testing.T, ws *websocket.Conn) videoFrame {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	typ, data, err := ws.Read(ctx)
	if err != nil {
		t.Fatalf("video: %v", err)
	}
	if typ != websocket.MessageBinary {
		t.Fatalf("video: text message")
	}
	f, err := unmarshalVideoFrame(data)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// TestSharedEncoder: every viewer gets a decodable stream (configuration,
// then a key frame) from one ffmpeg, whenever it joins; without viewers
// there is none.
func TestSharedEncoder(t *testing.T) {
	needTools(t, "sway", "ffmpeg")
	d := newDisplay(t, DisplayOptions{Width: 640, Height: 480, NoXwayland: true})
	startClient(t, d, "")
	s, url := serve(t, Options{Display: d, Encoder: "software", Linger: 300 * time.Millisecond})
	if hasChild(t, "ffmpeg") {
		t.Fatal("an encoder runs before anyone watches")
	}
	expectStart := func(ws *websocket.Conn) uint32 {
		t.Helper()
		f := readVideo(t, ws)
		if f.Kind != frameConfig || len(f.Payload) < 7 || f.Payload[0] != 1 {
			t.Fatalf("first message is kind %d, want the decoder configuration", f.Kind)
		}
		if f.Width != 640 || f.Height != 480 {
			t.Fatalf("configuration says %dx%d", f.Width, f.Height)
		}
		f = readVideo(t, ws)
		if f.Kind != frameKey {
			t.Fatalf("second message is kind %d, want a key frame", f.Kind)
		}
		if age := time.Since(f.Captured); age < 0 || age > 10*time.Second {
			t.Fatalf("capture time is off by %v", age)
		}
		return f.Seq
	}
	a := dialVideo(t, url)
	seq := expectStart(a)
	for i := 0; i < 20; i++ {
		f := readVideo(t, a)
		if f.Seq != seq+1 {
			t.Fatalf("sequence jumps from %d to %d", seq, f.Seq)
		}
		seq = f.Seq
	}
	// A second viewer joins in the middle of a group of pictures.
	b := dialVideo(t, url)
	expectStart(b)
	n := 0
	for _, c := range childProcesses(t) {
		if c == "ffmpeg" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d encoders for two viewers, want 1", n)
	}
	if st := s.Status(); st.Viewers != 2 || !st.Encoding || st.H264.Codec == "" {
		t.Fatalf("status with two viewers: %+v", st)
	}
	a.CloseNow()
	b.CloseNow()
	waitFor(t, "the encoder to end", func() bool { return !hasChild(t, "ffmpeg") && !s.Status().Encoding })
	// And it comes back for the next viewer.
	expectStart(dialVideo(t, url))
}

func TestMJPEGAndStill(t *testing.T) {
	needTools(t, "sway")
	// A node with neither GPU nor ffmpeg: the display is composed in
	// software, the JPEG stream and stills are made in this process.
	d := newDisplay(t, DisplayOptions{Width: 800, Height: 600, NoXwayland: true, Software: true})
	if d.Renderer != "pixman (software)" {
		t.Fatalf("renderer %q", d.Renderer)
	}
	startClient(t, d, "")
	t.Setenv("PATH", t.TempDir())
	s, url := serve(t, Options{Display: d})
	st := s.Status()
	if st.H264.Available || !strings.Contains(st.H264.Reason, "ffmpeg is not installed") || !st.MJPEG.Available || st.Error != "" {
		t.Fatalf("status without ffmpeg: %+v", st)
	}
	resp, err := http.Get(url + "/video")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "ffmpeg") {
		t.Fatalf("video without ffmpeg: %d %s", resp.StatusCode, body)
	}

	resp, err = http.Get(url + "/video.mjpeg")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	mr := multipart.NewReader(resp.Body, params["boundary"])
	var pictures [][]byte
	for len(pictures) < 3 {
		part, err := mr.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		img, _ := io.ReadAll(part)
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(img))
		if err != nil || cfg.Width != 800 || cfg.Height != 600 {
			t.Fatalf("part %d: %v, %dx%d", len(pictures), err, cfg.Width, cfg.Height)
		}
		pictures = append(pictures, img)
	}
	if bytes.Equal(pictures[0], pictures[2]) {
		t.Error("the pictures of an animated screen do not change")
	}

	for _, name := range []string{"/still.png", "/still.jpg"} {
		r, err := http.Get(url + name)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("%s: %d %s", name, r.StatusCode, data)
		}
		if name == "/still.png" {
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil || img.Bounds().Dx() != 800 {
				t.Fatalf("%s: %v", name, err)
			}
			// The time code's blocks are pure black and white.
			r0, g0, b0, _ := img.At(2, 2).RGBA()
			if (r0 != 0 && r0 != 0xffff) || r0 != g0 || g0 != b0 {
				if p := os.Getenv("GALACTUS_SCREENCAST_TEST_DUMP"); p != "" {
					_ = os.WriteFile(p, data, 0o644)
				}
				t.Errorf("%s: pixel of the time code is %x %x %x", name, r0, g0, b0)
			}
		} else if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// TestSessionInputNeedsConsent treats a display as if it were the node's
// own session: viewers can watch, and may send input only when the option
// says so, whoever started the stream.
func TestSessionInputNeedsConsent(t *testing.T) {
	needTools(t, "sway")
	d := newDisplay(t, DisplayOptions{Width: 640, Height: 480, NoXwayland: true})
	c := startClient(t, d, "")
	dialInput := func(url string) (*websocket.Conn, int, string) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		ws, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http")+"/input", nil)
		if err != nil {
			body, _ := io.ReadAll(resp.Body)
			return nil, resp.StatusCode, string(body)
		}
		t.Cleanup(func() { ws.CloseNow() })
		return ws, resp.StatusCode, ""
	}
	for _, by := range []Origin{OriginOwner, OriginJob} {
		s, url := serve(t, Options{AllowSession: true, WaylandDisplay: d.WaylandDisplay, StartedBy: by})
		st := s.Status()
		if st.Subject != "session" || st.Input.Available || !strings.Contains(st.Input.Reason, "has not allowed") {
			t.Fatalf("started by %s: %+v", by, st.Input)
		}
		if by == OriginJob && !strings.Contains(st.Input.Reason, "agent's job") {
			t.Errorf("reason does not name the job: %s", st.Input.Reason)
		}
		if _, code, body := dialInput(url); code != http.StatusForbidden || !strings.Contains(body, "has not allowed") {
			t.Fatalf("started by %s: input answered %d %s", by, code, body)
		}
		// Watching works.
		r, err := http.Get(url + "/still.jpg")
		if err != nil || r.StatusCode != 200 {
			t.Fatalf("still: %v %v", err, r)
		}
		r.Body.Close()
	}
	// With the owner's consent on the node, also for a stream a job started.
	s, url := serve(t, Options{AllowSession: true, WaylandDisplay: d.WaylandDisplay, StartedBy: OriginJob, AllowSessionInput: true})
	if st := s.Status(); !st.Input.Available {
		t.Fatalf("with consent: %+v", st.Input)
	}
	c.mark()
	ws, code, body := dialInput(url)
	if ws == nil {
		t.Fatalf("with consent: input answered %d %s", code, body)
	}
	// The keyboard appears in the display with the first viewer; a
	// program only hears keys once it has been given the focus of it.
	c.wait(t, "keyboard focus", func(l string) bool { return l == "focus" })
	ctx := context.Background()
	for _, m := range []string{
		`{"t":"button","b":2,"down":true,"x":0.5,"y":0.5}`,
		`{"t":"button","b":2,"down":false,"x":0.5,"y":0.5}`,
		`{"t":"text","s":"Hi"}`,
		`{"t":"wheel","dx":0,"dy":250}`,
		`{"t":"key","key":"Shift","code":"ShiftLeft","down":true}`,
	} {
		if err := ws.Write(ctx, websocket.MessageText, []byte(m)); err != nil {
			t.Fatal(err)
		}
	}
	c.wait(t, "a right click in the middle", func(l string) bool { return l == "button 273 1 320 240" })
	// "H" is shift+h on a US keyboard, and nobody holds shift: it must
	// arrive as a key that gives "H" by itself.
	c.wait(t, "the letter H", func(l string) bool { return strings.HasPrefix(l, "key ") && strings.HasSuffix(l, " 1 0x48") })
	c.wait(t, "the letter i", func(l string) bool { return l == "key 23 1 0x69,0x49" })
	c.wait(t, "two notches of the wheel", func(l string) bool { return l == "axis 0 30" })
	c.wait(t, "shift pressed", func(l string) bool { return l == "key 42 1 0xffe1" })
	// The viewer disappears with shift held down: it is released for it.
	ws.CloseNow()
	c.wait(t, "shift released", func(l string) bool { return l == "key 42 0 0xffe1" })
	// A message that is not one ends the connection.
	ws, _, _ = dialInput(url)
	_ = ws.Write(ctx, websocket.MessageText, []byte(`{"t":"launch"}`))
	if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Errorf("unknown message: %v", err)
	}
}

func TestVirtualDisplayLifecycle(t *testing.T) {
	for _, kind := range []string{"sway", "xvfb"} {
		t.Run(kind, func(t *testing.T) {
			needTools(t, map[string]string{"sway": "sway", "xvfb": "Xvfb"}[kind])
			before := childProcesses(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d, err := VirtualDisplay(ctx, DisplayOptions{Kind: kind, Width: 1280, Height: 720})
			if err != nil {
				t.Fatal(err)
			}
			pgid := d.cmd.Process.Pid
			env := strings.Join(d.Env(), " ")
			t.Logf("%s: %s, %s", kind, d.Renderer, env)
			if kind == "sway" {
				if !strings.Contains(env, "WAYLAND_DISPLAY=/") || !waylandSocketExists(d.WaylandDisplay) {
					t.Fatalf("no Wayland socket: %s", env)
				}
				if _, err := exec.LookPath("Xwayland"); err == nil && d.X11Display == "" {
					t.Error("Xwayland is installed but the display has no DISPLAY")
				}
				c, err := newWlCapture(d.WaylandDisplay)
				if err != nil {
					t.Fatal(err)
				}
				if w, h := c.size(); w != 1280 || h != 720 {
					t.Errorf("output is %dx%d", w, h)
				}
				c.close()
				// X11 programs reach it through Xwayland.
				if _, err := exec.LookPath("xdotool"); err == nil && d.X11Display != "" {
					cmd := exec.Command("xdotool", "getdisplaygeometry")
					cmd.Env = d.Environ(os.Environ())
					if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "1280 720" {
						t.Errorf("X11 through Xwayland: %s %v", out, err)
					}
				}
			} else if !strings.Contains(env, "DISPLAY=:") {
				t.Fatalf("no DISPLAY: %s", env)
			}
			// What a job would be given never points at another display.
			environ := d.Environ([]string{"DISPLAY=:987", "WAYLAND_DISPLAY=wayland-1", "HOME=/h"})
			for _, kv := range environ {
				if kv == "DISPLAY=:987" || kv == "WAYLAND_DISPLAY=wayland-1" {
					t.Errorf("Environ kept %s", kv)
				}
			}
			for _, m := range d.Mounts() {
				if _, err := os.Stat(m); err != nil {
					t.Errorf("mount %s: %v", m, err)
				}
			}
			dir := d.Dir
			// Ending by context, as when the job is over.
			cancel()
			select {
			case <-d.Done():
			case <-time.After(10 * time.Second):
				t.Fatal("the display did not end with its context")
			}
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the display's processes to be gone", func() bool {
				return !groupAlive(pgid) && len(childProcesses(t)) <= len(before)
			})
			if dir != "" {
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Errorf("%s is left behind", dir)
				}
			}
			if _, err := New(Options{Display: d}); err == nil {
				t.Error("New accepts a closed display")
			}
		})
	}
}

// TestXvfbStream covers the X11 path: ffmpeg captures the display itself,
// xdotool injects.
func TestXvfbStream(t *testing.T) {
	needTools(t, "Xvfb", "ffmpeg", "xdotool")
	d := newDisplay(t, DisplayOptions{Kind: "xvfb", Width: 640, Height: 480})
	s, url := serve(t, Options{Display: d, Encoder: "software", Linger: 200 * time.Millisecond})
	st := s.Status()
	if strings.Contains(st.Error, "without the x11grab input device") {
		t.Skip(st.Error)
	}
	if st.Backend != "x11grab" || !st.H264.Available || !st.Input.Available || st.Input.Backend != "xdotool" || st.Width != 640 {
		t.Fatalf("status: %+v", st)
	}
	ws := dialVideo(t, url)
	if f := readVideo(t, ws); f.Kind != frameConfig || f.Width != 640 || f.Height != 480 {
		t.Fatalf("first message: kind %d, %dx%d", f.Kind, f.Width, f.Height)
	}
	if f := readVideo(t, ws); f.Kind != frameKey {
		t.Fatalf("second message: kind %d", f.Kind)
	}
	r, err := http.Get(url + "/still.png")
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(r.Body)
	r.Body.Close()
	if err != nil || img.Bounds().Dx() != 640 {
		t.Fatalf("still: %v", err)
	}
	ctx := context.Background()
	in, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http")+"/input", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer in.CloseNow()
	if err := in.Write(ctx, websocket.MessageText, []byte(`{"t":"move","x":0.5,"y":0.25}`)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the pointer of the X server to move", func() bool {
		cmd := exec.Command("xdotool", "getmouselocation")
		cmd.Env = d.Environ(os.Environ())
		out, _ := cmd.Output()
		return strings.HasPrefix(string(out), "x:319 y:119 ")
	})
	ws.CloseNow()
	waitFor(t, "ffmpeg to end", func() bool { return !hasChild(t, "ffmpeg") })
}

func TestMissingTools(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := VirtualDisplay(context.Background(), DisplayOptions{}); err == nil || !strings.Contains(err.Error(), "neither sway nor Xvfb is installed") {
		t.Errorf("VirtualDisplay without tools: %v", err)
	}
	if _, err := VirtualDisplay(context.Background(), DisplayOptions{Kind: "sway"}); err == nil || !strings.Contains(err.Error(), "sway is not installed") {
		t.Errorf("VirtualDisplay(sway) without sway: %v", err)
	}
	// A session that cannot be reached: the server exists and explains.
	s, url := serve(t, Options{AllowSession: true, WaylandDisplay: "/nonexistent/wayland-9"})
	st := s.Status()
	if st.Error == "" || st.H264.Available || st.MJPEG.Available || st.Input.Available {
		t.Fatalf("status: %+v", st)
	}
	for _, path := range []string{"/video", "/video.mjpeg", "/still.png", "/input"} {
		r, err := http.Get(url + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode < 400 || !strings.Contains(string(body), `"error"`) {
			t.Errorf("%s: %d %s", path, r.StatusCode, body)
		}
	}
	// The page itself still loads, to show the reason.
	r, err := http.Get(url + "/")
	if err != nil || r.StatusCode != 200 {
		t.Fatalf("page: %v", err)
	}
	r.Body.Close()
}

// TestSizeCap: a screen larger than the cap is scaled down, by the
// software encoder on the CPU and by the hardware encoder on the GPU.
func TestSizeCap(t *testing.T) {
	needTools(t, "sway", "ffmpeg")
	d := newDisplay(t, DisplayOptions{Width: 1280, Height: 960, NoXwayland: true})
	startClient(t, d, "")
	for _, enc := range []string{"software", "auto"} {
		s, url := serve(t, Options{Display: d, Encoder: enc, MaxWidth: 640, MaxHeight: 360})
		st := s.Status()
		ws := dialVideo(t, url)
		f := readVideo(t, ws)
		if f.Kind != frameConfig || f.Width != 480 || f.Height != 360 {
			t.Errorf("%s (%s): stream is %dx%d, want 480x360", enc, st.H264.Encoder, f.Width, f.Height)
		}
		if f = readVideo(t, ws); f.Kind != frameKey {
			t.Errorf("%s: no key frame", enc)
		}
		// The status keeps describing the screen, not the video.
		if st := s.Status(); st.Width != 1280 || st.Height != 960 {
			t.Errorf("status says %dx%d", st.Width, st.Height)
		}
		ws.CloseNow()
		resp, err := http.Get(url + "/video.mjpeg")
		if err != nil {
			t.Fatal(err)
		}
		_, params, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		part, err := multipart.NewReader(resp.Body, params["boundary"]).NextPart()
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := jpeg.DecodeConfig(part)
		resp.Body.Close()
		if err != nil || cfg.Width != 480 || cfg.Height != 360 {
			t.Errorf("JPEG stream is %dx%d (%v), want 480x360", cfg.Width, cfg.Height, err)
		}
	}
}

// TestDisplayDiesWithHelper: a display must not outlive the process that
// made it, even when that process is killed and gets to clean up nothing.
func TestDisplayDiesWithHelper(t *testing.T) {
	for _, kind := range []string{"sway", "xvfb"} {
		t.Run(kind, func(t *testing.T) {
			needTools(t, map[string]string{"sway": "sway", "xvfb": "Xvfb"}[kind])
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), testHelperEnv+"="+kind)
			cmd.Stderr = os.Stderr
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer cmd.Wait()
			defer cmd.Process.Kill()
			var pgid int
			var dir string
			if _, err := fmt.Fscan(out, &pgid, &dir); err != nil || pgid <= 0 {
				t.Fatalf("the helper did not report its display: %v", err)
			}
			if dir = strings.TrimPrefix(dir, "dir="); dir != "" {
				// A killed helper cannot remove it; documented as open.
				defer os.RemoveAll(dir)
			}
			if !groupAlive(pgid) {
				t.Fatal("the display is not running")
			}
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if t.Failed() {
					t.Logf("left behind: %q", groupMembers(pgid))
				}
			}()
			t.Logf("processes: %q", groupMembers(pgid))
			waitFor(t, "the display to end after its helper was killed", func() bool { return !groupAlive(pgid) })
		})
	}
}
