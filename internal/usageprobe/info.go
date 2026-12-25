package usageprobe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Informer asks an account's CLI what it is and what it offers: the plan of
// the login, the CLI's version and the models with their reasoning efforts.
// Like Prober it starts no model turn and reads no credential file; every
// command is an interface of the unmodified CLI.
//
// What was seen, with the versions of the dev shell (2026-12-22):
//
//   - Claude Code 2.1.347, signed in with a subscription: the initialize
//     answer below, with thirteen models, and signed out, with five.
//   - Codex 0.177.4, signed out only: model/list answers with twelve models
//     and account/read with a null account. The signed-in account object is
//     from the schema the CLI generates.
//   - Antigravity 1.5.29, signed out only: `agy models` prints "Fetching
//     available models..." and asks to sign in. The list itself was never
//     seen, so ParseAntigravityModels takes any plain list of lines.
type Informer interface {
	Info(ctx context.Context, acct core.Account, run Runner) (core.AgentInfo, error)
}

// InformerFor returns the informer for a provider that runs the CLI at bin
// (empty: its plain command name). ok is false for a provider that has none.
func InformerFor(kind core.AgentKind, bin string) (Informer, bool) {
	switch kind {
	case core.AgentClaude:
		return Claude{Bin: bin}, true
	case core.AgentCodex:
		return Codex{Bin: bin}, true
	case core.AgentAntigravity:
		return Antigravity{Bin: bin}, true
	}
	return nil, false
}

// ProberFor is For with the CLI's path.
func ProberFor(kind core.AgentKind, bin string) (Prober, bool) {
	switch kind {
	case core.AgentClaude:
		return Claude{Bin: bin}, true
	case core.AgentCodex:
		return Codex{Bin: bin}, true
	case core.AgentAntigravity:
		return Antigravity{Bin: bin}, true
	}
	return For(kind)
}

// ------------------------------------------------------------------ Claude

// claudeInit is the first message of Claude Code's stream-json input
// protocol, the one the Agent SDK sends to learn the commands, models and
// account of a session. The CLI answers it before reading a prompt, and with
// no prompt following it exits without a model request.
const claudeInit = `{"type":"control_request","request_id":"galactus-init","request":{"subtype":"initialize"}}` + "\n"

func (c Claude) Info(ctx context.Context, acct core.Account, run Runner) (core.AgentInfo, error) {
	if err := needRunner(run); err != nil {
		return core.AgentInfo{}, err
	}
	argv := []string{binOr(c.Bin, "claude"), "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--no-session-persistence"}
	env := claudeEnv(acct)
	stdout, stderr, code, err := run.Run(ctx, argv, env, []byte(claudeInit))
	if err != nil {
		return core.AgentInfo{}, fmt.Errorf("usageprobe: running claude: %w", err)
	}
	info, perr := ParseClaudeInit(stdout, nowOr(c.Now))
	if perr != nil {
		return core.AgentInfo{}, fmt.Errorf("usageprobe: claude (exit %d) did not answer the initialize request: %s: %w", code, excerpt(append(stderr, stdout...)), perr)
	}
	return info, nil
}

type claudeInitLine struct {
	Type     string `json:"type"`
	Response struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
		Response  struct {
			Version string `json:"claude_code_version"`
			Models  []struct {
				Value          string   `json:"value"`
				Resolved       string   `json:"resolvedModel"`
				DisplayName    string   `json:"displayName"`
				Description    string   `json:"description"`
				Overflow       bool     `json:"overflow"`
				SupportsEffort bool     `json:"supportsEffort"`
				Efforts        []string `json:"supportedEffortLevels"`
				FastMode       bool     `json:"supportsFastMode"`
				AutoMode       bool     `json:"supportsAutoMode"`
				Adaptive       bool     `json:"supportsAdaptiveThinking"`
			} `json:"models"`
			Account struct {
				Email        string `json:"email"`
				Subscription string `json:"subscriptionType"`
				TokenSource  string `json:"tokenSource"`
				APIProvider  string `json:"apiProvider"`
			} `json:"account"`
		} `json:"response"`
	} `json:"response"`
}

