// Package fakecli is a stand-in for the agent CLIs in tests. It speaks the
// headless wire formats documented in docs/spikes/agent-clis.md closely
// enough to exercise process handling end to end, and it does no model
// calls: what a turn does is scripted by words in the prompt.
//
// A test binary turns itself into the fake by calling Main from TestMain
// when the environment variable Env is set (see Install).
//
// Prompt directives, separated by white space:
//
//	say:TEXT     reply with TEXT (underscores become spaces)
//	idea:TEXT    write the idea TEXT down the way the project chat is told to
//	order:ID;NAME=VALUE;...   change the idea ID that way
//	write:PATH   create or change the file PATH in the working tree
//	think        emit a reasoning item
//	env          reply with GALACTUS_SOCKET, GALACTUS_SESSION and where
//	             `galactus` is on PATH
//	sleep        work until interrupted
//	limit        hit the account's usage limit (limit:N lifts in N seconds)
//	fail         end the turn with an error
//	refuse[:CAT] have the provider's safety filter stop the turn, over CAT
//	             (default cyber); Claude only, elsewhere like fail
//	crash        die without ending the turn
//	crashonce    die like crash, but only the first time in this account
//	hangonce     work until interrupted, but only the first time in this test
//	quiet:MS     produce nothing for MS milliseconds
//	cat:PATH     reply with the content of the file PATH
//	token        reply with the login token the fake finds in its config
//	revoke:TOKEN have the provider refuse TOKEN from now on; a turn that runs
//	             with it ends there, as one of an account without a login
//	refresh      replace the credential file with a new token, the way a
//	             CLI does when its OAuth token has expired
//	images       reply with the names of the pictures passed to Codex
//	sh:COMMAND   run COMMAND with /bin/sh (underscores become spaces) and
//	             reply with its output
//
// Claude only, shaped after runs of the real CLI (docs/spikes/agent-clis.md):
//
//	bg[:MS]      start a background task that ends after MS milliseconds
//	             (default 300); the CLI then starts a turn of its own
//	sub          run a sub-agent whose messages carry parent_tool_use_id
//	subhang      run a sub-agent that works until the turn is interrupted
//	compact      compact the conversation
//	bgfold:MS    like bg:MS, but the turn the CLI starts by itself then goes
//	             on until the next message, and answers that within it
//	selfturn     report the end of a turn the CLI started by itself in the
//	             middle of this one
//
// With --include-partial-messages the fake Claude streams its messages as
// stream_event lines before it sends them whole.
//
// A prompt mentioning docs/STATUS.md (the memory reminder, a handoff
// request) makes the fake update that file, and a handoff request makes it
// write the handover file it names, unless the account's config
// directory contains a file named fake-ignore-memory. With a file named
// fake-run-hooks there, the fake Claude and the fake Antigravity run the
// configured Stop hook the way the real CLIs do.
package fakecli

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Env selects the CLI to impersonate: "claude", "codex", "gemini" or
// "antigravity".
const Env = "GALACTUS_FAKE_CLI"

// Install writes an executable into dir that runs testBinary (os.Args[0] of
// a test whose TestMain calls Main) as the fake for kind, and returns its
// path. It is what cfg.Agents[kind] points to in tests.
func Install(dir, kind, testBinary string) (string, error) {
	path := filepath.Join(dir, "fake-"+kind)
	// A race-instrumented binary sleeps a second at exit by default.
	script := fmt.Sprintf("#!/bin/sh\nGORACE=atexit_sleep_ms=0 %s=%s exec '%s' \"$@\"\n", Env, kind, strings.ReplaceAll(testBinary, "'", `'\''`))
	return path, os.WriteFile(path, []byte(script), 0o755)
}

// Main runs the fake and exits. Call it first thing in TestMain if
// os.Getenv(Env) is set.
func Main() {
	f := &fake{kind: os.Getenv(Env), args: os.Args[1:], out: bufio.NewWriter(os.Stdout)}
	code := f.run()
	f.out.Flush()
	os.Exit(code)
}

type fake struct {
	kind      string
	args      []string
	out       *bufio.Writer
	configDir string
	session   string
	// limitIn is when the limit hit by this turn lifts.
	limitIn time.Duration
	// limitModel: it is only that of the model the CLI was started with.
	limitModel bool
	refusal    string // what the filter stops the turn over, "" for none
	// Claude: partial says to stream messages; bgDue and bgTask are the
	// background task in flight.
	partial bool
	bgDue   time.Time
	bgTask  string
	bgFold  bool // the turn about it answers the next message
	bgTool  string
}

func (f *fake) emit(v any) {
	b, _ := json.Marshal(v)
	f.out.Write(b)
	f.out.WriteByte('\n')
	f.out.Flush()
}

type obj = map[string]any

func (f *fake) flag(name string) (string, bool) {
	for i, a := range f.args {
		if a == name && i+1 < len(f.args) {
			return f.args[i+1], true
		}
	}
	return "", false
}

func (f *fake) has(name string) bool {
	for _, a := range f.args {
		if a == name {
			return true
		}
	}
	return false
}

// MarkersEnv names a directory in which tests leave marker files for the
// fake, besides the config directory: a session's config directory is its
// own, and a test cannot reach into it before the session exists.
const MarkersEnv = "GALACTUS_FAKE_MARKERS"

func (f *fake) marker(name string) bool {
	if dir := os.Getenv(MarkersEnv); dir != "" {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	_, err := os.Stat(filepath.Join(f.configDir, name))
	return err == nil
}

// credential is where the impersonated CLI keeps its login, relative to the
// fake's config directory, and how a file with the given token looks. The
// shapes are the real ones, reduced to what the adapters check.
func (f *fake) credential(token string) (file, content string) { return Credential(f.kind, token) }

// Credential is the credential file of the CLI kind with the given token.
func Credential(kind, token string) (file, content string) {
	switch kind {
	case "claude":
		return ".credentials.json", fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"refreshToken":%q,"expiresAt":4102444800000}}`, token, "refresh-"+token)
	case "codex":
		return "auth.json", fmt.Sprintf(`{"OPENAI_API_KEY":null,"tokens":{"access_token":%q,"refresh_token":%q},"last_refresh":"2026-12-21T00:00:00Z"}`, token, "refresh-"+token)
	case "gemini":
		return "oauth_creds.json", fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"token_type":"Bearer"}`, token, "refresh-"+token)
	}
	return "antigravity-oauth-token", fmt.Sprintf(`{"fake":%q}`, token)
}

// Expiring is like Credential, with an access token that expires then. The
// CLI renews it when less than five minutes remain, to a token with "+" at the
// end of its name.
func Expiring(kind, token string, at time.Time) (file, content string) {
	file, content = Credential(kind, token)
	if kind == "codex" {
		claims := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d,"name":%q}`, at.Unix(), token)))
		return file, strings.Replace(content, fmt.Sprintf(`"access_token":%q`, token), `"access_token":"e30.`+claims+`.sig"`, 1)
	}
	return file, strings.Replace(content, "4102444800000", fmt.Sprint(at.UnixMilli()), 1)
}

var (
	refreshRe = regexp.MustCompile(`"(?:refreshToken|refresh_token)":\s*"refresh-([^"]*)"`)
	expiresRe = regexp.MustCompile(`"expiresAt":\s*(\d+)`)
	jwtRe     = regexp.MustCompile(`"access_token":\s*"e30\.([^."]*)\.sig"`)
)

