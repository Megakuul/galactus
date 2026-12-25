package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	_ "image/png"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// TestScreen: a program with a window runs on a machine, and the user watches
// and operates it through everything there is between their browser and it.
// Needs sway and foot (a terminal): nix shell nixpkgs#sway nixpkgs#foot
// nixpkgs#ffmpeg-headless. With GALACTUS_E2E_SHOTS=DIR and Chromium the
// viewer is also opened in a browser, and its pictures are kept.
func TestScreen(t *testing.T) {
	for _, tool := range []string{"sway", "foot"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	s := newStack(t, Opts{Preview: true, Sandbox: haveBwrap})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Desktop"})
	h := s.startHelper(c, "bench")
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)

	typed := filepath.Join(t.TempDir(), "typed")
	shot := filepath.Join(t.TempDir(), "shot.png")
	out := c.agentSh(se.ID, fmt.Sprintf(`
JOB=$(galactus run --display --detach --no-nix -- foot --fullscreen sh -c 'echo Type here:; while read line; do echo "$line" >> %s; echo "You typed: $line"; done')
echo run_rc=$?
echo job=$JOB
i=0; until galactus jobs | grep "$JOB" | grep -q running; do i=$((i+1)); [ $i -gt 200 ] && break; sleep 0.1; done
sleep 2
galactus screenshot --job $JOB -o %s; echo shot_rc=$?
URL=$(galactus screen); echo screen_rc=$?
echo "url=$URL"
galactus screen --node bench; echo own_rc=$?
`, typed, shot))
	job, purl := field(out, "job"), field(out, "url")
	if field(out, "run_rc") != "0" || field(out, "shot_rc") != "0" || field(out, "screen_rc") != "0" || purl == "" {
		t.Fatalf("a program with a window, from the session: %s", out)
	}
	// Nobody allowed the machine's own screen.
	if field(out, "own_rc") != "126" || !strings.Contains(out, "--live-screen=view") {
		t.Errorf("the machine's own screen without its owner's word: %s", out)
	}
	if s.cfg.PreviewDomain == "" {
		t.Fatal("no preview domain")
	}
	if f, err := os.Open(shot); err != nil {
		t.Errorf("screenshot: %v", err)
	} else {
		img, _, err := image.Decode(f)
		f.Close()
		if err != nil || img.Bounds().Dx() != 1920 {
			t.Errorf("screenshot: %v %v", img, err)
		}
	}

	purl = strings.TrimSuffix(purl, "/")
	u, _ := url.Parse(purl)
	id := strings.TrimSuffix(u.Host, "."+s.cfg.PreviewDomain)
	enter := func() string {
		res, _ := c.navigate(s.origin+"/api/v1/previews/"+id+"/open", "same-origin", nil)
		return res.Header.Get("Location")
	}
	if res, _ := s.newClient().fetch(purl+"/still.png", nil); res.StatusCode != 401 {
		t.Fatalf("a stranger sees the screen: %d", res.StatusCode)
	}
	res, _ := c.navigate(enter(), "cross-site", nil)
	var cookie string
	for _, ck := range res.Cookies() {
		if strings.Contains(ck.Name, "galactus_preview") {
			cookie = ck.Name + "=" + ck.Value
		}
	}
	if res, body := c.navigate(purl+"/", "none", nil); res.StatusCode != 200 || !strings.Contains(body, "viewer.js") {
		t.Fatalf("the viewer: %d %s", res.StatusCode, clip(body, 300))
	}
	_, body := c.fetch(purl+"/status", nil)
	var st struct {
		Width, Height int
		Error         string
		Input         struct{ Available bool }
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil || st.Error != "" || !st.Input.Available {
		t.Fatalf("status: %s", body)
	}
	t.Logf("status: %s", body)

	// Type, as the page does it.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(purl, "http")+"/input", &websocket.DialOptions{
		HTTPClient: c.hc, HTTPHeader: http.Header{"Cookie": {cookie}, "Origin": {purl}}})
	if err != nil {
		t.Fatalf("input: %v", err)
	}
	defer ws.CloseNow()
	for _, m := range []string{`{"t":"button","b":0,"down":true,"x":0.5,"y":0.5}`, `{"t":"button","b":0,"down":false,"x":0.5,"y":0.5}`,
		`{"t":"text","s":"hello from afar"}`, `{"t":"key","key":"Enter","code":"Enter","down":true}`, `{"t":"key","key":"Enter","code":"Enter","down":false}`} {
		if err := ws.Write(ctx, websocket.MessageText, []byte(m)); err != nil {
			t.Fatal(err)
		}
	}
	c.await("the program to get what was typed", 15*time.Second, func() (bool, string) {
		b, _ := os.ReadFile(typed)
		return string(b) == "hello from afar\n", string(b)
	})

	if dir := os.Getenv("GALACTUS_E2E_SHOTS"); dir != "" {
		want := "hello from afar\n"
		for _, v := range []struct {
			name, size, types string
		}{{"desktop", "1280,800", "desktop"}, {"phone", "500,900", "phone"}} {
			b := openPage(t, ctx, enter(), purl, v.size)
			b.until("a picture and the keyboard", "window.screencast && screencast.frames > 0 && screencast.inputOpen")
			for _, r := range v.types + "\r" {
				key, text := string(r), string(r)
				if r == '\r' {
					key = "Enter"
				}
				b.call("Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": key, "text": text}, nil)
				b.call("Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": key}, nil)
			}
			want += v.types + "\n"
			c.await("what was typed in the browser", 15*time.Second, func() (bool, string) {
				b, _ := os.ReadFile(typed)
				return string(b) == want, string(b)
			})
			time.Sleep(500 * time.Millisecond) // its echo on the picture
			var pic struct{ Data []byte }
			b.call("Page.captureScreenshot", map[string]any{"format": "png"}, &pic)
			if err := os.WriteFile(filepath.Join(dir, "screen-"+v.name+".png"), pic.Data, 0o644); err != nil {
				t.Error(err)
			}
		}
	}

	// The machine's own screen from the console: the viewer opens and says
	// how it is allowed, and shows nothing.
	var own core.Preview
	c.call("POST", "/previews", map[string]any{"node_id": h.NodeID, "port": proto.ScreenPort}, &own)
	res, _ = c.navigate(s.origin+"/api/v1/previews/"+own.ID+"/open", "same-origin", nil)
	c.navigate(res.Header.Get("Location"), "cross-site", nil)
	if _, body := c.fetch(strings.TrimSuffix(own.URL, "/")+"/status", nil); !strings.Contains(body, "--live-screen=view") {
		t.Errorf("own screen, not allowed: %s", body)
	}
	if res, _ := c.fetch(strings.TrimSuffix(own.URL, "/")+"/still.png", nil); res.StatusCode == 200 {
		t.Error("the machine's own screen was shown without its owner's word")
	}

	// The display ends with its job, and nothing of it is left.
	out = c.agentSh(se.ID, "galactus cancel "+job+"; i=0; while galactus jobs | grep "+job+" | grep -q running; do i=$((i+1)); [ $i -gt 100 ] && break; sleep 0.1; done; galactus screen --job "+job+"; echo rc=$?")
	if field(out, "rc") == "0" {
		t.Errorf("a screen of an ended job: %s", out)
	}
	c.await("the display to end", 15*time.Second, func() (bool, string) {
		for _, p := range suiteProcesses() {
			if strings.Contains(p.cmdline, "sway") {
				return false, p.String()
			}
		}
		return true, ""
	})
}