// ParseClaudeInit reads the answer to the initialize request from the
// stream-json output of Claude Code.
func ParseClaudeInit(stdout []byte, now time.Time) (core.AgentInfo, error) {
	sc := bufio.NewScanner(bytes.NewReader(stdout))
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var l claudeInitLine
		if json.Unmarshal(line, &l) != nil || l.Type != "control_response" || l.Response.Subtype != "success" {
			continue
		}
		r := l.Response.Response
		info := core.AgentInfo{CLIVersion: r.Version, Plan: r.Account.Subscription, CheckedAt: now}
		// Signed out the CLI says tokenSource "none" and names no plan.
		info.LoggedIn = r.Account.Subscription != "" || r.Account.Email != "" ||
			(r.Account.TokenSource != "" && r.Account.TokenSource != "none")
		for _, m := range r.Models {
			if m.Value == "" {
				continue
			}
			out := core.Model{ID: m.Value, Name: m.DisplayName, Description: m.Description, Legacy: m.Overflow}
			if m.Resolved != "" && m.Resolved != m.Value {
				out.Resolved = m.Resolved
			}
			if m.Value == "default" {
				// "Default (recommended)" with the model in the description
				// ("Opus 5.5 · For complex work…"): say which model it is.
				out.Default = true
				if name, rest, ok := strings.Cut(m.Description, " · "); ok {
					out.Name, out.Description = name, rest
				}
			}
			if m.SupportsEffort {
				out.Efforts = m.Efforts
			}
			if m.FastMode {
				out.Features = append(out.Features, "fast mode")
			}
			if m.AutoMode {
				out.Features = append(out.Features, "auto mode")
			}
			if m.Adaptive {
				out.Features = append(out.Features, "adaptive thinking")
			}
			info.Models = append(info.Models, out)
		}
		if !info.LoggedIn {
			info.Error = "not signed in"
		}
		return info, nil
	}
	return core.AgentInfo{}, ErrNoData
}

// ------------------------------------------------------------------- Codex

// codexInfoWrapper is codexWrapper for several requests: it ends once $2
// answers whose id starts with "galactus-info-" have passed, in any order.
const codexInfoWrapper = `d=$(mktemp -d) || exit 97
mkfifo "$d/in" || { rm -rf "$d"; exit 97; }
(cat; exec sleep "$1") <&0 >"$d/in" &
feeder=$!
want=$2
shift 2
n=0
"$@" <"$d/in" | while IFS= read -r line; do
	printf '%s\n' "$line"
	case $line in *'"id":"galactus-info-'*)
		n=$((n + 1))
		if [ "$n" -ge "$want" ]; then kill "$feeder" 2>/dev/null; break; fi ;;
	esac
done
kill "$feeder" 2>/dev/null
rm -rf "$d"`

const codexInfoRequests = `{"method":"initialize","id":"galactus-init","params":{"clientInfo":{"name":"galactus","title":"Galactus","version":"0"}}}
{"method":"initialized"}
{"method":"account/read","id":"galactus-info-account","params":{"refreshToken":false}}
{"method":"model/list","id":"galactus-info-models","params":{"limit":200}}
`

func (c Codex) Info(ctx context.Context, acct core.Account, run Runner) (core.AgentInfo, error) {
	if err := needRunner(run); err != nil {
		return core.AgentInfo{}, err
	}
	wait := c.Wait
	if wait <= 0 {
		wait = 20 * time.Second
	}
	argv := []string{"/bin/sh", "-c", codexInfoWrapper, "galactus-info", fmt.Sprint(int(wait.Seconds()) + 1), "2", binOr(c.Bin, "codex"), "app-server", "-c", "analytics.enabled=false"}
	stdout, stderr, code, err := run.Run(ctx, argv, map[string]string{"CODEX_HOME": acct.ConfigDir}, []byte(codexInfoRequests))
	if err != nil {
		return core.AgentInfo{}, fmt.Errorf("usageprobe: running codex app-server: %w", err)
	}
	info, perr := ParseCodexInfo(stdout, nowOr(c.Now))
	if perr != nil {
		return core.AgentInfo{}, fmt.Errorf("usageprobe: codex app-server (exit %d) did not answer model/list: %s: %w", code, excerpt(stderr), perr)
	}
	return info, nil
}

