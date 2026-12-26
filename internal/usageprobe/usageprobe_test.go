package usageprobe

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Where the files in testdata come from (docs/spikes/subscription-usage.md
// has the details):
//
//   - claude/usage_*.jsonl and .txt, except usage_report_documented.jsonl:
//     output of the real Claude Code 2.1.347 for `-p /usage`, run with a
//     made-up login against a stand-in for api.anthropic.com. The CLI's
//     wording and JSON are real; the numbers are the stand-in's.
//   - claude/usage_report_documented.jsonl: written by hand after the
//     SDKUsageReport type in the Agent SDK reference. The stand-in could not
//     make the CLI fill `limits`, so this shape was never seen.
//   - codex/appserver_*.jsonl except the docs example, and the rollout file
//     under codex/home: output of the real Codex CLI 0.177.4 against a
//     stand-in for the ChatGPT backend.
//   - codex/appserver_docs_example.jsonl: the example on the app-server
//     documentation page.
//   - antigravity/statusline_quota_documented.json: the quota example of the
//     status line documentation.
//   - antigravity/usage_pro.json and usage_free.json: `agy usage --json` of
//     the real agy 1.6.2 on 2026-12-25, on a Google AI Pro and a free account.
//   - antigravity/not_signed_in.stderr: the real agy 1.5.29, signed out.

var testNow = time.Date(2026, 12, 21, 21, 50, 0, 0, time.UTC)

func fixedNow() time.Time { return testNow }

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type call struct {
	argv  []string
	env   map[string]string
	stdin []byte
}

type fakeRunner struct {
	stdout, stderr []byte
	code           int
	err            error
	calls          []call
}

func (f *fakeRunner) Run(_ context.Context, argv []string, env map[string]string, stdin []byte) ([]byte, []byte, int, error) {
	f.calls = append(f.calls, call{argv, env, stdin})
	return f.stdout, f.stderr, f.code, f.err
}

func utc(y int, m time.Month, d, h, min int) time.Time {
	return time.Date(y, m, d, h, min, 0, 0, time.UTC)
}

func checkUsage(t *testing.T, got core.Usage, window, weekly float64, windowResets, weeklyResets time.Time) {
	t.Helper()
	if got.WindowPercent != window || got.WeeklyPercent != weekly {
		t.Errorf("percent: got window %v weekly %v, want %v and %v", got.WindowPercent, got.WeeklyPercent, window, weekly)
	}
	if !got.WindowResets.Equal(windowResets) {
		t.Errorf("window resets: got %v, want %v", got.WindowResets, windowResets)
	}
	if !got.WeeklyResets.Equal(weeklyResets) {
		t.Errorf("weekly resets: got %v, want %v", got.WeeklyResets, weeklyResets)
	}
	if !got.LimitedUntil.IsZero() || got.ActiveSessions != 0 {
		t.Errorf("fields no probe knows are set: %+v", got)
	}
}

func TestFor(t *testing.T) {
	for _, k := range []core.AgentKind{core.AgentClaude, core.AgentCodex, core.AgentAntigravity, core.AgentGemini} {
		if p, ok := For(k); !ok || p == nil {
			t.Errorf("For(%s): no prober", k)
		}
	}
	if _, ok := For("nope"); ok {
		t.Error("For(nope): want ok false")
	}
	p, _ := For(core.AgentGemini)
	if _, err := p.Probe(context.Background(), core.Account{}, &fakeRunner{}); !errors.Is(err, ErrNotAvailable) {
		t.Errorf("gemini: got %v, want ErrNotAvailable", err)
	}
	for _, k := range []core.AgentKind{core.AgentClaude, core.AgentAntigravity} {
		p, _ := For(k)
		if _, err := p.Probe(context.Background(), core.Account{}, nil); !errors.Is(err, ErrNotAvailable) {
			t.Errorf("%s without a runner: got %v, want ErrNotAvailable", k, err)
		}
	}
}

func TestParseClaudeUsage(t *testing.T) {
	tests := []struct {
		file           string
		window, weekly float64
		windowResets   time.Time
		weeklyResets   time.Time
		wantErr        error
	}{
		{file: "claude/usage_text.jsonl", window: 37, weekly: 42, windowResets: utc(2026, 12, 22, 3, 0), weeklyResets: utc(2026, 12, 25, 9, 0)},
		{file: "claude/usage_limit_reached.jsonl", window: 100, weekly: 42, windowResets: utc(2026, 12, 21, 23, 27), weeklyResets: utc(2026, 12, 25, 9, 30)},
		{file: "claude/usage_limit_reached.txt", window: 100, weekly: 42, windowResets: utc(2026, 12, 21, 23, 27), weeklyResets: utc(2026, 12, 25, 9, 30)},
		// The weekly limit of a model stays apart from the general one
		// (TestLimitsOfModels); a kind nobody knows is left alone.
		{file: "claude/usage_report_documented.jsonl", window: 23.5, weekly: 41.2, windowResets: utc(2026, 12, 22, 2, 10), weeklyResets: utc(2026, 12, 25, 9, 0)},
		{file: "claude/usage_no_rows.jsonl", wantErr: ErrNoData},
		{file: "claude/usage_endpoint_failed.jsonl", wantErr: ErrNoData},
		{file: "claude/usage_no_subscription.jsonl", wantErr: ErrNotLoggedIn},
		// What Claude Code 2.1.354 answers once its refresh token was refused
		// and it emptied its credential file: exit 0 and no word about it.
		{file: "claude/usage_login_wiped.jsonl", wantErr: ErrNotLoggedIn},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			got, err := ParseClaudeUsage(read(t, tt.file), testNow)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("got %v, want %v", err, tt.wantErr)
				}
				if !reflect.DeepEqual(got, core.Usage{}) {
					t.Fatalf("usage returned with an error: %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			checkUsage(t, got, tt.window, tt.weekly, tt.windowResets, tt.weeklyResets)
			if !got.UpdatedAt.Equal(testNow) {
				t.Errorf("UpdatedAt: got %v", got.UpdatedAt)
			}
		})
	}
	if _, err := ParseClaudeUsage(nil, testNow); !errors.Is(err, ErrNoData) {
		t.Errorf("empty output: got %v", err)
	}
}