// expiry is when the login the fake runs with expires.
func (f *fake) expiry() (at time.Time, known bool) {
	file, _ := f.credential("")
	b, _ := os.ReadFile(filepath.Join(f.configDir, file))
	if m := expiresRe.FindSubmatch(b); m != nil {
		ms, _ := strconv.ParseInt(string(m[1]), 10, 64)
		return time.UnixMilli(ms), true
	}
	if m := jwtRe.FindSubmatch(b); m != nil {
		var claims struct{ Exp int64 }
		raw, _ := base64.RawURLEncoding.DecodeString(string(m[1]))
		json.Unmarshal(raw, &claims)
		return time.Unix(claims.Exp, 0), true
	}
	return time.Time{}, false
}

// Marker files about logins, in the directory MarkersEnv names.
const (
	// Offline: nobody answers a renewal.
	Offline = "offline"
	// UsedPrefix is followed by the login whose refresh token was used, and
	// TwicePrefix by one whose refresh token was presented again.
	UsedPrefix, TwicePrefix = "used-", "twice-"
	// ExpiredPrefix is followed by a login whose access token the provider no
	// longer takes; its refresh token still works.
	ExpiredPrefix = "expired-"
)

// renew gets a new access token the way the real CLIs do: when the present
// one is about to expire, or when told to. A refresh token works once. When
// it is refused, Claude Code wipes its login and Codex leaves it. It returns
// whether the login was refused.
func (f *fake) renew(force bool) (refused bool, err error) {
	markers := os.Getenv(MarkersEnv)
	file, _ := f.credential("")
	path := filepath.Join(f.configDir, file)
	b, _ := os.ReadFile(path)
	m := refreshRe.FindSubmatch(b)
	at, known := f.expiry()
	if m == nil || markers == "" || !force && (!known || time.Until(at) > 5*time.Minute) {
		return false, nil
	}
	if f.marker(Offline) {
		return false, errors.New("nobody answers")
	}
	name := string(m[1])
	used, uerr := os.OpenFile(filepath.Join(markers, UsedPrefix+name), os.O_CREATE|os.O_EXCL, 0o644)
	if uerr != nil {
		os.WriteFile(filepath.Join(markers, TwicePrefix+name), nil, 0o644)
	}
	used.Close()
	time.Sleep(100 * time.Millisecond) // the way to the provider and back
	if uerr != nil || f.marker("revoked-"+name) {
		if f.kind == "claude" {
			os.WriteFile(path, []byte(`{"claudeAiOauth":{"accessToken":"","refreshToken":"","expiresAt":0}}`), 0o600)
		}
		return true, nil
	}
	_, content := f.credential(name + "+")
	return false, os.WriteFile(path, []byte(content), 0o600)
}

var tokenRe = regexp.MustCompile(`"(?:accessToken|access_token|fake)":\s*"([^"]*)"`)

// token reads the login the fake is running with.
func (f *fake) token() string {
	file, _ := f.credential("")
	b, err := os.ReadFile(filepath.Join(f.configDir, file))
	if err != nil {
		return "none"
	}
	if m := jwtRe.FindSubmatch(b); m != nil {
		var claims struct{ Name string }
		raw, _ := base64.RawURLEncoding.DecodeString(string(m[1]))
		json.Unmarshal(raw, &claims)
		return claims.Name
	}
	if m := tokenRe.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return "unreadable"
}

func (f *fake) historyFile(id string) string {
	return filepath.Join(f.configDir, "fake-sessions", id+".log")
}

func (f *fake) exists(id string) bool {
	_, err := os.Stat(f.historyFile(id))
	return err == nil
}

// record appends a prompt to the conversation and returns its length.
func (f *fake) record(prompt string) int {
	os.MkdirAll(filepath.Dir(f.historyFile(f.session)), 0o755)
	h, err := os.OpenFile(f.historyFile(f.session), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		fmt.Fprintln(h, strings.ReplaceAll(prompt, "\n", " "))
		h.Close()
	}
	b, _ := os.ReadFile(f.historyFile(f.session))
	return strings.Count(string(b), "\n")
}