type codexInfoLine struct {
	ID     string `json:"id"`
	Result struct {
		UserAgent string `json:"userAgent"`
		Account   *struct {
			Type     string `json:"type"`
			PlanType string `json:"planType"`
		} `json:"account"`
		Data []struct {
			ID          string `json:"id"`
			Model       string `json:"model"`
			DisplayName string `json:"displayName"`
			Description string `json:"description"`
			Hidden      bool   `json:"hidden"`
			IsDefault   bool   `json:"isDefault"`
			Efforts     []struct {
				Effort string `json:"reasoningEffort"`
			} `json:"supportedReasoningEfforts"`
			DefaultEffort string   `json:"defaultReasoningEffort"`
			Input         []string `json:"inputModalities"`
			SpeedTiers    []string `json:"additionalSpeedTiers"`
		} `json:"data"`
	} `json:"result"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// codexUA finds the CLI's version in the user agent of its initialize
// answer: "galactus/0.177.4 (Linux …)".
var codexUA = regexp.MustCompile(`^[^/\s]+/(\d[\w.+-]*)`)

// ParseCodexInfo reads the answers to account/read and model/list from the
// stdout of an app-server session.
func ParseCodexInfo(stdout []byte, now time.Time) (core.AgentInfo, error) {
	info := core.AgentInfo{CheckedAt: now}
	gotModels, refused := false, false
	sc := bufio.NewScanner(bytes.NewReader(stdout))
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var l codexInfoLine
		if json.Unmarshal(line, &l) != nil {
			continue
		}
		switch l.ID {
		case "galactus-init":
			if m := codexUA.FindStringSubmatch(l.Result.UserAgent); m != nil {
				info.CLIVersion = m[1]
			}
		case "galactus-info-account":
			if a := l.Result.Account; a != nil {
				info.LoggedIn = true
				info.Plan = a.PlanType
				if info.Plan == "" {
					// An API key login has a type and no plan.
					info.Plan = a.Type
				}
			}
		case "galactus-info-models":
			if l.Error != nil && notLoggedIn.MatchString(l.Error.Message) {
				gotModels, refused = true, true
				continue
			}
			if l.Error != nil {
				return core.AgentInfo{}, fmt.Errorf("usageprobe: codex model/list: %s: %w", l.Error.Message, ErrNoData)
			}
			gotModels = true
			for _, m := range l.Result.Data {
				id := m.Model
				if id == "" {
					id = m.ID
				}
				if id == "" || m.Hidden {
					continue
				}
				out := core.Model{ID: id, Name: m.DisplayName, Description: m.Description, Default: m.IsDefault, DefaultEffort: m.DefaultEffort}
				for _, e := range m.Efforts {
					if e.Effort != "" {
						out.Efforts = append(out.Efforts, e.Effort)
					}
				}
				for _, in := range m.Input {
					if in != "text" {
						out.Features = append(out.Features, in+" input")
					}
				}
				for _, tier := range m.SpeedTiers {
					out.Features = append(out.Features, tier+" mode")
				}
				info.Models = append(info.Models, out)
			}
		}
	}
	if !gotModels {
		return core.AgentInfo{}, ErrNoData
	}
	info.LoggedIn = info.LoggedIn && !refused
	if !info.LoggedIn {
		info.Error = "not signed in"
	}
	return info, nil
}

// ------------------------------------------------------------- Antigravity

// agyEfforts are the values of `agy --effort` as the help of 1.5.29 lists
// them. The CLI does not say which model takes which.
var agyEfforts = []string{"none", "low", "medium", "high", "xhigh", "max"}

func (a Antigravity) Info(ctx context.Context, acct core.Account, run Runner) (core.AgentInfo, error) {
	if err := needRunner(run); err != nil {
		return core.AgentInfo{}, err
	}
	argv := []string{binOr(a.Bin, "agy"), "models"}
	stdout, stderr, code, err := run.Run(ctx, argv, map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "true"}, nil)
	if err != nil {
		return core.AgentInfo{}, fmt.Errorf("usageprobe: running agy: %w", err)
	}
	now := nowOr(a.Now)
	all := string(stdout) + "\n" + string(stderr)
	// Seen with 1.5.29 signed out: "Error: Please sign in to view available
	// models. Launch the CLI without arguments to sign in."
	if strings.Contains(all, "sign in") {
		return core.AgentInfo{CheckedAt: now, Error: "not signed in"}, nil
	}
	models := ParseAntigravityModels(stdout)
	if len(models) == 0 {
		return core.AgentInfo{}, fmt.Errorf("usageprobe: agy models (exit %d) listed no model: %s: %w", code, excerpt([]byte(all)), ErrNoData)
	}
	return core.AgentInfo{CheckedAt: now, LoggedIn: true, Models: models, Plan: a.plan(ctx, run)}, nil
}

// TerminalRunner is a Runner that can also run a command on a terminal and
// return what it showed.
type TerminalRunner interface {
	RunTerminal(ctx context.Context, argv []string, env map[string]string) ([]byte, error)
}

// agyPlanScript starts the CLI on the terminal with a status line command of
// ours, the one documented place where it names the plan, and prints
// plan_tier once it is there. No prompt is sent. The rest of what the status
// line gets, the e-mail address too, goes nowhere. Seen with 1.6.2: the plan
// comes some 10 s after the start, also before the first-run questions.
const agyPlanScript = `d=$(mktemp -d) || exit 97
trap 'rm -rf "$d"' EXIT
printf '#!/bin/sh\n{ cat; echo; } | sed -n '"'"'s/.*"plan_tier":"\([^"]*\)".*/\\1/p'"'"' >>"%s/plan"\necho ok\n' "$d" >"$d/line"
chmod +x "$d/line"
"$1" --settings "{\"statusLine\":{\"type\":\"command\",\"command\":\"$d/line\"}}" <&0 &
agy=$!
n=0
while [ ! -s "$d/plan" ] && [ "$n" -lt 30 ] && kill -0 "$agy" 2>/dev/null; do sleep 1; n=$((n + 1)); done
kill "$agy" 2>/dev/null
wait "$agy" 2>/dev/null
printf '\ngalactus-plan=%s=\n' "$(head -n 1 "$d/plan" 2>/dev/null)"`

var agyPlanRe = regexp.MustCompile(`galactus-plan=([^=\r\n]{1,60})=`)

// plan is the account's plan as the CLI names it ("Google AI Pro",
// "Antigravity Starter Quota"), "" if it does not say.
func (a Antigravity) plan(ctx context.Context, run Runner) string {
	tr, ok := run.(TerminalRunner)
	if !ok {
		return ""
	}
	out, err := tr.RunTerminal(ctx, []string{"/bin/sh", "-c", agyPlanScript, "galactus-plan", binOr(a.Bin, "agy")}, map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "true", "TERM": "xterm-256color"})
	if err != nil {
		return ""
	}
	if m := agyPlanRe.FindSubmatch(out); m != nil {
		return strings.TrimSpace(string(m[1]))
	}
	return ""
}

var (
	agyBullet = regexp.MustCompile(`^(?:[-*•·>→✓✔●○]+|\d+[.)])\s+`)
	agyMark   = regexp.MustCompile(`(?i)\s*[\[(](default|current|selected|active)[\])]`)
	agySlug   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]*$`)
	agyCols   = regexp.MustCompile(`\t+|\s{2,}|\s+[-–—:|]\s+`)
)