func TestClaudeResetTime(t *testing.T) {
	tests := []struct {
		s, zone string
		now     time.Time
		want    time.Time
	}{
		{"Dec 22, 3am", "UTC", testNow, utc(2026, 12, 22, 3, 0)},
		{"Dec 21, 11:27pm", "UTC", testNow, utc(2026, 12, 21, 23, 27)},
		// Just passed: still this year, the pool ages it out.
		{"Dec 21, 9pm", "UTC", testNow, utc(2026, 12, 21, 21, 0)},
		// No year is printed; across New Year the next one is meant.
		{"Jan 2, 3am", "UTC", utc(2026, 12, 30, 12, 0), utc(2027, 1, 2, 3, 0)},
		// Just passed, across New Year: last year's date is meant.
		{"Dec 31, 11pm", "UTC", utc(2027, 1, 1, 0, 30), utc(2026, 12, 31, 23, 0)},
		{"tomorrow", "UTC", testNow, time.Time{}},
		{"3am", "UTC", testNow, time.Time{}},
		{"Dec 22, 3am", "Not/AZone", testNow, time.Time{}},
		{"", "UTC", testNow, time.Time{}},
	}
	for _, tt := range tests {
		got := claudeResetTime(tt.s, tt.zone, tt.now)
		if !got.Equal(tt.want) {
			t.Errorf("%q (%s) at %v: got %v, want %v", tt.s, tt.zone, tt.now, got, tt.want)
		}
	}
	if loc, err := time.LoadLocation("Europe/Zurich"); err == nil {
		got := claudeResetTime("Dec 22, 4am", "Europe/Zurich", testNow)
		if want := time.Date(2026, 12, 22, 4, 0, 0, 0, loc); !got.Equal(want) {
			t.Errorf("zone: got %v, want %v", got, want)
		}
	}
}