// page is a headless Chromium with one page, driven over DevTools.
type page struct {
	t   *testing.T
	ctx context.Context
	ws  *websocket.Conn
	n   int
}

func openPage(t *testing.T, ctx context.Context, open, origin, size string) *page {
	t.Helper()
	port, profile := freePort(t), t.TempDir()
	cmd := exec.CommandContext(ctx, "chromium", "--headless=new", "--no-sandbox", "--disable-gpu", "--no-first-run", "--user-data-dir="+profile,
		"--host-resolver-rules=MAP *.preview.test 127.0.0.1", "--unsafely-treat-insecure-origin-as-secure="+origin,
		"--window-size="+size, fmt.Sprintf("--remote-debugging-port=%d", port), open)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Its other processes write to the profile until they end too.
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		cmd.Wait()
		for i := 0; i < 50 && os.RemoveAll(profile) != nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	})
	for ctx.Err() == nil {
		time.Sleep(100 * time.Millisecond)
		res, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json/list", port))
		if err != nil {
			continue
		}
		var targets []struct{ Type, WebSocketDebuggerURL string }
		json.NewDecoder(res.Body).Decode(&targets)
		res.Body.Close()
		for _, x := range targets {
			if x.Type != "page" {
				continue
			}
			ws, _, err := websocket.Dial(ctx, x.WebSocketDebuggerURL, nil)
			if err != nil {
				t.Fatal(err)
			}
			ws.SetReadLimit(64 << 20)
			t.Cleanup(func() { ws.CloseNow() })
			return &page{t: t, ctx: ctx, ws: ws}
		}
	}
	t.Fatal("no page in Chromium")
	return nil
}

func (p *page) call(method string, params, out any) {
	p.t.Helper()
	p.n++
	b, _ := json.Marshal(map[string]any{"id": p.n, "method": method, "params": params})
	if err := p.ws.Write(p.ctx, websocket.MessageText, b); err != nil {
		p.t.Fatal(err)
	}
	for {
		_, b, err := p.ws.Read(p.ctx)
		if err != nil {
			p.t.Fatalf("%s: %v", method, err)
		}
		var m struct {
			ID     int
			Result json.RawMessage
			Error  *struct{ Message string }
		}
		if json.Unmarshal(b, &m) != nil || m.ID != p.n {
			continue
		}
		if m.Error != nil {
			p.t.Fatalf("%s: %s", method, m.Error.Message)
		}
		if out != nil {
			if err := json.Unmarshal(m.Result, out); err != nil {
				p.t.Fatal(err)
			}
		}
		return
	}
}

func (p *page) until(what, js string) {
	p.t.Helper()
	eval := func(js string) any {
		var r struct{ Result struct{ Value any } }
		p.call("Runtime.evaluate", map[string]any{"expression": js, "returnByValue": true}, &r)
		return r.Result.Value
	}
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if eval(js) == true {
			return
		}
	}
	p.t.Fatalf("no %s: %v", what, eval("location.href + ' ' + JSON.stringify(window.screencast) + ' ' + document.body.innerText"))
}
