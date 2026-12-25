//go:build realpush

package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// livePage is a page that subscribes the way ui/notify.js does and tells the
// test every notification that is on the screen.
const livePage = `<!doctype html><script type="module">
const say = (path, v) => fetch(path, { method: 'POST', body: JSON.stringify(v) });
const step = (s) => say('/test/step', s);
try {
  await step('page open');
  await navigator.serviceWorker.register('/sw.js', { scope: '/' });
  const reg = await navigator.serviceWorker.ready;
  await step('worker ready, permission ' + Notification.permission);
  const key = await (await fetch('/test/key')).text();
  const raw = Uint8Array.from(atob(key.replaceAll('-', '+').replaceAll('_', '/')), (c) => c.charCodeAt(0));
  // A Firefox that is still starting loses the request without an answer.
  const ask = () => reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: raw });
  const late = () => new Promise((ok) => setTimeout(ok, 8000));
  let sub;
  while (!sub) sub = await Promise.race([ask(), late()]);
  await step('subscribed at ' + new URL(sub.endpoint).host);
  await say('/test/sub', { ...sub.toJSON(), close: true });
  let last = '';
  setInterval(async () => {
    const now = (await reg.getNotifications()).map((n) => n.title + ' | ' + n.body + ' | ' + n.data.url).join('\n');
    if (now !== last) { last = now; await say('/test/shown', now); }
  }, 200);
} catch (e) { say('/test/fail', String(e)); }
</script>`

// TestRealPush sends a notification the whole real way: this server's sender,
// the push service of the browser's maker, and Galactus' service worker in a
// real Firefox. It needs the internet and a firefox on the PATH:
//
//	nix shell --inputs-from . nixpkgs#firefox -c nix develop -c \
//	  go test -tags realpush -run TestRealPush -v ./internal/api/
func TestRealPush(t *testing.T) {
	firefox, err := exec.LookPath("firefox")
	if err != nil {
		t.Skip("no firefox on the PATH")
	}
	e := newEnv(t).login()
	e.srv.push.closeDelay = 0
	// A public contact is part of the protocol; localhost is refused by some
	// push services and says nothing about anybody.
	e.srv.push.subscriber = "https://example.org"

	subs, shown, fail := make(chan string, 1), make(chan string, 16), make(chan string, 1)
	to := func(c chan string) http.HandlerFunc {
		return func(_ http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			c <- string(b)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, livePage)
	})
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		b, err := os.ReadFile(filepath.Join("..", "web", "ui", "sw.js"))
		if err != nil {
			t.Error(err)
		}
		w.Write(b)
	})
	mux.HandleFunc("GET /test/key", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, e.srv.push.keys.Public) })
	mux.HandleFunc("POST /test/sub", to(subs))
	mux.HandleFunc("POST /test/shown", to(shown))
	mux.HandleFunc("POST /test/fail", to(fail))
	mux.HandleFunc("POST /test/step", func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		t.Logf("browser: %s", b)
	})
	page := httptest.NewServer(mux)
	defer page.Close()

	profile := t.TempDir()
	prefs := `user_pref("permissions.default.desktop-notification", 1);
user_pref("dom.push.testing.ignorePermission", true);
user_pref("datareporting.policy.dataSubmissionEnabled", false);
user_pref("toolkit.telemetry.reportingpolicy.firstRun", false);
user_pref("browser.shell.checkDefaultBrowser", false);
user_pref("browser.aboutwelcome.enabled", false);
user_pref("alerts.useSystemBackend", false);
`
	if err := os.WriteFile(filepath.Join(profile, "user.js"), []byte(prefs), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(firefox, "--headless", "--no-remote", "--profile", profile, page.URL)
	cmd.Env = append(os.Environ(), "HOME="+profile)
	if testing.Verbose() {
		cmd.Stderr = os.Stderr
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()

	wait := func(c chan string, what string) string {
		t.Helper()
		select {
		case s := <-c:
			return s
		case s := <-fail:
			t.Fatalf("%s: the browser says %s", what, s)
		case <-time.After(45 * time.Second):
			t.Fatalf("%s: nothing after 45 seconds; the server's log:\n%s", what, e.logs)
		}
		return ""
	}
	wantStatus(t, e.do("POST", "/api/v1/push/subscribe", wait(subs, "subscribing")), 200)

	q := core.Question{ID: "q1", ProjectID: "p1", SessionID: "s1", Text: "Which database?"}
	start := time.Now()
	e.bus.Publish(core.TopicQuestion, q)
	if got, want := wait(shown, "a question"), `"Proj p1: Question | Which database? | /"`; got != want {
		t.Fatalf("on the screen: %s, want %s", got, want)
	}
	t.Logf("shown after %v", time.Since(start))

	q.Answered = true
	start = time.Now()
	e.bus.Publish(core.TopicQuestion, q)
	if got := wait(shown, "its answer"); got != `""` {
		t.Fatalf("still on the screen: %s", got)
	}
	t.Logf("gone after %v", time.Since(start))
}