// ParseAntigravityModels reads the list `agy models` prints. Its layout was
// never seen (see Informer), so this takes what a list of models plausibly
// looks like: one model per line, optionally bulleted or numbered, optionally
// marked as the default, optionally with a name or description in further
// columns. The first column that looks like an identifier is the ID; a line
// without one is used whole, which is still what `--model` is most likely to
// accept. Progress, heading and error lines are skipped.
func ParseAntigravityModels(stdout []byte) []core.Model {
	var out []core.Model
	seen := map[string]bool{}
	for _, raw := range strings.Split(string(stdout), "\n") {
		line := strings.TrimSpace(stripANSI(raw))
		lower := strings.ToLower(line)
		switch {
		case line == "",
			strings.HasSuffix(line, ":"), strings.HasSuffix(line, "..."), strings.HasSuffix(line, "…"),
			strings.HasPrefix(lower, "error"), strings.HasPrefix(lower, "warning"), strings.HasPrefix(lower, "usage"),
			strings.Trim(line, "-=─━ ") == "",
			// A table heading: "ID    NAME".
			line == strings.ToUpper(line) && !strings.ContainsAny(line, "0123456789"):
			continue
		}
		line = agyBullet.ReplaceAllString(line, "")
		m := core.Model{Efforts: agyEfforts}
		if agyMark.MatchString(line) {
			m.Default = true
			line = strings.TrimSpace(agyMark.ReplaceAllString(line, ""))
		}
		cols := agyCols.Split(line, -1)
		for i, c := range cols {
			c = strings.TrimSpace(c)
			if agySlug.MatchString(c) && strings.ContainsAny(c, "-._0123456789") {
				m.ID = c
				rest := append(append([]string{}, cols[:i]...), cols[i+1:]...)
				for _, r := range rest {
					if r = strings.TrimSpace(r); r == "" {
						continue
					} else if m.Name == "" {
						m.Name = r
					} else if m.Description == "" {
						m.Description = r
					}
				}
				break
			}
		}
		if m.ID == "" {
			m.ID, m.Name = line, line
		}
		if seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		out = append(out, m)
	}
	return out
}

var ansiSeq = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")

func stripANSI(s string) string { return ansiSeq.ReplaceAllString(s, "") }
