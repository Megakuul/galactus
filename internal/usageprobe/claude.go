package usageprobe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Claude reads plan usage by sending Claude Code's own /usage command in
// print mode. The CLI answers it locally: no model request is made and
// nothing is added to the plan's usage (seen with 2.1.347 against a
// stand-in for Anthropic's API, see the spike).
//
// The numbers are the CLI's, fetched by the CLI with its own login. It
// reuses an answer for about a minute, and when its request fails it prints
// the last answer it saved (up to an hour old) with no marker in print mode,
// so UpdatedAt can be newer than the numbers.
type Claude struct {
	// Bin is the CLI's path; empty means "claude".
	Bin string
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// claudeEnv is the environment of every command here, with the same
// switches as a session's (agent.Claude).
func claudeEnv(acct core.Account) map[string]string {
	return map[string]string{
		"CLAUDE_CONFIG_DIR":       acct.ConfigDir,
		"DISABLE_AUTOUPDATER":     "1",
		"DISABLE_ERROR_REPORTING": "1",
		// Nothing asked here is ever resumed.
		"CLAUDE_CODE_SKIP_PROMPT_HISTORY": "1",
	}
}

func (c Claude) Probe(ctx context.Context, acct core.Account, run Runner) (core.Usage, error) {
	if err := needRunner(run); err != nil {
		return core.Usage{}, err
	}
	argv := []string{binOr(c.Bin, "claude"), "-p", "/usage", "--output-format", "stream-json", "--verbose", "--no-session-persistence"}
	env := claudeEnv(acct)
	// The text form prints reset times in the process's time zone and
	// without a year; UTC makes them unambiguous to read back.
	env["TZ"] = "UTC"
	stdout, stderr, code, err := run.Run(ctx, argv, env, nil)
	if err != nil {
		return core.Usage{}, fmt.Errorf("usageprobe: running claude: %w", err)
	}
	now := nowOr(c.Now)
	u, perr := ParseClaudeUsage(stdout, now)
	if perr != nil && code != 0 && !errors.Is(perr, ErrNotLoggedIn) && notLoggedIn.Match(stderr) {
		return core.Usage{}, fmt.Errorf("usageprobe: claude: %s: %w", excerpt(stderr), ErrNotLoggedIn)
	}
	if perr != nil && code != 0 {
		return core.Usage{}, fmt.Errorf("usageprobe: claude -p /usage exited %d: %s: %w", code, excerpt(append(stderr, stdout...)), perr)
	}
	return u, perr
}

// claudeUsageLine is the part of a stream-json line that carries the answer
// to /usage: an assistant message with the report as text and, for a
// subscription login, as the structured usage_report.
type claudeUsageLine struct {
	Type    string `json:"type"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Result          string                    `json:"result"`
	LocalCommand    string                    `json:"local_command"`
	LocalCommandRun *struct{ Command string } `json:"local_command_run"`
	UsageReport     *claudeUsageReport        `json:"usage_report"`
}

// claudeUsageReport is SDKUsageReport of the Agent SDK reference ("the type
// is experimental: its shape may change").
type claudeUsageReport struct {
	RateLimits *struct {
		Limits []claudeLimit `json:"limits"`
	} `json:"rate_limits"`
}

type claudeLimit struct {
	// Kind is the server's meter kind: session, weekly_all, weekly_scoped.
	Kind     string  `json:"kind"`
	Percent  float64 `json:"percent"`
	ResetsAt *string `json:"resets_at"`
	// Scope says what a weekly_scoped meter is for.
	Scope *struct {
		Model *struct {
			DisplayName string `json:"display_name"`
		} `json:"model"`
	} `json:"scope"`
}

func (l claudeLimit) model() string {
	if l.Kind != "weekly_scoped" || l.Scope == nil || l.Scope.Model == nil {
		return ""
	}
	return strings.TrimSpace(l.Scope.Model.DisplayName)
}

// ParseClaudeUsage reads the output of `claude -p /usage` in stream-json,
// json or text form. now is only used to give the text form's reset times
// (month, day and time, no year) a year.
func ParseClaudeUsage(stdout []byte, now time.Time) (core.Usage, error) {
	u := core.Usage{WindowPercent: -1, WeeklyPercent: -1, UpdatedAt: now}
	var text string
	var report *claudeUsageReport
	answered := false

	sc := bufio.NewScanner(bytes.NewReader(stdout))
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	var plain []string
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var l claudeUsageLine
		if line[0] != '{' || json.Unmarshal(line, &l) != nil {
			plain = append(plain, string(line))
			continue
		}
		switch {
		case l.Type == "assistant" && (l.LocalCommandRun == nil || l.LocalCommandRun.Command == "usage"):
			answered = true
			if l.UsageReport != nil {
				report = l.UsageReport
			}
			if t := claudeText(l.Message.Content); t != "" {
				text = t
			}
		case l.Type == "result":
			answered = true
			if l.UsageReport != nil && report == nil {
				report = l.UsageReport
			}
			if text == "" {
				text = l.Result
			}
		}
	}
	if !answered && len(plain) > 0 {
		answered, text = true, strings.Join(plain, "\n")
	}
	if !answered {
		return core.Usage{}, fmt.Errorf("usageprobe: no answer to /usage in the output of claude: %w", ErrNoData)
	}

	found := false
	// Which kinds of limit the answer names, readable or not: a kind that is
	// missing from an otherwise readable answer is one the plan does not have.
	var hasWindow, hasWeekly bool
	if report != nil && report.RateLimits != nil {
		for _, l := range report.RateLimits.Limits {
			if strings.HasPrefix(l.Kind, "weekly") {
				hasWeekly = true
			} else {
				// The session window, or a kind not known here that may be
				// the window under another name.
				hasWindow = true
			}
			var resets time.Time
			if l.ResetsAt != nil {
				// An unreadable time stays unknown; the percentage still counts.
				resets, _ = time.Parse(time.RFC3339, *l.ResetsAt)
			}
			if claudeSet(&u, l.Kind, l.model(), l.Percent, resets) {
				found = true
			}
		}
	}
	if !found {
		hasWindow, hasWeekly = false, false
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			hasWindow = hasWindow || strings.HasPrefix(line, "Current session")
			hasWeekly = hasWeekly || strings.HasPrefix(line, "Current week")
			m := claudeRow.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			pct, err := strconv.ParseFloat(m[3], 64)
			if err != nil {
				continue
			}
			kind, model := "session", ""
			if m[1] == "week" {
				kind = "weekly_scoped"
				if strings.EqualFold(m[2], "all models") {
					kind = "weekly_all"
				} else {
					model = claudeModelRow(m[2])
				}
			}
			if claudeSet(&u, kind, model, pct, claudeResetTime(m[4], m[5], now)) {
				found = true
			}
		}
	}
	if !found {
		// Three cases print no rows and cannot be told apart in the output:
		// no claude.ai login (or a setup token, which lacks user:profile),
		// a failed request for the plan's usage with nothing saved, and a
		// plan without limits.
		if notLoggedIn.MatchString(text) {
			return core.Usage{}, fmt.Errorf("usageprobe: claude: %s: %w", excerpt([]byte(text)), ErrNotLoggedIn)
		}
		if strings.Contains(text, "Estimated cost:") {
			return core.Usage{}, fmt.Errorf("usageprobe: claude printed a cost summary instead of plan usage, as it does without a claude.ai subscription login or with a token that lacks the user:profile scope: %w", ErrNotLoggedIn)
		}
		return core.Usage{}, fmt.Errorf("usageprobe: claude answered /usage without plan limits (its request for them failed, or the plan has none): %w", ErrNoData)
	}
	u.NoWindow, u.NoWeekly, u.ModelsKnown = !hasWindow, !hasWeekly, true
	return u, nil
}

// claudeModelRow reads the model of a row like "Current week (Sonnet only)",
// "" if the row is for something that is no model.
func claudeModelRow(label string) string {
	name := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(label), "only"))
	if !claudeFamily.MatchString(name) {
		return ""
	}
	return name
}

var claudeFamily = regexp.MustCompile(`(?i)^(opus|sonnet|haiku|fable|mythos)\b`)

// claudeSet stores one limit. The weekly limit of a model stays apart. One of
// something else counts for the account when it is fuller than the weekly
// limit seen so far.
func claudeSet(u *core.Usage, kind, model string, pct float64, resets time.Time) bool {
	if pct < 0 {
		return false
	}
	switch {
	case model != "":
		l := core.ModelLimit{Name: model, Models: core.LimitWords(model), WindowPercent: -1, NoWindow: true, WeeklyPercent: pct, WeeklyResets: resets}
		if !slices.ContainsFunc(u.Models, l.Same) {
			u.Models = append(u.Models, l)
		}
	case kind == "session":
		u.WindowPercent, u.WindowResets = pct, resets
	case strings.HasPrefix(kind, "weekly"):
		// The reset time travels with its percentage, also when unknown.
		if worse(u.WeeklyPercent, pct) {
			u.WeeklyPercent, u.WeeklyResets = pct, resets
		}
	default:
		return false
	}
	return true
}

func claudeText(raw json.RawMessage) string {
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var parts []string
		for _, b := range blocks {
			if b.Type == "text" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// The rows of the text report as 2.1.347 prints them:
//
//	Current session: 37% used · resets Dec 22, 3am (UTC)
//	Current week (all models): 42% used · resets Dec 25, 9:30am (UTC)
//	Current week (Sonnet only): 11% used · resets Dec 25, 9am (UTC)
var claudeRow = regexp.MustCompile(`^Current (session|week)(?: \(([^)]*)\))?: (\d+(?:\.\d+)?)% used(?: · resets (.+?) \(([^)]+)\))?$`)

// claudeResetTime reads "Dec 22, 3am" or "Dec 21, 11:27pm" in the named
// zone. The year is not printed. A reset is at most a few weeks ahead and,
// when the output is read, at most moments behind: of the same date in last,
// this and next year, the first that is not more than a day behind now is
// meant, and it is not believed when it is more than a month ahead. Anything
// else gives the zero time.
func claudeResetTime(s, zone string, now time.Time) time.Time {
	if s == "" || zone == "" {
		return time.Time{}
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.Time{}
	}
	for _, layout := range []string{"Jan 2, 3:04pm", "Jan 2, 3pm"} {
		t, err := time.ParseInLocation(layout, s, loc)
		if err != nil {
			continue
		}
		for _, year := range []int{now.Year() - 1, now.Year(), now.Year() + 1} {
			at := time.Date(year, t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, loc)
			if !at.After(now.Add(-24 * time.Hour)) {
				continue
			}
			if at.Sub(now) > 32*24*time.Hour {
				return time.Time{}
			}
			return at
		}
	}
	return time.Time{}
}