func TestClaudeProbe(t *testing.T) {
	r := &fakeRunner{stdout: read(t, "claude/usage_text.jsonl")}
	acct := core.Account{ID: "a", Provider: core.AgentClaude, ConfigDir: "/accounts/a"}
	u, err := Claude{Bin: "/bin/claude", Now: fixedNow}.Probe(context.Background(), acct, r)
	if err != nil {
		t.Fatal(err)
	}
	checkUsage(t, u, 37, 42, utc(2026, 12, 22, 3, 0), utc(2026, 12, 25, 9, 0))
	c := r.calls[0]
	if got := strings.Join(c.argv, " "); got != "/bin/claude -p /usage --output-format stream-json --verbose --no-session-persistence" {
		t.Errorf("argv: %s", got)
	}
	if c.env["CLAUDE_CONFIG_DIR"] != "/accounts/a" || c.env["TZ"] != "UTC" || c.stdin != nil {
		t.Errorf("env %v stdin %q", c.env, c.stdin)
	}

	r = &fakeRunner{stderr: []byte("boom"), code: 1}
	if _, err := (Claude{}).Probe(context.Background(), acct, r); !errors.Is(err, ErrNoData) || !strings.Contains(err.Error(), "boom") {
		t.Errorf("failed run: %v", err)
	}
	if r.calls[0].argv[0] != "claude" {
		t.Errorf("default bin: %v", r.calls[0].argv)
	}
	r = &fakeRunner{err: errors.New("no sandbox")}
	if _, err := (Claude{}).Probe(context.Background(), acct, r); err == nil || !strings.Contains(err.Error(), "no sandbox") {
		t.Errorf("runner error: %v", err)
	}
}

func TestParseCodexRateLimits(t *testing.T) {
	u, err := ParseCodexRateLimits(read(t, "codex/appserver_read.jsonl"), testNow)
	if err != nil {
		t.Fatal(err)
	}
	checkUsage(t, u, 42, 17, time.Unix(1797897600, 0), time.Unix(1798190400, 0))
	if !u.UpdatedAt.Equal(testNow) {
		t.Errorf("UpdatedAt: %v", u.UpdatedAt)
	}

	// The documented example: one 15-minute window of the plan's limit; the
	// second bucket is a single feature's and does not count.
	u, err = ParseCodexRateLimits(read(t, "codex/appserver_docs_example.jsonl"), testNow)
	if err != nil {
		t.Fatal(err)
	}
	checkUsage(t, u, 25, -1, time.Unix(1730947200, 0), time.Time{})

	if _, err := ParseCodexRateLimits(read(t, "codex/appserver_logged_out.jsonl"), testNow); !errors.Is(err, ErrNotLoggedIn) {
		t.Errorf("logged out: %v", err)
	}
	if _, err := ParseCodexRateLimits(read(t, "codex/appserver_endpoint_failed.jsonl"), testNow); !errors.Is(err, ErrNoData) || !strings.Contains(err.Error(), "429") {
		t.Errorf("endpoint failed: %v", err)
	}
	if _, err := ParseCodexRateLimits([]byte(`{"id":"galactus-init","result":{}}`+"\n"), testNow); !errors.Is(err, errNoAnswer) {
		t.Errorf("no answer: %v", err)
	}

	tests := []struct {
		name, result   string
		window, weekly float64
		wantErr        bool
	}{
		// Pro plans have only the weekly limit, as the primary window.
		{"weekly only", `{"rateLimits":{"primary":{"usedPercent":61,"windowDurationMins":10080,"resetsAt":1798190400},"secondary":null}}`, -1, 61, false},
		// A window without a length cannot be placed.
		{"no length", `{"rateLimits":{"primary":{"usedPercent":61,"windowDurationMins":null,"resetsAt":null},"secondary":null}}`, 0, 0, true},
		{"no windows", `{"rateLimits":{"primary":null,"secondary":null}}`, 0, 0, true},
		{"over 100", `{"rateLimits":{"primary":{"usedPercent":104,"windowDurationMins":300}}}`, 104, -1, false},
	}
	for _, tt := range tests {
		u, err := ParseCodexRateLimits([]byte(`{"id":"galactus-usage","result":`+tt.result+`}`), testNow)
		if tt.wantErr {
			if !errors.Is(err, ErrNoData) {
				t.Errorf("%s: got %v, want ErrNoData", tt.name, err)
			}
			continue
		}
		if err != nil || u.WindowPercent != tt.window || u.WeeklyPercent != tt.weekly {
			t.Errorf("%s: got %+v, %v", tt.name, u, err)
		}
	}
}

