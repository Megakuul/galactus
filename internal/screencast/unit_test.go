package screencast

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestVideoFrameRoundTrip(t *testing.T) {
	at := time.UnixMicro(1797890740979123)
	for _, f := range []videoFrame{
		{Kind: frameConfig, Width: 1920, Height: 1080, Payload: []byte{1, 0x64, 0, 0x28}},
		{Kind: frameKey, Seq: 1, Captured: at, Width: 1920, Height: 1080, Payload: bytes.Repeat([]byte{0xab}, 70000)},
		{Kind: frameDelta, Seq: math.MaxUint32, Captured: at, Width: 65535, Height: 2, Payload: nil},
	} {
		wire := f.marshal()
		if len(wire) != frameHeaderLen+len(f.Payload) {
			t.Fatalf("kind %d: %d bytes on the wire", f.Kind, len(wire))
		}
		got, err := unmarshalVideoFrame(wire)
		if err != nil {
			t.Fatal(err)
		}
		if got.Kind != f.Kind || got.Seq != f.Seq || !got.Captured.Equal(f.Captured) || got.Width != f.Width || got.Height != f.Height || !bytes.Equal(got.Payload, f.Payload) {
			t.Errorf("kind %d: got %+v", f.Kind, got)
		}
	}
	// The layout is what viewer.js reads; pin it.
	wire := videoFrame{Kind: frameKey, Seq: 0x01020304, Captured: time.UnixMicro(0x0a0b0c0d0e0f), Width: 0x0780, Height: 0x0438, Payload: []byte{9}}.marshal()
	want := []byte{2, 1, 0, 0, 1, 2, 3, 4, 0, 0, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x07, 0x80, 0x04, 0x38, 9}
	if !bytes.Equal(wire, want) {
		t.Errorf("wire layout changed:\n got %v\nwant %v", wire, want)
	}
	for name, bad := range map[string][]byte{
		"short":   wire[:frameHeaderLen-1],
		"version": append([]byte{2, 9}, wire[2:]...),
		"kind":    append([]byte{0}, wire[1:]...),
		"kind 4":  append([]byte{4}, wire[1:]...),
	} {
		if _, err := unmarshalVideoFrame(bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// flvTag builds one FLV tag preceded by the previous tag's size field.
func flvTag(kind byte, body []byte) []byte {
	b := []byte{0, 0, 0, 0, kind, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body)), 0, 0, 0, 0, 0, 0, 0}
	return append(b, body...)
}

func TestFLVReader(t *testing.T) {
	meta := []byte{2, 0, 10}
	meta = append(meta, "onMetaData"...)
	meta = append(meta, 8, 0, 0, 0, 2)
	for _, kv := range []struct {
		k string
		v float64
	}{{"width", 1920}, {"height", 1080}} {
		meta = append(meta, 0, byte(len(kv.k)))
		meta = append(meta, kv.k...)
		meta = append(meta, 0)
		meta = binary.BigEndian.AppendUint64(meta, math.Float64bits(kv.v))
	}
	avcC := []byte{1, 0x64, 0x00, 0x28, 0xff, 0xe1, 0, 2, 0x67, 0x64}
	key := bytes.Repeat([]byte{0x65}, 300000) // larger than the reader's buffer
	delta := []byte{0, 0, 0, 1, 0x41}
	var stream []byte
	stream = append(stream, 'F', 'L', 'V', 1, 1, 0, 0, 0, 9)
	stream = append(stream, flvTag(18, meta)...)
	stream = append(stream, flvTag(8, []byte{0xaf, 1, 2})...) // audio: skipped
	stream = append(stream, flvTag(9, append([]byte{0x17, 0, 0, 0, 0}, avcC...))...)
	stream = append(stream, flvTag(9, append([]byte{0x17, 1, 0, 0, 0}, key...))...)
	stream = append(stream, flvTag(9, append([]byte{0x27, 1, 0, 0, 0}, delta...))...)
	stream = append(stream, flvTag(9, []byte{0x17, 2, 0, 0, 0})...) // end of sequence: skipped
	// Fed a few bytes at a time, as a pipe may.
	r := newFLVReader(iotest(stream, 7))
	u, err := r.next()
	if err != nil || u.Width != 1920 || u.Height != 1080 {
		t.Fatalf("metadata: %+v %v", u, err)
	}
	u, err = r.next()
	if err != nil || !bytes.Equal(u.Config, avcC) {
		t.Fatalf("configuration: %v %v", u.Config, err)
	}
	if got := avcCodecString(u.Config); got != "avc1.640028" {
		t.Errorf("codec string %q", got)
	}
	u, err = r.next()
	if err != nil || !u.Key || !bytes.Equal(u.Frame, key) {
		t.Fatalf("key frame: key %v, %d bytes, %v", u.Key, len(u.Frame), err)
	}
	u, err = r.next()
	if err != nil || u.Key || !bytes.Equal(u.Frame, delta) {
		t.Fatalf("delta frame: %+v %v", u, err)
	}
	if _, err = r.next(); err != io.EOF {
		t.Fatalf("at the end: %v", err)
	}
	if _, err := newFLVReader(strings.NewReader("not an FLV stream at all")).next(); err == nil {
		t.Error("garbage accepted")
	}
	// A tag cut short is an error, not a frame.
	if _, err := newFLVReader(bytes.NewReader(stream[:len(stream)-30])).next(); err != nil {
		t.Fatal(err)
	}
	cut := newFLVReader(bytes.NewReader(stream[:9+15+len(meta)+15+3+15+5+len(avcC)-2]))
	cut.next()
	if u, err := cut.next(); err == nil {
		t.Errorf("truncated tag gave %+v", u)
	}
}

// iotest returns a reader that hands out at most n bytes per Read.
func iotest(b []byte, n int) io.Reader { return &slowReader{b: b, n: n} }

type slowReader struct {
	b []byte
	n int
}

func (s *slowReader) Read(p []byte) (int, error) {
	if len(s.b) == 0 {
		return 0, io.EOF
	}
	n := min(s.n, len(p), len(s.b))
	copy(p, s.b[:n])
	s.b = s.b[n:]
	return n, nil
}

func TestJPEGSplitter(t *testing.T) {
	var imgs [][]byte
	for i := range 3 {
		img := image.NewRGBA(image.Rect(0, 0, 64+i*100, 48))
		for p := range img.Pix {
			img.Pix[p] = byte(p * (i + 3)) // noise: many 0xFF bytes in the data
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, nil); err != nil {
			t.Fatal(err)
		}
		imgs = append(imgs, buf.Bytes())
	}
	stream := append([]byte("junk"), imgs[0]...)
	stream = append(stream, imgs[1]...)
	stream = append(stream, 0xff, 0xff) // fill bytes between images
	stream = append(stream, imgs[2]...)
	s := newJPEGSplitter(iotest(stream, 5))
	for i, want := range imgs {
		got, err := s.next()
		if err != nil {
			t.Fatalf("image %d: %v", i, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("image %d: %d bytes, want %d", i, len(got), len(want))
		}
	}
	if _, err := s.next(); err != io.EOF {
		t.Fatalf("at the end: %v", err)
	}
}

func TestFit(t *testing.T) {
	o := Options{}.withDefaults()
	for _, c := range [][4]int{
		{1920, 1080, 1920, 1080},
		{3840, 2160, 1920, 1080},
		{2560, 1440, 1920, 1080},
		{1280, 720, 1280, 720},
		{1081, 1921, 606, 1080}, // portrait, and odd numbers
		{3440, 1440, 1920, 802},
		{801, 601, 800, 600},
		{0, 0, 0, 0},
	} {
		if w, h := o.fit(c[0], c[1]); w != c[2] || h != c[3] {
			t.Errorf("fit(%d, %d) = %d, %d; want %d, %d", c[0], c[1], w, h, c[2], c[3])
		}
	}
	if o.FPS != 30 || o.MJPEGFPS != 10 || o.gop() != 60 || o.StartedBy != OriginOwner {
		t.Errorf("defaults: %+v", o)
	}
	if o := (Options{FPS: 500, MJPEGFPS: 90}).withDefaults(); o.FPS != 60 || o.MJPEGFPS != 60 {
		t.Errorf("caps: fps %d, mjpeg %d", o.FPS, o.MJPEGFPS)
	}
}

func TestSessionInputRefusal(t *testing.T) {
	d := &Display{}
	cases := []struct {
		o     Options
		allow bool
	}{
		{Options{}, false},
		{Options{StartedBy: OriginOwner}, false},
		{Options{StartedBy: OriginJob}, false},
		{Options{AllowSessionInput: true}, true},
		{Options{AllowSessionInput: true, StartedBy: OriginJob}, true},
		{Options{Display: d}, true},
		{Options{Display: d, StartedBy: OriginJob}, true},
	}
	for _, c := range cases {
		reason := sessionInputRefusal(c.o)
		if (reason == "") != c.allow {
			t.Errorf("%+v: reason %q, want allowed=%v", c.o, reason, c.allow)
		}
	}
	if _, err := New(Options{StartedBy: "someone"}); err == nil {
		t.Error("unknown origin accepted")
	}
}

type fakeInjector struct{ log []string }

func (f *fakeInjector) add(format string, args ...any) {
	b, _ := json.Marshal(args)
	f.log = append(f.log, format+string(b))
}
func (f *fakeInjector) move(x, y float64)       { f.add("move", x, y) }
func (f *fakeInjector) button(b int, down bool) { f.add("button", b, down) }
func (f *fakeInjector) wheel(dx, dy float64)    { f.add("wheel", dx, dy) }
func (f *fakeInjector) key(sym uint32, phys string, down bool) {
	f.add("key", sym, phys, down)
}
func (f *fakeInjector) text(s string) { f.add("text", s) }
func (f *fakeInjector) releaseAll()   { f.add("releaseAll") }
func (f *fakeInjector) err() error    { return nil }
func (f *fakeInjector) close()        {}

func TestApplyInput(t *testing.T) {
	in := &fakeInjector{}
	ok := []string{
		`{"t":"move","x":0.5,"y":0.25}`,
		`{"t":"button","b":2,"down":true,"x":1,"y":0}`,
		`{"t":"button","b":0,"down":false}`,
		`{"t":"wheel","dx":0,"dy":-120}`,
		`{"t":"key","key":"Enter","code":"Enter","down":true}`,
		`{"t":"key","key":"Control","code":"ControlRight","down":true}`,
		`{"t":"key","key":"é","code":"Digit2","down":true}`,
		`{"t":"key","key":"€","code":"KeyE","down":false}`,
		`{"t":"key","key":"Dead","code":"BracketLeft","down":true}`,
		`{"t":"key","key":"CapsLock","code":"CapsLock","down":true}`,
		`{"t":"key","key":"AltGraph","code":"AltRight","down":true}`,
		`{"t":"text","s":"hé\n"}`,
	}
	for _, m := range ok {
		if reply, err := applyInput(in, []byte(m)); err != nil || reply != nil {
			t.Errorf("%s: %s %v", m, reply, err)
		}
	}
	want := []string{
		`move[0.5,0.25]`, `move[1,0]`, `button[2,true]`, `button[0,false]`, `wheel[0,-120]`,
		`key[65293,"Enter",true]`, `key[65508,"ControlRight",true]`, `key[233,"Digit2",true]`, `key[16785580,"KeyE",false]`,
		`text["hé\n"]`,
	}
	if strings.Join(in.log, " ") != strings.Join(want, " ") {
		t.Errorf("injected:\n got %v\nwant %v", in.log, want)
	}
	reply, err := applyInput(in, []byte(`{"t":"ping","n":7}`))
	if err != nil || string(reply) != `{"t":"pong","n":7}` {
		t.Errorf("ping: %s %v", reply, err)
	}
	for _, m := range []string{
		`{"t":"move"}`, `{"t":"move","x":0.5}`, `{"t":"button","b":7,"down":true}`, `{"t":"exec","s":"rm"}`,
		`{"t":"wheel","dy":1e9}`, `not json`, `{"t":"text","s":"` + strings.Repeat("x", maxInputText+1) + `"}`,
	} {
		if _, err := applyInput(in, []byte(m)); err == nil {
			t.Errorf("%.40s: accepted", m)
		}
	}
}

func TestKeyTable(t *testing.T) {
	k := newKeyTable()
	check := func(sym uint32, shift bool, wantCode uint32, wantChanged bool) {
		t.Helper()
		code, changed := k.resolve(sym, shift)
		if code != wantCode || changed != wantChanged {
			t.Errorf("resolve(%#x, shift=%v) = %d, %v; want %d, %v", sym, shift, code, changed, wantCode, wantChanged)
		}
	}
	check('a', false, 30, false)
	check('A', true, 30, false)   // the user holds shift: the real key
	check('A', false, 130, true)  // nobody holds shift: a key that is "A" by itself
	check('A', false, 130, false) // which is remembered
	check('#', true, 4, false)    // shift+3 on a US keyboard
	check('#', false, 131, true)  // unshifted on a German one
	check(0xff0d, true, 28, false)
	check(0xff0d, false, 28, false)
	check(runeKeysym('ä'), false, 132, true)
	check(runeKeysym('€'), false, 133, true)
	check(symShiftR, false, 54, false)
	km := k.keymap()
	for _, want := range []string{
		"<K30> = 38;", "key <K30> { [ 0x61, 0x41 ] };", "key <K130> { [ 0x41 ] };", "key <K132> { [ 0xe4 ] };",
		"key <K133> { [ 0x10020ac ] };", "modifier_map Shift { <K42>, <K54> };", "maximum = 255;",
	} {
		if !strings.Contains(km, want) {
			t.Errorf("keymap lacks %q", want)
		}
	}
	// More symbols than spare keys: the oldest are replaced, but never one
	// that is held down.
	k.held[130] = 1
	for i := range spareCount * 2 {
		if code, _ := k.resolve(runeKeysym(rune(0x4e00+i)), false); code == 130 || code < spareFirst || code >= spareFirst+spareCount {
			t.Fatalf("symbol %d got key %d", i, code)
		}
	}
	check('A', false, 130, false)
	if code, _ := k.resolve(runeKeysym(0x4e00+spareCount*2-1), false); code < spareFirst {
		t.Error("a recent symbol lost its key")
	}
	if strings.Count(k.keymap(), "key <K") != len(usKeys)+spareCount {
		t.Errorf("keymap has %d keys", strings.Count(k.keymap(), "key <K"))
	}
}

func TestKeysymFor(t *testing.T) {
	for _, c := range []struct {
		key, code string
		sym       uint32
		ok        bool
	}{
		{"a", "KeyA", 'a', true}, {" ", "Space", ' ', true}, {"Enter", "NumpadEnter", 0xff0d, true},
		{"Shift", "ShiftLeft", symShiftL, true}, {"Shift", "ShiftRight", symShiftR, true},
		{"Meta", "MetaLeft", symSuperL, true}, {"F12", "F12", 0xffc9, true}, {"ü", "BracketLeft", 0xfc, true},
		{"ж", "Semicolon", 0x01000436, true}, {"😀", "", 0x0101f600, true},
		{"Dead", "Equal", 0, false}, {"Unidentified", "", 0, false}, {"AltGraph", "AltRight", 0, false},
		{"NumLock", "NumLock", 0, false}, {"", "", 0, false},
	} {
		sym, ok := keysymFor(c.key, c.code)
		if sym != c.sym || ok != c.ok {
			t.Errorf("keysymFor(%q, %q) = %#x, %v; want %#x, %v", c.key, c.code, sym, ok, c.sym, c.ok)
		}
	}
}

func TestConvert(t *testing.T) {
	// 4x2 pixels with a row padding of 4 bytes, in both byte orders.
	px := func(r, g, b byte, bgr bool) []byte {
		if bgr {
			return []byte{b, g, r, 0}
		}
		return []byte{r, g, b, 0}
	}
	colors := [][3]byte{{255, 0, 0}, {0, 255, 0}, {0, 0, 255}, {255, 255, 255}, {0, 0, 0}, {128, 128, 128}, {255, 255, 0}, {10, 200, 90}}
	for _, format := range []string{"bgr0", "rgba"} {
		f := rawFrame{width: 4, height: 2, stride: 20, pixFmt: format, data: make([]byte, 40)}
		for i, c := range colors {
			copy(f.data[(i/4)*20+(i%4)*4:], px(c[0], c[1], c[2], format == "bgr0"))
		}
		img := toRGBA(f)
		for i, c := range colors {
			if got := img.RGBAAt(i%4, i/4); got != (color.RGBA{c[0], c[1], c[2], 255}) {
				t.Errorf("%s: pixel %d is %v, want %v", format, i, got, c)
			}
		}
		var y image.YCbCr
		toYCbCr(f, 4, 2, &y)
		for i, c := range colors {
			wy, _, _ := color.RGBToYCbCr(c[0], c[1], c[2])
			if got := y.Y[i]; int(got)-int(wy) > 1 || int(wy)-int(got) > 1 {
				t.Errorf("%s: luma of pixel %d is %d, want %d", format, i, got, wy)
			}
		}
		_, wcb, wcr := color.RGBToYCbCr(255, 0, 0)
		if y.Cb[0] != wcb || y.Cr[0] != wcr {
			t.Errorf("%s: chroma of red is %d %d, want %d %d", format, y.Cb[0], y.Cr[0], wcb, wcr)
		}
		// Scaled down by picking pixels.
		toYCbCr(f, 2, 2, &y)
		if y.Rect.Dx() != 2 || len(y.Y) != 4 || len(y.Cb) != 1 {
			t.Errorf("%s: scaled to %v", format, y.Rect)
		}
	}
	data := []byte{1, 1, 2, 2, 3, 3}
	flipRows(data, 2, 3)
	if !bytes.Equal(data, []byte{3, 3, 2, 2, 1, 1}) {
		t.Errorf("flipRows: %v", data)
	}
}

// A server for a screen that does not exist still serves the page, with
// its security headers, and says in the status what is wrong.
func TestHandlerWithoutScreen(t *testing.T) {
	s := &Server{opts: Options{}.withDefaults(), src: &source{name: "none", err: io.ErrUnexpectedEOF}}
	s.ctx, s.cancel = t.Context(), func() {}
	s.hub = newHub(s.ctx, s.opts, s.src, nil, "no screen")
	s.inputReason = "no screen"
	h := s.Handler()
	get := func(path, host string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for path, typ := range map[string]string{
		"/": "text/html", "/viewer.js": "text/javascript", "/viewer.css": "text/css", "/favicon.svg": "image/svg+xml", "/status": "application/json",
	} {
		w := get(path, "localhost:4000")
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), typ) {
			t.Errorf("%s: %d %s", path, w.Code, w.Header().Get("Content-Type"))
		}
		csp := w.Header().Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "script-src 'self'", "frame-ancestors 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: policy %q lacks %s", path, csp, want)
			}
		}
		if strings.Contains(csp, "unsafe") || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: headers %v", path, w.Header())
		}
	}
	// The page has nothing inline and nothing from elsewhere.
	page := get("/", "127.0.0.1:1").Body.String()
	for _, bad := range []string{"<style", "style=", "onclick", "http://", "https://", "javascript:"} {
		if strings.Contains(page, bad) {
			t.Errorf("the page contains %q", bad)
		}
	}
	if !strings.Contains(page, `<script src="viewer.js">`) {
		t.Error("the page does not load its script")
	}
	var st Status
	if err := json.Unmarshal(get("/status", "[::1]:80").Body.Bytes(), &st); err != nil || st.Error == "" || st.MJPEG.Available || st.Input.Available {
		t.Errorf("status: %+v %v", st, err)
	}
	// Only localhost is answered (DNS rebinding).
	for _, host := range []string{"evil.example", "evil.example:8080", "192.168.1.5:8080", "localhost.evil.example"} {
		if w := get("/status", host); w.Code != http.StatusForbidden {
			t.Errorf("Host %s: %d", host, w.Code)
		}
	}
	for _, path := range []string{"/video", "/video.mjpeg", "/still.png", "/input"} {
		if w := get(path, "localhost"); w.Code < 400 || !strings.Contains(w.Body.String(), `"error"`) {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if w := get("/nothing", "localhost"); w.Code != 404 {
		t.Errorf("unknown path: %d", w.Code)
	}
}

// Without the owner's consent nothing of the node's own session is shown,
// and nothing is even looked for.
func TestSessionNeedsConsentToView(t *testing.T) {
	t.Setenv("WAYLAND_DISPLAY", "/nonexistent/wayland-0")
	t.Setenv("DISPLAY", ":987")
	for _, o := range []Options{{}, {StartedBy: OriginJob}, {AllowSessionInput: true}} {
		s, err := New(o)
		if err != nil {
			t.Fatal(err)
		}
		st := s.Status()
		if st.Error != sessionRefused || st.Subject != "session" || st.H264.Available || st.MJPEG.Available || st.Input.Available {
			t.Errorf("%+v: status %+v", o, st)
		}
		if _, err := s.Still(t.Context()); err == nil || err.Error() != sessionRefused {
			t.Errorf("%+v: still: %v", o, err)
		}
		s.Close()
	}
}

// Dial reaches the handler without a listener, the way the helper's tunnel
// does.
func TestDial(t *testing.T) {
	s, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return s.Dial() },
	}}
	defer client.CloseIdleConnections()
	for range 3 {
		resp, err := client.Get("http://localhost:4000/status")
		if err != nil {
			t.Fatal(err)
		}
		var st Status
		err = json.NewDecoder(resp.Body).Decode(&st)
		resp.Body.Close()
		if err != nil || st.Error != sessionRefused {
			t.Fatalf("status over Dial: %+v %v", st, err)
		}
	}
	resp, err := client.Get("http://localhost:4000/")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("page over Dial: %v", err)
	}
	resp.Body.Close()
	s.Close()
	if _, err := s.Dial(); err == nil {
		t.Error("Dial works after Close")
	}
	// Close without a Dial before it, then Dial.
	s2, _ := New(Options{})
	s2.Close()
	if _, err := s2.Dial(); err == nil {
		t.Error("Dial works on a closed server")
	}
}