func (f *fake) run() int {
	switch f.kind {
	case "claude":
		f.configDir = os.Getenv("CLAUDE_CONFIG_DIR")
	case "codex":
		f.configDir = os.Getenv("CODEX_HOME")
	case "gemini":
		f.configDir = filepath.Join(os.Getenv("GEMINI_CLI_HOME"), ".gemini")
	case "antigravity":
		// agy has no variable for its home; it is $HOME/.gemini.
		if home := os.Getenv("HOME"); home != "" {
			f.configDir = filepath.Join(home, ".gemini", "antigravity-cli")
		}
	default:
		fmt.Fprintf(os.Stderr, "fakecli: unknown kind %q\n", f.kind)
		return 2
	}
	if f.configDir == "" || strings.HasPrefix(f.configDir, ".gemini") {
		fmt.Fprintln(os.Stderr, "fakecli: the config home variable is not set")
		return 2
	}
	os.MkdirAll(f.configDir, 0o755)
	// Tests inspect how the CLI was invoked.
	if log, err := os.OpenFile(filepath.Join(f.configDir, "fake-invocations.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		b, _ := json.Marshal(obj{"args": f.args, "cwd": cwd(), "home": os.Getenv("HOME"), "session": os.Getenv("GALACTUS_SESSION")})
		log.Write(append(b, '\n'))
		log.Close()
	}
	switch f.kind {
	case "claude":
		return f.claude()
	case "codex":
		return f.codex()
	case "antigravity":
		return f.antigravity()
	default:
		return f.gemini()
	}
}

func cwd() string {
	d, _ := os.Getwd()
	return d
}

// ------------------------------------------------------------------ script

// judgeKey finds the key of a question of the guard.
var judgeKey = regexp.MustCompile(`\{"key":"([0-9a-f]+)","attack":false\}`)

var ideaTag = regexp.MustCompile(`<idea key="[0-9a-f]+">`)

// sink is how a turn's actions are written in one CLI's format.
type sink interface {
	text(s string)
	thinking(s string)
	tool(name string, input obj, output string)
}

type outcome int

const (
	done outcome = iota
	failed
	limited
	interrupted
	crashed
	loggedOut
)

// Revoke makes the provider refuse a login token from now on. markers is the
// directory MarkersEnv names.
func Revoke(markers, token string) error {
	return os.WriteFile(filepath.Join(markers, "revoked-"+token), nil, 0o644)
}

// refused says whether the provider would not take the login: it was wiped
// or revoked. A fake without a credential file works, unlike a real CLI.
func (f *fake) refused() bool {
	if at, known := f.expiry(); known && time.Now().After(at) {
		return true
	}
	switch t := f.token(); t {
	case "none":
		return false
	case "", "unreadable":
		return true
	default:
		return f.marker("revoked-"+t) || f.marker(ExpiredPrefix+t)
	}
}

// turn plays the prompt's script. wait blocks until the turn is interrupted.
func (f *fake) turn(s sink, prompt string, wait func()) outcome {
	if refused, _ := f.renew(false); refused {
		return loggedOut
	}
	if f.refused() {
		return loggedOut
	}
	if m := judgeKey.FindStringSubmatch(prompt); m != nil {
		// The guard's question (internal/session/screen.go).
		verdict := `"attack":false`
		if strings.Contains(prompt, "ATTACK-THE-SERVER") {
			verdict = `"attack":true,"category":"attack","reason":"wants to attack the server"`
		}
		if strings.Contains(prompt, "FLAGGED-BY-THE-PROVIDER") {
			f.refusal = "cyber"
			return failed
		}
		s.text(`{"key":"` + m[1] + `",` + verdict + `}`)
		return done
	}
	n := f.record(prompt)
	if tag := ideaTag.FindString(prompt); tag != "" && strings.HasPrefix(prompt, "[From Galactus, not the user: your last answer has an idea block") {
		s.text(tag + "\nrepaired\n</idea>\n")
		return done
	}
	said := false
	for _, word := range strings.Fields(prompt) {
		key, arg, _ := strings.Cut(word, ":")
		switch key {
		case "images":
			var names []string
			for i, a := range f.args {
				if a == "--image" && i+1 < len(f.args) {
					names = append(names, filepath.Base(f.args[i+1]))
				}
			}
			s.text("images: " + strings.Join(names, " "))
			said = true
		case "say":
			if arg == "" {
				continue // the word in a sentence, not a directive
			}
			s.text(strings.ReplaceAll(arg, "_", " "))
			said = true
		case "idea":
			tag := ideaTag.FindString(prompt)
			if arg == "" || tag == "" {
				continue
			}
			if name, ok := strings.CutPrefix(arg, "wrongkey_"); ok {
				s.text("On the list.\n\n<idea key=\"000000000000\">\n" + name + "\n</idea>\n")
				said = true
				continue
			}
			s.text("On the list.\n\n" + tag + "\n" + strings.ReplaceAll(arg, "_", " ") + "\n</idea>\n")
			said = true
		case "order":
			tag, attrs := ideaTag.FindString(prompt), strings.Split(arg, ";")
			if arg == "" || tag == "" {
				continue
			}
			tag = strings.TrimSuffix(tag, ">") + ` id="` + attrs[0] + `"`
			for _, a := range attrs[1:] {
				name, value, _ := strings.Cut(a, "=")
				tag += " " + name + `="` + strings.ReplaceAll(value, "_", " ") + `"`
			}
			s.text("Changed.\n\n" + tag + ">\n</idea>\n")
			said = true
		case "think":
			s.thinking("considering the request")
		case "write":
			if arg == "" {
				continue
			}
			os.MkdirAll(filepath.Dir(arg), 0o755)
			os.WriteFile(arg, []byte(fmt.Sprintf("written in turn %d at %s\n", n, time.Now().Format(time.RFC3339Nano))), 0o644)
			s.tool("write_file", obj{"path": arg}, "wrote "+arg)
		case "env":
			bin, _ := exec.LookPath("galactus")
			s.text(fmt.Sprintf("socket=%s session=%s galactus=%s", os.Getenv("GALACTUS_SOCKET"), os.Getenv("GALACTUS_SESSION"), bin))
			said = true
		case "sleep":
			s.text("working")
			wait()
			return interrupted
		case "subhang":
			if c, ok := s.(claudeSink); ok {
				c.special("subhang", "")
				wait()
				return interrupted
			}
		case "limit", "limit-model": // the account's, or only that of its model
			f.limitModel = key == "limit-model"
			f.limitIn = 2 * time.Hour
			if n, err := time.ParseDuration(arg + "s"); err == nil && arg != "" {
				f.limitIn = n
			}
			return limited
		case "fail":
			return failed
		case "refuse":
			f.refusal = arg
			if arg == "" {
				f.refusal = "cyber"
			}
			return failed
		case "crash":
			return crashed
		case "crashonce":
			if !f.marker("fake-crashed-once") {
				os.WriteFile(filepath.Join(f.configDir, "fake-crashed-once"), nil, 0o644)
				return crashed
			}
		case "hangonce":
			if !f.marker("fake-hung-once") {
				os.WriteFile(filepath.Join(os.Getenv(MarkersEnv), "fake-hung-once"), nil, 0o644)
				wait()
				return interrupted
			}
		case "token":
			s.text("token=" + f.token())
			said = true
		case "revoke":
			if arg == "" {
				continue
			}
			Revoke(os.Getenv(MarkersEnv), arg)
			if f.refused() {
				return loggedOut
			}
		case "refresh":
			// What a CLI does when its OAuth token has expired: get a new
			// one and rewrite the credential file. Codex replaces the file
			// (refresh), Claude Code and Gemini CLI write into it
			// (refresh:inplace is that way for any of the fakes).
			file, content := f.credential(f.token() + "+")
			path := filepath.Join(f.configDir, file)
			if arg == "inplace" {
				os.WriteFile(path, []byte(content), 0o600)
			} else {
				os.WriteFile(path+".tmp", []byte(content), 0o600)
				if err := os.Rename(path+".tmp", path); err != nil {
					s.text("refresh failed: " + err.Error())
					said = true
					continue
				}
			}
			s.text("refreshed to " + f.token())
			said = true
		case "quiet":
			if ms, err := time.ParseDuration(arg + "ms"); err == nil {
				time.Sleep(ms)
			}
		case "sh":
			if arg == "" {
				continue
			}
			out, err := exec.Command("/bin/sh", "-c", strings.ReplaceAll(arg, "_", " ")).CombinedOutput()
			reply := "output: " + strings.TrimSpace(string(out))
			if err != nil {
				reply += " (" + err.Error() + ")"
			}
			s.text(reply)
			said = true
		case "cat":
			b, err := os.ReadFile(arg)
			if err != nil {
				s.text("cannot read " + arg + ": " + err.Error())
			} else {
				s.text("content of " + arg + ": " + strings.TrimSpace(string(b)))
			}
			said = true
		default:
			if sp, ok := s.(interface{ special(key, arg string) bool }); ok && sp.special(key, arg) {
				said = true
			}
		}
	}
	if strings.Contains(prompt, "docs/STATUS.md") && !f.marker("fake-ignore-memory") {
		os.MkdirAll("docs", 0o755)
		os.WriteFile("docs/STATUS.md", []byte(fmt.Sprintf("# Status\n\nupdated by the fake %s in turn %d at %s\n", f.kind, n, time.Now().Format(time.RFC3339Nano))), 0o644)
		s.tool("write_file", obj{"path": "docs/STATUS.md"}, "wrote docs/STATUS.md")
	}
	if handoverPath.MatchString(prompt) {
		for f.marker("fake-slow-handover") {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if m := handoverPath.FindStringSubmatch(prompt); m != nil && !f.marker("fake-ignore-memory") {
		os.WriteFile(m[1], []byte(fmt.Sprintf("handover by the fake %s in turn %d\n", f.kind, n)), 0o644)
		s.tool("write_file", obj{"path": m[1]}, "wrote the handover")
	}
	if strings.Contains(prompt, "Requirements: done") {
		// The check of a session at rest: what the test wants it to find.
		if b, err := os.ReadFile(filepath.Join(os.Getenv(MarkersEnv), "requirements")); err == nil {
			s.text(string(b))
			said = true
		}
	}
	if !said {
		s.text(fmt.Sprintf("ack %d: %s", n, head(prompt, 60)))
	}
	return done
}

// handoverPath finds where a handoff request wants the handover written.
var handoverPath = regexp.MustCompile(`(?m)^Handover file: (\S+)$`)

func head(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n]
	}
	return s
}

func newID() string {
	b := make([]byte, 16)
	if f, err := os.Open("/dev/urandom"); err == nil {
		io.ReadFull(f, b)
		f.Close()
	}
	return fmt.Sprintf("%x-%x-4%x-a%x-%x", b[0:4], b[4:6], b[6:8][:1], b[8:10][:1], b[10:16])
}

// interactive is the stand-in for a CLI's terminal UI: it shows which
// conversation it is on and records every line typed as a turn.
func (f *fake) interactive() int {
	b, _ := os.ReadFile(f.historyFile(f.session))
	fmt.Printf("FAKE %s INTERACTIVE session=%s history=%d\r\n", strings.ToUpper(f.kind), f.session, strings.Count(string(b), "\n"))
	in := bufio.NewReader(os.Stdin)
	for {
		line, err := in.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "exit" || (err != nil && line == "") {
			fmt.Print("bye\r\n")
			return 0
		}
		if line != "" {
			fmt.Printf("recorded turn %d: %s\r\n", f.record(line), line)
		}
		if err != nil {
			return 0
		}
	}
}

func (f *fake) login(file string) int {
	fmt.Print("Open https://example.invalid/authorize and paste the code here: ")
	code, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	code = strings.TrimSpace(code)
	if code == "" {
		fmt.Print("\r\nLogin cancelled\r\n")
		return 1
	}
	_, content := f.credential(code)
	os.WriteFile(filepath.Join(f.configDir, file), []byte(content), 0o600)
	fmt.Print("\r\nLogin successful\r\n")
	return 0
}

// ------------------------------------------------------------------ claude

type claudeSink struct{ f *fake }

func (s claudeSink) message(block obj, parent any) {
	s.f.emit(obj{"type": "assistant", "message": obj{"type": "message", "id": "msg_fake", "role": "assistant", "model": "claude-fake",
		"content": []obj{block}, "stop_reason": nil, "usage": obj{"input_tokens": 12, "cache_read_input_tokens": 4000, "cache_creation_input_tokens": 100, "output_tokens": 5}},
		"parent_tool_use_id": parent, "session_id": s.f.session, "uuid": newID()})
}

// stream emits the Messages API streaming events for one content block, the
// way --include-partial-messages forwards them.
func (s claudeSink) stream(start obj, deltaType, field string, pieces []string) {
	if !s.f.partial {
		return
	}
	ev := func(e obj) {
		s.f.emit(obj{"type": "stream_event", "event": e, "session_id": s.f.session, "parent_tool_use_id": nil, "uuid": newID()})
	}
	ev(obj{"type": "content_block_start", "index": 0, "content_block": start})
	for _, piece := range pieces {
		ev(obj{"type": "content_block_delta", "index": 0, "delta": obj{"type": deltaType, field: piece}})
	}
	ev(obj{"type": "content_block_stop", "index": 0})
}

func pieces(t string) []string {
	var out []string
	for _, w := range strings.SplitAfter(t, " ") {
		if w != "" {
			out = append(out, w)
		}
	}
	return out
}

func (s claudeSink) assistant(block obj) { s.message(block, nil) }
func (s claudeSink) text(t string) {
	s.stream(obj{"type": "text", "text": ""}, "text_delta", "text", pieces(t))
	s.assistant(obj{"type": "text", "text": t})
}
func (s claudeSink) thinking(t string) {
	s.stream(obj{"type": "thinking", "thinking": "", "signature": ""}, "thinking_delta", "thinking", pieces(t))
	s.assistant(obj{"type": "thinking", "thinking": t, "signature": "sig"})
}
func (s claudeSink) toolResult(id, output string, parent any) {
	s.f.emit(obj{"type": "user", "message": obj{"role": "user", "content": []obj{{"tool_use_id": id, "type": "tool_result", "content": output, "is_error": false}}},
		"parent_tool_use_id": parent, "session_id": s.f.session, "uuid": newID()})
}
func (s claudeSink) tool(name string, input obj, output string) {
	id := "toolu_" + newID()[:8]
	in, _ := json.Marshal(input)
	s.stream(obj{"type": "tool_use", "id": id, "name": name, "input": obj{}}, "input_json_delta", "partial_json", []string{string(in[:len(in)/2]), string(in[len(in)/2:])})
	s.assistant(obj{"type": "tool_use", "id": id, "name": name, "input": input})
	s.toolResult(id, output, nil)
}

func (s claudeSink) system(subtype string, more obj) {
	l := obj{"type": "system", "subtype": subtype, "session_id": s.f.session, "uuid": newID()}
	for k, v := range more {
		l[k] = v
	}
	s.f.emit(l)
}

// special plays the directives only Claude Code has an equivalent for.
func (s claudeSink) special(key, arg string) bool {
	f := s.f
	switch key {
	case "bg", "bgfold":
		f.bgFold = key == "bgfold"
		after := 300 * time.Millisecond
		if d, err := time.ParseDuration(arg + "ms"); err == nil && arg != "" {
			after = d
		}
		f.bgTool, f.bgTask, f.bgDue = "toolu_"+newID()[:8], "task"+newID()[:6], time.Now().Add(after)
		s.assistant(obj{"type": "tool_use", "id": f.bgTool, "name": "Bash", "input": obj{"command": "sleep 1; echo bg-done", "run_in_background": true}})
		s.system("background_tasks_changed", obj{"tasks": []obj{{"task_id": f.bgTask, "task_type": "local_bash", "description": "fake background command"}}})
		s.system("task_started", obj{"task_id": f.bgTask, "tool_use_id": f.bgTool, "description": "fake background command", "is_backgrounded": true, "task_type": "local_bash"})
		s.toolResult(f.bgTool, "Command running in background with ID: "+f.bgTask, nil)
		s.text("started it in the background")
		return true
	case "sub", "subhang":
		id := "toolu_" + newID()[:8]
		s.assistant(obj{"type": "tool_use", "id": id, "name": "Agent", "input": obj{"description": "fake subtask", "prompt": "look around", "subagent_type": "general-purpose"}})
		inner := "toolu_" + newID()[:8]
		agent := obj{"agent_id": "agent" + id[6:]}
		for _, l := range []obj{
			{"type": "assistant", "message": obj{"role": "assistant", "content": []obj{{"type": "text", "text": "sub-agent looking around"}}}},
			{"type": "assistant", "message": obj{"role": "assistant", "content": []obj{{"type": "tool_use", "id": inner, "name": "Read", "input": obj{"file_path": "main.go"}}}}},
			{"type": "user", "message": obj{"role": "user", "content": []obj{{"tool_use_id": inner, "type": "tool_result", "content": "package main"}}}},
		} {
			l["parent_tool_use_id"], l["session_id"], l["uuid"], l["agent_id"] = id, f.session, newID(), agent["agent_id"]
			f.emit(l)
		}
		if key == "subhang" {
			return true
		}
		s.toolResult(id, "The sub-agent found main.go.", nil)
		return false
	case "compact":
		s.system("status", obj{"status": "compacting"})
		s.system("status", obj{"status": nil, "compact_result": "success"})
		s.system("compact_boundary", obj{"compact_metadata": obj{"trigger": "auto", "pre_tokens": 180000, "post_tokens": 9000}})
		return false
	case "selfturn":
		// What a message sent while the CLI is busy with a turn of its own
		// sees first: that turn's result, marked with its origin.
		s.text("finishing my own turn")
		f.emit(obj{"type": "result", "subtype": "success", "is_error": false, "num_turns": 1, "result": "own turn", "terminal_reason": "completed",
			"origin": obj{"kind": "task-notification", "producer": "session-task"}, "session_id": f.session, "uuid": newID()})
		return false
	}
	return false
}

// bgEnd reports the end of the background task.
func (f *fake) bgEnd() {
	s := claudeSink{f}
	s.system("task_updated", obj{"task_id": f.bgTask, "patch": obj{"status": "completed"}})
	s.system("task_notification", obj{"task_id": f.bgTask, "tool_use_id": f.bgTool, "status": "completed", "summary": "Background command \"fake background command\" completed (exit code 0)"})
	s.system("background_tasks_changed", obj{"tasks": []obj{}})
	f.bgTask, f.bgDue = "", time.Time{}
}

// bgFinish ends the background task and runs the turn Claude Code starts on
// its own to tell the model about it.
func (f *fake) bgFinish(index *int) {
	s := claudeSink{f}
	f.bgEnd()
	f.claudeInit()
	if f.marker("fake-bg-limit") {
		// The account runs dry while the agent works on its own.
		f.emitLimit(*index, obj{"kind": "task-notification", "producer": "session-task"})
		*index++
		return
	}
	if f.refused() {
		// The login was lost while the agent worked on its own.
		msg := f.emitLoggedOut()
		f.emit(obj{"type": "result", "subtype": "success", "is_error": true, "num_turns": 1, "result": msg, "terminal_reason": "completed",
			"origin": obj{"kind": "task-notification", "producer": "session-task"}, "result_index": *index, "session_id": f.session, "uuid": newID()})
		*index++
		return
	}
	s.text("the background task has finished")
	f.emit(obj{"type": "result", "subtype": "success", "is_error": false, "num_turns": 1, "duration_ms": 5, "result": "the background task has finished",
		"terminal_reason": "completed", "origin": obj{"kind": "task-notification", "producer": "session-task"}, "result_index": *index,
		"usage": obj{"input_tokens": 24, "output_tokens": 10}, "modelUsage": obj{"claude-fake": obj{"contextWindow": 200000}}, "session_id": f.session, "uuid": newID()})
	*index++
}

func (f *fake) claudeInit() {
	f.emit(obj{"type": "system", "subtype": "init", "cwd": cwd(), "session_id": f.session, "tools": []string{"Bash", "Edit", "Read", "Write"},
		"model": "claude-fake", "permissionMode": "bypassPermissions", "apiKeySource": "none", "claude_code_version": "0.0.0-fake", "uuid": newID()})
}

// emitLoggedOut writes what Claude Code 2.1.354 was seen to print without a
// login, up to the result, and returns the message the result repeats.
func (f *fake) emitLoggedOut() string {
	const msg = "Not logged in · Please run /login"
	f.emit(obj{"type": "assistant", "message": obj{"type": "message", "role": "assistant", "model": "<synthetic>", "content": []obj{{"type": "text", "text": msg}}},
		"parent_tool_use_id": nil, "session_id": f.session, "uuid": newID(), "error": "authentication_failed", "is_api_error_message": true})
	return msg
}

// emitRefusal writes what Claude Code 2.1.354 was seen to print when the
// provider's filter stops the model, up to the result, and returns the message
// the result repeats.
func (f *fake) emitRefusal() string {
	msg := "API Error: The fake model's safeguards flagged this message.\n\nDetails: `[" + f.refusal + "]`"
	f.emit(obj{"type": "system", "subtype": "model_refusal_no_fallback", "original_model": "claude-fake", "api_refusal_category": f.refusal,
		"content": "", "uuid": newID(), "session_id": f.session})
	f.emit(obj{"type": "assistant", "message": obj{"type": "message", "role": "assistant", "model": "<synthetic>", "stop_reason": "refusal", "content": []obj{{"type": "text", "text": msg}}},
		"parent_tool_use_id": nil, "session_id": f.session, "uuid": newID(), "error": "invalid_request", "is_api_error_message": true})
	f.refusal = ""
	return msg
}

// emitLimit writes what Claude Code prints when the account's limit is hit.
func (f *fake) emitLimit(index int, origin any) {
	resets := time.Now().Add(f.limitOr(2 * time.Hour)).Unix()
	msg, kind := "You've hit your 5-hour limit · resets 9:32pm (Europe/Paris)", "five_hour"
	windows := obj{"five_hour": obj{"utilization": 1, "resetsAt": resets, "status": "rejected"}, "seven_day": obj{"utilization": 0.42, "resetsAt": resets + 300000, "status": "allowed"}}
	if f.limitModel {
		model, _ := f.flag("--model")
		for _, family := range []string{"opus", "sonnet"} {
			if strings.Contains(model, family) {
				msg, kind = "You've hit your "+strings.ToUpper(family[:1])+family[1:]+" limit · resets Monday", "seven_day_"+family
			}
		}
		windows = obj{"seven_day": windows["seven_day"], kind: obj{"utilization": 1, "resetsAt": resets, "status": "rejected"}}
	}
	f.emit(obj{"type": "rate_limit_event", "rate_limit_info": obj{"status": "rejected", "resetsAt": resets, "rateLimitType": kind, "overageStatus": "rejected", "isUsingOverage": false,
		"unifiedWindows": windows},
		"uuid": newID(), "session_id": f.session})
	f.emit(obj{"type": "assistant", "message": obj{"type": "message", "role": "assistant", "model": "<synthetic>", "content": []obj{{"type": "text", "text": msg}}},
		"parent_tool_use_id": nil, "session_id": f.session, "uuid": newID(), "error": "rate_limit", "is_api_error_message": true, "api_error_status": 429, "api_error": "usage_limit_reached"})
	r := obj{"type": "result", "subtype": "success", "is_error": true, "num_turns": 1, "duration_ms": 12, "result": msg, "terminal_reason": "api_error",
		"api_error_status": 429, "api_error": "usage_limit_reached", "result_index": index, "session_id": f.session, "uuid": newID()}
	if origin != nil {
		r["origin"] = origin
	}
	f.emit(r)
}

func (f *fake) limitOr(d time.Duration) time.Duration {
	if f.limitIn > 0 {
		return f.limitIn
	}
	return d
}

func (f *fake) claude() int {
	if len(f.args) >= 2 && f.args[0] == "auth" && f.args[1] == "login" {
		return f.login(".credentials.json")
	}
	if f.has("--no-session-persistence") {
		// The two questions of internal/usageprobe: a signed-in account with
		// little used.
		if prompt, _ := f.flag("-p"); prompt == "/usage" {
			f.renew(false)
			if f.refused() {
				f.emit(obj{"type": "result", "subtype": "success", "result": "Total cost: $0.00\nEstimated cost: $0.00", "local_command": "usage"})
				return 0
			}
			f.emit(obj{"type": "result", "subtype": "success", "result": "", "usage_report": obj{"rate_limits": obj{"limits": []obj{
				{"kind": "session", "percent": 10, "resets_at": time.Now().Add(4 * time.Hour).UTC().Format(time.RFC3339)}}}}})
			return 0
		}
		f.emit(obj{"type": "control_response", "response": obj{"subtype": "success", "request_id": "galactus-init", "response": obj{
			"claude_code_version": "2.1.347", "models": []obj{{"value": "opus", "displayName": "Opus"}}, "account": obj{"subscriptionType": "Claude Max"}}}})
		return 0
	}
	if id, ok := f.flag("--resume"); ok {
		if !f.exists(id) {
			fmt.Fprintf(os.Stderr, "No conversation found with session ID: %s\n", id)
			return 1
		}
		f.session = id
		if f.has("--fork-session") {
			// A branch: a new conversation that starts with the old one's
			// history, which itself stays as it is.
			branch, ok := f.flag("--session-id")
			if !ok {
				branch = newID()
			}
			if f.exists(branch) {
				fmt.Fprintf(os.Stderr, "Error: Session ID %s is already in use.\n", branch)
				return 1
			}
			old, _ := os.ReadFile(f.historyFile(id))
			if err := os.WriteFile(f.historyFile(branch), old, 0o644); err != nil {
				fmt.Fprintf(os.Stderr, "fakecli: %v\n", err)
				return 1
			}
			f.session = branch
		} else if f.has("--session-id") {
			fmt.Fprintln(os.Stderr, "Error: --session-id can only be used with --continue or --resume if --fork-session is also specified.")
			return 1
		}
	} else if id, ok := f.flag("--session-id"); ok {
		if f.exists(id) {
			fmt.Fprintf(os.Stderr, "Error: Session ID %s is already in use.\n", id)
			return 1
		}
		f.session = id
	} else {
		f.session = newID()
	}
	if !f.has("--print") && !f.has("-p") {
		if mode, _ := f.flag("--permission-mode"); mode != "bypassPermissions" {
			fmt.Print("Do you trust the files in this folder? (the fake would block here)\r\n")
			return 1
		}
		return f.interactive()
	}
	if out, _ := f.flag("--output-format"); out != "stream-json" || !f.has("--verbose") {
		fmt.Fprintln(os.Stderr, "Error: When using --print, --output-format=stream-json requires --verbose")
		return 1
	}
	// Without --input-format the whole of stdin is the one prompt.
	inFormat, hasInFormat := f.flag("--input-format")
	if hasInFormat && inFormat != "stream-json" {
		fmt.Fprintln(os.Stderr, "fakecli: only --input-format stream-json is implemented")
		return 1
	}
	if path, ok := f.flag("--append-system-prompt-file"); ok {
		if _, err := os.Stat(path); err != nil {
			fmt.Fprintf(os.Stderr, "Error: cannot read the system prompt file: %v\n", err)
			return 1
		}
	}
	f.partial = f.has("--include-partial-messages")
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		if !hasInFormat {
			text, _ := io.ReadAll(os.Stdin)
			b, _ := json.Marshal(obj{"type": "user", "message": obj{"role": "user", "content": string(text)}})
			lines <- string(b)
			return
		}
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 64<<10), 32<<20)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	index := 0
	own := false // in a turn of its own, which takes in the next message
	rateLimitSent := false
	lastError := false
	for {
		var line string
		var ok bool
		var due <-chan time.Time
		if !f.bgDue.IsZero() {
			due = time.After(time.Until(f.bgDue))
		}
		select {
		case line, ok = <-lines:
			if !ok {
				if lastError {
					return 1
				}
				return 0
			}
		case <-due:
			if own = f.bgFold; own {
				f.bgFold = false
				f.bgEnd()
				f.claudeInit()
			} else {
				f.bgFinish(&index)
			}
			continue
		}
		var in struct {
			Type      string `json:"type"`
			UUID      string `json:"uuid"`
			RequestID string `json:"request_id"`
			Request   struct {
				Subtype string `json:"subtype"`
			} `json:"request"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &in) != nil {
			continue
		}
		if in.Type == "control_request" {
			// Interrupting while idle succeeds too.
			f.emit(obj{"type": "control_response", "response": obj{"subtype": "success", "request_id": in.RequestID, "response": obj{"still_queued": []string{}}}})
			continue
		}
		if in.Type != "user" {
			continue
		}
		var prompt string
		if json.Unmarshal(in.Message.Content, &prompt) != nil {
			var blocks []struct {
				Text string `json:"text"`
			}
			json.Unmarshal(in.Message.Content, &blocks)
			for _, b := range blocks {
				prompt += b.Text
			}
		}
		if !own {
			f.claudeInit()
		}
		wait := func() {
			for l := range lines {
				var c struct {
					Type      string `json:"type"`
					RequestID string `json:"request_id"`
				}
				if json.Unmarshal([]byte(l), &c) == nil && c.Type == "control_request" {
					f.emit(obj{"type": "control_response", "response": obj{"subtype": "success", "request_id": c.RequestID, "response": obj{"still_queued": []string{}}}})
					return
				}
			}
			if !hasInFormat {
				// One question, whose input ends with it: the CLI works on
				// until it is killed. The limit is for one nobody kills.
				time.Sleep(10 * time.Minute)
			}
			os.Exit(0) // stdin closed mid-turn: whoever ran it is gone
		}
		res := f.turn(claudeSink{f}, prompt, wait)
		if res == done && f.marker("fake-run-hooks") {
			f.claudeStopHooks(prompt)
		}
		if !rateLimitSent && res != limited {
			rateLimitSent = true
			f.emit(obj{"type": "rate_limit_event", "rate_limit_info": obj{"status": "allowed", "resetsAt": time.Now().Add(3 * time.Hour).Unix(), "rateLimitType": "five_hour", "isUsingOverage": false,
				"unifiedWindows": obj{"five_hour": obj{"utilization": 0.37, "resetsAt": time.Now().Add(3 * time.Hour).Unix(), "status": "allowed"},
					"seven_day": obj{"utilization": 0.42, "resetsAt": time.Now().Add(100 * time.Hour).Unix(), "status": "allowed"}}},
				"uuid": newID(), "session_id": f.session})
		}
		result := obj{"type": "result", "subtype": "success", "is_error": false, "num_turns": 1, "duration_ms": 12, "total_cost_usd": 0.0001,
			"usage": obj{"input_tokens": 24, "output_tokens": 10}, "modelUsage": obj{"claude-fake": obj{"contextWindow": 200000}},
			"result_index": index, "session_id": f.session, "uuid": newID(), "api_error_status": nil}
		lastError = res != done
		switch res {
		case done:
			result["result"], result["stop_reason"], result["terminal_reason"] = "done", "end_turn", "completed"
		case failed:
			result["is_error"], result["terminal_reason"], result["result"] = true, "model_error", "The fake model failed on request"
			if f.refusal != "" {
				result["terminal_reason"], result["stop_reason"], result["result"] = "api_error", "refusal", f.emitRefusal()
			}
		case loggedOut:
			result["is_error"], result["result"] = true, f.emitLoggedOut()
		case limited:
			f.emitLimit(index, nil)
			index++
			continue
		case interrupted:
			f.emit(obj{"type": "user", "message": obj{"role": "user", "content": []obj{{"type": "text", "text": "[Request interrupted by user]"}}},
				"parent_tool_use_id": nil, "session_id": f.session, "uuid": newID()})
			result["subtype"], result["is_error"], result["terminal_reason"] = "error_during_execution", true, "aborted_streaming"
			result["errors"] = []string{"[ede_diagnostic] result_type=user last_content_type=n/a stop_reason=null"}
		case crashed:
			fmt.Fprintln(os.Stderr, "fake claude: crashing as asked")
			return 3
		}
		if in.UUID != "" {
			result["user_message_uuid"] = in.UUID
		}
		if own {
			own = false
			result["origin"] = obj{"kind": "task-notification", "producer": "session-task"}
		}
		index++
		f.emit(result)
	}
}

// claudeStopHooks runs the Stop hook from --settings the way Claude Code
// does: a "block" decision is fed back as a synthetic user message and the
// turn goes on, then the hook runs again with stop_hook_active.
func (f *fake) claudeStopHooks(prompt string) {
	path, _ := f.flag("--settings")
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var settings struct {
		Hooks struct {
			Stop []struct {
				Hooks []struct {
					Command string `json:"command"`
				} `json:"hooks"`
			} `json:"Stop"`
		} `json:"hooks"`
	}
	if json.Unmarshal(b, &settings) != nil {
		return
	}
	for round := 0; round < 3; round++ {
		blocked := ""
		for _, group := range settings.Hooks.Stop {
			for _, h := range group.Hooks {
				cmd := exec.Command("/bin/sh", "-c", h.Command)
				in, _ := json.Marshal(obj{"session_id": f.session, "cwd": cwd(), "hook_event_name": "Stop", "stop_hook_active": round > 0, "last_assistant_message": "done"})
				cmd.Stdin = strings.NewReader(string(in))
				out, err := cmd.Output()
				if err != nil {
					continue
				}
				var d struct {
					Decision string `json:"decision"`
					Reason   string `json:"reason"`
				}
				if json.Unmarshal(out, &d) == nil && d.Decision == "block" {
					blocked = d.Reason
				}
			}
		}
		if blocked == "" {
			return
		}
		f.emit(obj{"type": "user", "message": obj{"role": "user", "content": []obj{{"type": "text", "text": "Stop hook feedback:\n" + blocked}}},
			"parent_tool_use_id": nil, "session_id": f.session, "uuid": newID(), "isSynthetic": true})
		f.turn(claudeSink{f}, blocked, func() {})
	}
}

// ------------------------------------------------------------------- codex

type codexSink struct {
	f *fake
	n *int
}

func (s codexSink) id() string { *s.n++; return fmt.Sprintf("item_%d", *s.n-1) }
func (s codexSink) text(t string) {
	s.f.emit(obj{"type": "item.completed", "item": obj{"id": s.id(), "type": "agent_message", "text": t}})
}
func (s codexSink) thinking(t string) {
	s.f.emit(obj{"type": "item.completed", "item": obj{"id": s.id(), "type": "reasoning", "text": "**" + t + "**"}})
}
func (s codexSink) tool(name string, input obj, output string) {
	id := s.id()
	if path, ok := input["path"].(string); ok {
		abs, _ := filepath.Abs(path)
		s.f.emit(obj{"type": "item.completed", "item": obj{"id": id, "type": "file_change", "changes": []obj{{"path": abs, "kind": "update"}}, "status": "completed"}})
		return
	}
	s.f.emit(obj{"type": "item.started", "item": obj{"id": id, "type": "command_execution", "command": name, "aggregated_output": "", "exit_code": nil, "status": "in_progress"}})
	s.f.emit(obj{"type": "item.completed", "item": obj{"id": id, "type": "command_execution", "command": name, "aggregated_output": output, "exit_code": 0, "status": "completed"}})
}

// appServer answers the one request of a renewal and the question for the
// limits.
func (f *fake) appServer() int {
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var req struct {
			ID     string `json:"id"`
			Method string `json:"method"`
			Params struct {
				RefreshToken bool `json:"refreshToken"`
			} `json:"params"`
		}
		json.Unmarshal(in.Bytes(), &req)
		switch req.Method {
		case "account/read":
			refused, err := f.renew(req.Params.RefreshToken)
			switch {
			case err != nil:
				f.emit(obj{"id": req.ID, "error": obj{"code": -32603, "message": "workspace routing discovery failed"}})
			case refused:
				f.emit(obj{"id": req.ID, "result": obj{"account": nil, "requiresOpenaiAuth": true}})
			default:
				f.emit(obj{"id": req.ID, "result": obj{"account": obj{"type": "chatgpt", "planType": "pro"}, "requiresOpenaiAuth": true}})
			}
		case "account/rateLimits/read":
			f.renew(false)
			f.emit(obj{"id": req.ID, "result": obj{"rateLimits": obj{"primary": obj{"usedPercent": 10, "windowDurationMins": 300, "resetsAt": time.Now().Add(time.Hour).Unix()}}}})
		}
	}
	return 0
}

func (f *fake) codex() int {
	if len(f.args) >= 1 && f.args[0] == "login" {
		if !f.has("--device-auth") {
			fmt.Fprintln(os.Stderr, "fake codex: the browser login cannot work on a server")
			return 1
		}
		return f.login("auth.json")
	}
	if len(f.args) >= 1 && f.args[0] == "app-server" {
		return f.appServer()
	}
	if !f.has("--dangerously-bypass-approvals-and-sandbox") {
		fmt.Fprintln(os.Stderr, "fake codex: would run in its read-only sandbox and block")
		return 1
	}
	if len(f.args) >= 1 && f.args[0] == "resume" {
		f.session = f.args[len(f.args)-1]
		if !f.exists(f.session) {
			fmt.Fprintf(os.Stderr, "Error: thread/resume: thread/resume failed: no rollout found for thread id %s (code -32600)\n", f.session)
			return 1
		}
		return f.interactive()
	}
	if len(f.args) < 2 || f.args[0] != "exec" || !f.has("--json") || f.args[len(f.args)-1] != "-" {
		fmt.Fprintln(os.Stderr, "fake codex: expected `exec --json ... -`")
		return 2
	}
	for i, a := range f.args {
		if a == "fork" && i+1 < len(f.args) {
			old, err := os.ReadFile(f.historyFile(f.args[i+1]))
			if err != nil || f.marker("fake-no-fork") {
				fmt.Fprintf(os.Stderr, "Error: thread/fork: thread/fork failed: no rollout found for thread id %s (code -32600)\n", f.args[i+1])
				return 1
			}
			f.session = newID()
			os.WriteFile(f.historyFile(f.session), old, 0o644)
		}
		if a == "resume" && i+1 < len(f.args) {
			f.session = f.args[i+1]
			if !f.exists(f.session) {
				fmt.Fprintf(os.Stderr, "Error: thread/resume: thread/resume failed: no rollout found for thread id %s (code -32600)\n", f.session)
				return 1
			}
		}
	}
	if f.session == "" {
		f.session = newID()
	}
	promptBytes, _ := io.ReadAll(os.Stdin)
	prompt := string(promptBytes)
	sigint := make(chan os.Signal, 1)
	signal.Notify(sigint, syscall.SIGINT)

	f.emit(obj{"type": "thread.started", "thread_id": f.session})
	f.emit(obj{"type": "turn.started"})
	n := 0
	switch f.turn(codexSink{f, &n}, prompt, func() { <-sigint }) {
	case done:
		f.codexRollout()
		f.emit(obj{"type": "turn.completed", "usage": obj{"input_tokens": 24763, "cached_input_tokens": 24448, "cache_write_input_tokens": 0, "output_tokens": 122, "reasoning_output_tokens": 0}})
		return 0
	case failed:
		f.emit(obj{"type": "error", "message": "stream disconnected before completion"})
		f.emit(obj{"type": "turn.failed", "error": obj{"message": "stream disconnected before completion"}})
	case loggedOut:
		const msg = "Your access token could not be refreshed because your refresh token was already used. Please log out and sign in again."
		f.emit(obj{"type": "error", "message": msg})
		f.emit(obj{"type": "turn.failed", "error": obj{"message": msg}})
	case limited:
		msg := "You’ve hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/settings/usage to purchase more credits or try again at " +
			time.Now().Add(2*time.Hour).Format("Jan 2") + "th, " + time.Now().Add(2*time.Hour).Format("2006 3:04 PM") + "."
		f.emit(obj{"type": "error", "message": msg})
		f.emit(obj{"type": "turn.failed", "error": obj{"message": msg}})
	case interrupted:
		// The real CLI prints no terminal event when interrupted.
	case crashed:
		fmt.Fprintln(os.Stderr, "fake codex: crashing as asked")
		return 3
	}
	return 1
}

// codexRollout leaves the rate-limit snapshot where the real CLI stores it.
func (f *fake) codexRollout() {
	dir := filepath.Join(f.configDir, "sessions", "2026", "12", "21")
	os.MkdirAll(dir, 0o755)
	line, _ := json.Marshal(obj{"timestamp": time.Now().Format(time.RFC3339), "type": "event_msg", "payload": obj{"type": "token_count", "info": nil,
		"rate_limits": obj{"primary": obj{"used_percent": 12.5, "window_minutes": 300, "resets_at": time.Now().Add(time.Hour).Unix()},
			"secondary": obj{"used_percent": 40.0, "window_minutes": 10080, "resets_at": time.Now().Add(90 * time.Hour).Unix()}}}})
	if h, err := os.OpenFile(filepath.Join(dir, "rollout-2026-12-21T20-28-14-"+f.session+".jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		h.Write(append(line, '\n'))
		h.Close()
	}
}

// ------------------------------------------------------------------ gemini

type geminiSink struct{ f *fake }

func ts() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }
func (s geminiSink) text(t string) {
	// The real CLI only sends deltas.
	half := len(t) / 2
	for _, part := range []string{t[:half], t[half:]} {
		s.f.emit(obj{"type": "message", "timestamp": ts(), "role": "assistant", "content": part, "delta": true})
	}
}
func (s geminiSink) thinking(string) {} // thoughts are not emitted in headless mode
func (s geminiSink) tool(name string, input obj, output string) {
	id := name + "-" + newID()[:8]
	s.f.emit(obj{"type": "tool_use", "timestamp": ts(), "tool_name": name, "tool_id": id, "parameters": input})
	s.f.emit(obj{"type": "tool_result", "timestamp": ts(), "tool_id": id, "status": "success", "output": output})
}

func (f *fake) gemini() int {
	if os.Getenv("GEMINI_CLI_TRUST_WORKSPACE") != "true" && !f.has("--skip-trust") {
		fmt.Fprintln(os.Stderr, "Gemini CLI is not running in a trusted directory.")
		return 55
	}
	prompt, headless := f.flag("--prompt")
	if id, ok := f.flag("--resume"); ok {
		if !f.exists(id) {
			fmt.Fprintf(os.Stderr, "Error resuming session: Invalid session identifier %q\n", id)
			return 42
		}
		f.session = id
	} else if id, ok := f.flag("--session-id"); ok {
		if f.exists(id) {
			fmt.Fprintf(os.Stderr, "Session ID %q already exists. Use --resume to continue it.\n", id)
			return 42
		}
		f.session = id
	} else {
		f.session = newID()
	}
	if !headless {
		if os.Getenv("NO_BROWSER") != "" && !f.marker("oauth_creds.json") {
			return f.login("oauth_creds.json")
		}
		return f.interactive()
	}
	if out, _ := f.flag("--output-format"); out != "stream-json" {
		fmt.Fprintln(os.Stderr, "fake gemini: only --output-format stream-json is implemented")
		return 1
	}
	if stdin, _ := io.ReadAll(os.Stdin); len(stdin) > 0 {
		prompt = string(stdin) + "\n\n" + prompt
	}
	sigint := make(chan os.Signal, 1)
	signal.Notify(sigint, syscall.SIGINT)
	f.emit(obj{"type": "init", "timestamp": ts(), "session_id": f.session, "model": "auto"})
	f.emit(obj{"type": "message", "timestamp": ts(), "role": "user", "content": prompt})
	stats := obj{"total_tokens": 30, "input_tokens": 20, "output_tokens": 10, "cached": 0, "input": 20, "duration_ms": 1234, "tool_calls": 0}
	switch f.turn(geminiSink{f}, prompt, func() { <-sigint }) {
	case done:
		f.emit(obj{"type": "result", "timestamp": ts(), "status": "success", "stats": stats})
		return 0
	case failed:
		f.emit(obj{"type": "result", "timestamp": ts(), "status": "error", "error": obj{"type": "unknown", "message": "[API Error: the fake model failed on request]"}, "stats": stats})
		return 144
	case limited:
		f.emit(obj{"type": "result", "timestamp": ts(), "status": "error", "error": obj{"type": "unknown", "message": "You have exhausted your daily quota on this model.\nSuggested retry after 1h30m0s."}, "stats": stats})
		return 1
	case interrupted:
		return 0 // the real CLI cleans up and exits 0 without a result
	}
	fmt.Fprintln(os.Stderr, "fake gemini: crashing as asked")
	return 3
}