func TestCodexRollout(t *testing.T) {
	u, err := CodexRollout(os.DirFS("testdata/codex/home"))
	if err != nil {
		t.Fatal(err)
	}
	checkUsage(t, u, 42.5, 17, time.Unix(1797897386, 0), time.Unix(1798190186, 0))
	if want := time.Date(2026, 12, 21, 21, 56, 26, 121e6, time.UTC); !u.UpdatedAt.Equal(want) {
		t.Errorf("UpdatedAt: got %v, want %v", u.UpdatedAt, want)
	}

	line := func(ts string, pct float64) string {
		return `{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"primary":{"used_percent":` +
			strconv.FormatFloat(pct, 'f', -1, 64) + `,"window_minutes":300,"resets_at":1797897386},"secondary":null}}}` + "\n"
	}
	fsys := fstest.MapFS{
		// Started first, but its last turn is the newest.
		"sessions/2026/12/20/rollout-2026-12-20T10-00-00-aaaa.jsonl": {Data: []byte(line("2026-12-20T10:00:05Z", 10) + line("2026-12-21T20:00:00Z", 30))},
		"sessions/2026/12/21/rollout-2026-12-21T09-00-00-bbbb.jsonl": {Data: []byte(line("2026-12-21T09:00:05Z", 20))},
		// A snapshot without windows (seen when the server sends no limit
		// headers) and a broken line are passed over.
		"sessions/2026/12/21/rollout-2026-12-21T21-00-00-cccc.jsonl": {Data: []byte(`{"timestamp":"2026-12-21T21:00:05Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":"codex","primary":null,"secondary":null}}}` + "\n" + `{"rate_limits": broken` + "\n")},
		"auth.json": {Data: []byte(`{"tokens":"must never be read"}`)},
	}
	u, err = CodexRollout(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if u.WindowPercent != 30 || !u.UpdatedAt.Equal(utc(2026, 12, 21, 20, 0)) {
		t.Errorf("newest snapshot: got %+v", u)
	}
	if _, err := CodexRollout(fstest.MapFS{}); !errors.Is(err, ErrNoData) {
		t.Errorf("empty home: %v", err)
	}
	if _, err := CodexRollout(fstest.MapFS{"sessions/2026/12/21/rollout-x.jsonl": {Data: []byte("{}\n")}}); !errors.Is(err, ErrNoData) {
		t.Errorf("no snapshot: %v", err)
	}
}

func TestCodexProbe(t *testing.T) {
	acct := core.Account{ID: "x", Provider: core.AgentCodex, ConfigDir: "testdata/codex/home"}
	live := &fakeRunner{stdout: read(t, "codex/appserver_read.jsonl")}
	u, err := Codex{Bin: "/bin/codex", Now: fixedNow}.Probe(context.Background(), acct, live)
	if err != nil {
		t.Fatal(err)
	}
	checkUsage(t, u, 42, 17, time.Unix(1797897600, 0), time.Unix(1798190400, 0))
	c := live.calls[0]
	if c.argv[0] != "/bin/sh" || c.argv[1] != "-c" || !slices.Equal(c.argv[len(c.argv)-4:], []string{"/bin/codex", "app-server", "-c", "analytics.enabled=false"}) {
		t.Errorf("argv: %q", c.argv[3:])
	}
	if c.env["CODEX_HOME"] != acct.ConfigDir || !strings.Contains(string(c.stdin), `"account/rateLimits/read"`) {
		t.Errorf("env %v stdin %s", c.env, c.stdin)
	}

	// No runner: the snapshot on disk.
	u, err = Codex{Now: fixedNow}.Probe(context.Background(), acct, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkUsage(t, u, 42.5, 17, time.Unix(1797897386, 0), time.Unix(1798190186, 0))

	// The live read fails: the snapshot, unless the pool has newer numbers.
	failing := &fakeRunner{stdout: read(t, "codex/appserver_endpoint_failed.jsonl")}
	if u, err = (Codex{Now: fixedNow}).Probe(context.Background(), acct, failing); err != nil || u.WindowPercent != 42.5 {
		t.Errorf("fallback: %+v, %v", u, err)
	}
	newer := acct
	newer.Usage.UpdatedAt = testNow.Add(time.Hour)
	if _, err = (Codex{Now: fixedNow}).Probe(context.Background(), newer, failing); !errors.Is(err, ErrNoData) || !strings.Contains(err.Error(), "429") {
		t.Errorf("stale snapshot: %v", err)
	}

	// Signed out is final; an old snapshot must not hide it.
	out := &fakeRunner{stdout: read(t, "codex/appserver_logged_out.jsonl")}
	if _, err = (Codex{Now: fixedNow}).Probe(context.Background(), acct, out); !errors.Is(err, ErrNotLoggedIn) {
		t.Errorf("logged out: %v", err)
	}
	// The process ends without an answer.
	silent := &fakeRunner{stderr: []byte("codex: not found"), code: 127}
	empty := core.Account{ID: "y", Provider: core.AgentCodex, ConfigDir: t.TempDir()}
	if _, err = (Codex{Now: fixedNow}).Probe(context.Background(), empty, silent); !errors.Is(err, ErrNoData) || !strings.Contains(err.Error(), "not found") {
		t.Errorf("no answer: %v", err)
	}
	// The directory opener is the only way to the disk.
	opened := ""
	cx := Codex{Now: fixedNow, Home: func(dir string) fs.FS { opened = dir; return fstest.MapFS{} }}
	if _, err = cx.Probe(context.Background(), acct, nil); !errors.Is(err, ErrNoData) || opened != acct.ConfigDir {
		t.Errorf("opener: %v, opened %q", err, opened)
	}
}

// shRunner runs the command for real. Only used with a stand-in for the CLI
// written in shell, to test the wrapper that keeps the app-server's stdin
// open.
type shRunner struct{}

func (shRunner) Run(ctx context.Context, argv []string, env map[string]string, stdin []byte) ([]byte, []byte, int, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdin = strings.NewReader(string(stdin))
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return []byte(out.String()), []byte(errb.String()), ee.ExitCode(), nil
	}
	return []byte(out.String()), []byte(errb.String()), 0, err
}

func TestCodexWrapper(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a shell wrapper with a fifo and real timing; not for the fast run")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the wrapper is a POSIX shell script for the Linux sandbox")
	}
	for _, tool := range []string{"/bin/sh", "mkfifo", "mktemp", "cat", "sleep"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available", tool)
		}
	}
	dir := t.TempDir()
	answer := filepath.Join(dir, "answer.jsonl")
	if err := os.WriteFile(answer, read(t, "codex/appserver_read.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Like the app-server: answers a request only while stdin is open, and
	// stays until end of input. A real one that saw end of input before the
	// request would have printed nothing.
	fake := filepath.Join(dir, "codex")
	script := "#!/bin/sh\n" +
		"[ \"$1\" = app-server ] || exit 64\n" +
		"while IFS= read -r line; do\n" +
		"  case $line in *account/rateLimits/read*) sleep 0.2; cat \"$ANSWER\" ;; esac\n" +
		"done\n" +
		"echo eof >\"$EOF_MARK\"\n"
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANSWER", answer)
	mark := filepath.Join(dir, "eof")
	t.Setenv("EOF_MARK", mark)

	acct := core.Account{ID: "x", Provider: core.AgentCodex, ConfigDir: dir}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	u, err := Codex{Bin: fake, Now: fixedNow, Wait: 15 * time.Second}.Probe(ctx, acct, shRunner{})
	if err != nil {
		t.Fatal(err)
	}
	checkUsage(t, u, 42, 17, time.Unix(1797897600, 0), time.Unix(1798190400, 0))
	// The wrapper ends the session once the answer is there instead of
	// waiting out its time limit, and the CLI sees end of input.
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("the probe took %v", d)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Errorf("the CLI did not see end of input: %v", err)
	}

	// A CLI that never answers is let go after the time limit.
	t.Setenv("ANSWER", os.DevNull)
	start = time.Now()
	_, err = Codex{Bin: fake, Now: fixedNow, Wait: time.Second}.Probe(ctx, acct, shRunner{})
	if !errors.Is(err, ErrNoData) {
		t.Errorf("silent CLI: %v", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("the silent probe took %v", d)
	}
}

func TestParseAntigravityUsage(t *testing.T) {
	// The one documented example of a quota bucket.
	u, err := ParseAntigravityUsage(read(t, "antigravity/statusline_quota_documented.json"), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.WeeklyPercent; got < 6.21 || got > 6.23 {
		t.Errorf("weekly: got %v, want 6.22", got)
	}
	if u.WindowPercent != -1 || !u.WindowResets.IsZero() || !u.WeeklyResets.Equal(time.Date(2026, 7, 6, 7, 50, 32, 0, time.UTC)) || !u.UpdatedAt.Equal(testNow) {
		t.Errorf("got %+v", u)
	}

	// Layouts nobody has seen. They only show that the parser needs the
	// documented field names and a telling bucket name, not one layout.
	tests := []struct {
		name, in       string
		window, weekly float64
		wantErr        bool
	}{
		{"rows with names", `[{"model_group":"Gemini models","limit":"Weekly","remaining_fraction":0.5,"reset_time":"2026-12-25T09:00:00Z"},
			{"model_group":"Gemini models","limit":"Five-hour","remaining_fraction":0.75,"reset_time":"2026-12-22T02:00:00Z"}]`, 25, 50, false},
		{"the Claude group does not hide the Gemini one", `{"groups":[{"name":"Gemini","buckets":{"weekly":{"remaining_fraction":0.9},"5h":{"remaining_fraction":0.8}}},
			{"name":"Claude and GPT","buckets":{"weekly":{"remaining_fraction":0.1},"5h":{"remaining_fraction":1}}}]}`, 20, 10, false},
		{"seen on Google AI Pro", string(read(t, "antigravity/usage_pro.json")), (1 - 0.8641009330749512) * 100, (1 - 0.9651585221290588) * 100, false},
		{"seen on a free account", string(read(t, "antigravity/usage_free.json")), -1, (1 - 0.44160398840904236) * 100, false},

		{"stream-json lines", `{"event":"command_result","command":{"name":"usage","data":{"quota":{"claude-weekly":{"remaining_fraction":0}}}}}` + "\n" + `{"event":"result","result":{"status":"SUCCESS"}}`, -1, 100, false},
		{"a count of nothing left", `{"quota":{"gemini-weekly":{"remaining_amount":0}}}`, -1, 100, false},
		{"a count has no total", `{"quota":{"gemini-weekly":{"remaining_amount":40}}}`, 0, 0, true},
		{"disabled", `{"quota":{"gemini-weekly":{"remaining_fraction":0.2,"disabled":true}}}`, 0, 0, true},
		{"name says nothing", `{"quota":{"gemini-pro":{"remaining_fraction":0.2}}}`, 0, 0, true},
		{"fields omitted when absent", `{"quota":{"gemini-weekly":{"reset_time":"2026-12-25T09:00:00Z"}}}`, 0, 0, true},
		{"no buckets", `{"plan_tier":"Pro"}`, 0, 0, true},
		{"not json", `Gemini models	Weekly	94%	in 3d 3h 59m`, 0, 0, true},
		{"out of range", `{"quota":{"gemini-weekly":{"remaining_fraction":1.4},"gemini-5h":{"remaining_fraction":-2}}}`, 100, 0, false},
	}
	for _, tt := range tests {
		u, err := ParseAntigravityUsage([]byte(tt.in), testNow)
		if tt.wantErr {
			if !errors.Is(err, ErrNoData) || !reflect.DeepEqual(u, core.Usage{}) {
				t.Errorf("%s: got %+v, %v; want ErrNoData", tt.name, u, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if diff := u.WindowPercent - tt.window; diff > 1e-9 || diff < -1e-9 {
			t.Errorf("%s: window %v, want %v", tt.name, u.WindowPercent, tt.window)
		}
		if diff := u.WeeklyPercent - tt.weekly; diff > 1e-9 || diff < -1e-9 {
			t.Errorf("%s: weekly %v, want %v", tt.name, u.WeeklyPercent, tt.weekly)
		}
	}
}

func TestAntigravityProbe(t *testing.T) {
	acct := core.Account{ID: "g", Provider: core.AgentAntigravity, ConfigDir: "/accounts/g"}
	r := &fakeRunner{stdout: read(t, "antigravity/statusline_quota_documented.json")}
	if _, err := (Antigravity{Now: fixedNow}).Probe(context.Background(), acct, r); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.calls[0].argv, " "); got != "agy usage --json" {
		t.Errorf("argv: %s", got)
	}
	if r.calls[0].env["AGY_CLI_DISABLE_AUTO_UPDATE"] != "true" {
		t.Errorf("env: %v", r.calls[0].env)
	}
	r = &fakeRunner{stderr: read(t, "antigravity/not_signed_in.stderr"), code: 1}
	if _, err := (Antigravity{}).Probe(context.Background(), acct, r); !errors.Is(err, ErrNotLoggedIn) {
		t.Errorf("signed out: %v", err)
	}
	r = &fakeRunner{stderr: []byte("usage is not available with a Gemini API key"), code: 2}
	if _, err := (Antigravity{}).Probe(context.Background(), acct, r); !errors.Is(err, ErrNotAvailable) {
		t.Errorf("api key: %v", err)
	}
	r = &fakeRunner{stderr: []byte("network unreachable"), code: 1}
	if _, err := (Antigravity{}).Probe(context.Background(), acct, r); !errors.Is(err, ErrNoData) {
		t.Errorf("other failure: %v", err)
	}
}

type fakeAccounts struct {
	core.Accounts
	id string
	u  core.Usage
}

func (f *fakeAccounts) ReportUsage(_ context.Context, id string, u core.Usage) error {
	f.id, f.u = id, u
	return nil
}

func TestRefresh(t *testing.T) {
	acct := core.Account{ID: "x", Provider: core.AgentCodex}
	fa := &fakeAccounts{}
	if err := Refresh(context.Background(), fa, acct, &fakeRunner{stdout: read(t, "codex/appserver_read.jsonl")}); err != nil {
		t.Fatal(err)
	}
	if fa.id != "x" || fa.u.WindowPercent != 42 || fa.u.WeeklyPercent != 17 || fa.u.UpdatedAt.IsZero() {
		t.Errorf("reported %q %+v", fa.id, fa.u)
	}
	fa = &fakeAccounts{}
	if err := Refresh(context.Background(), fa, acct, &fakeRunner{stdout: read(t, "codex/appserver_logged_out.jsonl")}); !errors.Is(err, ErrNotLoggedIn) || fa.id != "" {
		t.Errorf("failed probe: %v, reported %q", err, fa.id)
	}
	if err := Refresh(context.Background(), fa, core.Account{Provider: "nope"}, nil); !errors.Is(err, ErrNotAvailable) {
		t.Errorf("unknown provider: %v", err)
	}
}
