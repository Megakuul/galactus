package screencast

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// browser drives a headless Chromium over the DevTools protocol: enough to
// load a page, run script in it, send it input, and hear what it complains
// about.
type browser struct {
	t       *testing.T
	ws      *websocket.Conn
	session string

	mu       sync.Mutex
	next     int
	pending  map[int]chan cdpReply
	problems []string
}

type cdpReply struct {
	Result json.RawMessage
	Error  *struct{ Message string }
}

func startBrowser(t *testing.T) *browser {
	t.Helper()
	path := ""
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome-stable", "google-chrome"} {
		if p, err := exec.LookPath(name); err == nil {
			path = p
			break
		}
	}
	if path == "" {
		t.Skip("no Chromium on the PATH (run the tests inside `nix shell nixpkgs#chromium ...`)")
	}
	cmd := exec.Command(path,
		"--headless=new", "--remote-debugging-port=0", "--user-data-dir="+t.TempDir(),
		"--no-first-run", "--no-default-browser-check", "--disable-extensions", "--disable-background-networking",
		"--window-size=1280,800", "--autoplay-policy=no-user-gesture-required",
		// The tests run where there may be no GPU and no user namespaces.
		"--disable-gpu", "--no-sandbox",
		"about:blank")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { killGroup(cmd, done) })
	url := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			if _, rest, ok := strings.Cut(sc.Text(), "DevTools listening on "); ok {
				url <- strings.TrimSpace(rest)
			}
		}
	}()
	var wsURL string
	select {
	case wsURL = <-url:
	case <-time.After(30 * time.Second):
		t.Fatal("Chromium did not announce its DevTools address")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(64 << 20)
	b := &browser{t: t, ws: ws, pending: map[int]chan cdpReply{}}
	t.Cleanup(func() { ws.CloseNow() })
	go b.read()

	var target struct{ TargetID string }
	b.call("", "Target.createTarget", map[string]any{"url": "about:blank"}, &target)
	var attached struct{ SessionID string }
	b.call("", "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &attached)
	b.session = attached.SessionID
	for _, domain := range []string{"Page", "Runtime", "Log"} {
		b.call(b.session, domain+".enable", nil, nil)
	}
	// Collected in the page as well: a violation is an event there before
	// it is a console message.
	b.call(b.session, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": `window.__csp = []; document.addEventListener('securitypolicyviolation', (e) => window.__csp.push(e.violatedDirective + ' ' + e.blockedURI));`,
	}, nil)
	return b
}

func (b *browser) read() {
	for {
		_, data, err := b.ws.Read(context.Background())
		if err != nil {
			return
		}
		var msg struct {
			ID     int
			Method string
			Params json.RawMessage
			Result json.RawMessage
			Error  *struct{ Message string }
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		b.mu.Lock()
		if msg.ID != 0 {
			if ch := b.pending[msg.ID]; ch != nil {
				ch <- cdpReply{Result: msg.Result, Error: msg.Error}
				delete(b.pending, msg.ID)
			}
		}
		switch msg.Method {
		case "Log.entryAdded":
			var p struct {
				Entry struct{ Source, Level, Text, URL string }
			}
			_ = json.Unmarshal(msg.Params, &p)
			if p.Entry.Level == "error" || p.Entry.Source == "security" {
				b.problems = append(b.problems, fmt.Sprintf("%s/%s: %s %s", p.Entry.Source, p.Entry.Level, p.Entry.Text, p.Entry.URL))
			}
		case "Runtime.exceptionThrown":
			b.problems = append(b.problems, "exception: "+string(msg.Params))
		}
		b.mu.Unlock()
	}
}

func (b *browser) call(session, method string, params any, out any) {
	b.t.Helper()
	b.mu.Lock()
	b.next++
	id := b.next
	ch := make(chan cdpReply, 1)
	b.pending[id] = ch
	b.mu.Unlock()
	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if session != "" {
		msg["sessionId"] = session
	}
	data, _ := json.Marshal(msg)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := b.ws.Write(ctx, websocket.MessageText, data); err != nil {
		b.t.Fatalf("%s: %v", method, err)
	}
	select {
	case r := <-ch:
		if r.Error != nil {
			b.t.Fatalf("%s: %s", method, r.Error.Message)
		}
		if out != nil {
			if err := json.Unmarshal(r.Result, out); err != nil {
				b.t.Fatalf("%s: %v", method, err)
			}
		}
	case <-ctx.Done():
		b.t.Fatalf("%s: no reply", method)
	}
}

func (b *browser) navigate(url string) {
	b.t.Helper()
	b.call(b.session, "Page.navigate", map[string]any{"url": url}, nil)
}

// eval runs an expression in the page, awaits it if it is a promise, and
// decodes its value.
func (b *browser) eval(expr string, out any) {
	b.t.Helper()
	var res struct {
		Result           struct{ Value json.RawMessage }
		ExceptionDetails *struct {
			Text      string
			Exception struct{ Description string }
		}
	}
	b.call(b.session, "Runtime.evaluate", map[string]any{"expression": expr, "awaitPromise": true, "returnByValue": true}, &res)
	if res.ExceptionDetails != nil {
		b.t.Fatalf("script failed: %s %s\n%s", res.ExceptionDetails.Text, res.ExceptionDetails.Exception.Description, expr)
	}
	if out != nil && len(res.Result.Value) > 0 {
		if err := json.Unmarshal(res.Result.Value, out); err != nil {
			b.t.Fatalf("script result %s: %v", res.Result.Value, err)
		}
	}
}

// until polls a boolean expression.
func (b *browser) until(what, expr string) {
	b.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var ok bool
		b.eval("!!("+expr+")", &ok)
		if ok {
			return
		}
		if time.Now().After(deadline) {
			var state json.RawMessage
			b.eval("JSON.stringify(window.screencast || null)", &state)
			b.t.Fatalf("timed out waiting for %s; viewer state %s; browser problems %v", what, state, b.complaints())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// mouse sends a real mouse event to the page, as a person's mouse would.
func (b *browser) mouse(kind string, x, y float64, button string) {
	b.t.Helper()
	p := map[string]any{"type": kind, "x": x, "y": y, "button": button, "pointerType": "mouse"}
	if kind != "mouseMoved" {
		p["clickCount"] = 1
	}
	if kind == "mousePressed" && button == "left" {
		p["buttons"] = 1
	}
	b.call(b.session, "Input.dispatchMouseEvent", p, nil)
}

func (b *browser) key(kind, key, code string, vk int, text string) {
	b.t.Helper()
	p := map[string]any{"type": kind, "key": key, "code": code, "windowsVirtualKeyCode": vk}
	if text != "" && kind == "keyDown" {
		p["text"] = text
	}
	b.call(b.session, "Input.dispatchKeyEvent", p, nil)
}

// complaints are console errors, security messages, uncaught exceptions
// and Content-Security-Policy violations of the page.
func (b *browser) complaints() []string {
	var csp []string
	b.eval("window.__csp || []", &csp)
	b.mu.Lock()
	defer b.mu.Unlock()
	out := append([]string(nil), b.problems...)
	for _, v := range csp {
		out = append(out, "CSP violation: "+v)
	}
	return out
}
