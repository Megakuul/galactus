package usageprobe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"sort"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Codex reads plan usage in two ways.
//
// Live: `codex app-server` over stdio, request account/rateLimits/read. The
// CLI fetches the numbers with its own login; no model request is made
// (seen with 0.177.4 against a stand-in for the ChatGPT backend).
//
// From disk: the newest rate-limit snapshot in the account's rollout files
// ($CODEX_HOME/sessions/…/rollout-*.jsonl, token_count events), which codex
// writes during every turn. That costs nothing and needs no process, but is
// only as new as the account's last turn. It is used when no Runner is
// given, and when the live read fails and the snapshot is newer than what
// the pool already has.
type Codex struct {
	// Bin is the CLI's path; empty means "codex".
	Bin string
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Home opens an account's config directory for reading rollout files;
	// nil means os.DirFS. Only sessions/**/rollout-*.jsonl is read, never
	// auth.json.
	Home func(configDir string) fs.FS
	// Wait is how long the live read may take before the wrapper gives up;
	// zero means 20 seconds.
	Wait time.Duration
}

// The app-server leaves at end of input without answering what it has read,
// so stdin has to stay open until the answer is there. Runner hands over
// stdin as a whole and waits for the exit, hence this wrapper: it feeds the
// requests through a fifo, copies the CLI's output, and ends the feeder as
// soon as the answer has passed (or after $1 seconds).
const codexWrapper = `d=$(mktemp -d) || exit 97
mkfifo "$d/in" || { rm -rf "$d"; exit 97; }
(cat; exec sleep "$1") <&0 >"$d/in" &
feeder=$!
shift
"$@" <"$d/in" | while IFS= read -r line; do
	printf '%s\n' "$line"
	case $line in *'"id":"galactus-usage"'*) kill "$feeder" 2>/dev/null; break ;; esac
done
kill "$feeder" 2>/dev/null
rm -rf "$d"`

// clientInfo names Galactus truthfully; codex puts the name into the user
// agent of its requests.
const codexRequests = `{"method":"initialize","id":"galactus-init","params":{"clientInfo":{"name":"galactus","title":"Galactus","version":"0"}}}
{"method":"initialized"}
{"method":"account/rateLimits/read","id":"galactus-usage","params":{"excludeResetCreditDetails":true}}
`

func (c Codex) Probe(ctx context.Context, acct core.Account, run Runner) (core.Usage, error) {
	now := nowOr(c.Now)
	var liveErr error
	if run == nil {
		liveErr = fmt.Errorf("%w: no runner given", ErrNotAvailable)
	} else {
		u, err := c.live(ctx, acct, run, now)
		if err == nil {
			return u, nil
		}
		if errors.Is(err, ErrNotLoggedIn) || ctx.Err() != nil {
			return core.Usage{}, err
		}
		liveErr = err
	}

	open := c.Home
	if open == nil {
		open = os.DirFS
	}
	if acct.ConfigDir == "" {
		return core.Usage{}, liveErr
	}
	u, err := CodexRollout(open(acct.ConfigDir))
	if err != nil {
		return core.Usage{}, fmt.Errorf("%w; and no snapshot on disk: %w", liveErr, err)
	}
	// An older snapshot would overwrite newer numbers in the pool.
	if !u.UpdatedAt.After(acct.Usage.UpdatedAt) {
		return core.Usage{}, fmt.Errorf("%w; the snapshot on disk (%s) is not newer than the stored usage: %w", liveErr, u.UpdatedAt.UTC().Format(time.RFC3339), ErrNoData)
	}
	return u, nil
}

func (c Codex) live(ctx context.Context, acct core.Account, run Runner, now time.Time) (core.Usage, error) {
	wait := c.Wait
	if wait <= 0 {
		wait = 20 * time.Second
	}
	argv := []string{"/bin/sh", "-c", codexWrapper, "galactus-usage", fmt.Sprint(int(wait.Seconds()) + 1), binOr(c.Bin, "codex"), "app-server", "-c", "analytics.enabled=false"}
	stdout, stderr, code, err := run.Run(ctx, argv, map[string]string{"CODEX_HOME": acct.ConfigDir}, []byte(codexRequests))
	if err != nil {
		return core.Usage{}, fmt.Errorf("usageprobe: running codex app-server: %w", err)
	}
	u, perr := ParseCodexRateLimits(stdout, now)
	if errors.Is(perr, errNoAnswer) && notLoggedIn.Match(stderr) {
		return core.Usage{}, fmt.Errorf("usageprobe: codex: %s: %w", excerpt(stderr), ErrNotLoggedIn)
	}
	if errors.Is(perr, errNoAnswer) {
		return core.Usage{}, fmt.Errorf("usageprobe: codex app-server (exit %d) did not answer account/rateLimits/read: %s: %w", code, excerpt(stderr), ErrNoData)
	}
	return u, perr
}

var errNoAnswer = errors.New("no answer")

// codexSnapshot is RateLimitSnapshot as the app-server prints it.
type codexSnapshot struct {
	Primary   *codexWindow `json:"primary"`
	Secondary *codexWindow `json:"secondary"`

	// The name of a limit of a single model; the rollout has its ID as well.
	LimitName      *string `json:"limitName"`
	LimitNameSnake *string `json:"limit_name"`
	LimitIDSnake   *string `json:"limit_id"`
}

func (s codexSnapshot) name() string {
	for _, n := range []*string{s.LimitName, s.LimitNameSnake} {
		if n != nil {
			return *n
		}
	}
	return ""
}

func (s codexSnapshot) id() string {
	if s.LimitIDSnake != nil {
		return *s.LimitIDSnake
	}
	return ""
}

// codexWindow covers both spellings: the app-server's camelCase and the
// rollout's snake_case.
type codexWindow struct {
	UsedPercent        *float64 `json:"usedPercent"`
	WindowDurationMins *int64   `json:"windowDurationMins"`
	ResetsAt           *int64   `json:"resetsAt"`

	UsedPercentSnake *float64 `json:"used_percent"`
	WindowMinutes    *int64   `json:"window_minutes"`
	ResetsAtSnake    *int64   `json:"resets_at"`
}

// ParseCodexRateLimits reads the stdout of an app-server session and returns
// the answer to the request with id "galactus-usage".
func ParseCodexRateLimits(stdout []byte, now time.Time) (core.Usage, error) {
	sc := bufio.NewScanner(bytes.NewReader(stdout))
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	for sc.Scan() {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Result *struct {
				RateLimits          *codexSnapshot           `json:"rateLimits"`
				RateLimitsByLimitID map[string]codexSnapshot `json:"rateLimitsByLimitId"`
			} `json:"result"`
			Error *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &msg) != nil || string(msg.ID) != `"galactus-usage"` {
			continue
		}
		if msg.Error != nil {
			if notLoggedIn.MatchString(msg.Error.Message) {
				return core.Usage{}, fmt.Errorf("usageprobe: codex: %s: %w", msg.Error.Message, ErrNotLoggedIn)
			}
			return core.Usage{}, fmt.Errorf("usageprobe: codex could not read the rate limits: %s: %w", excerpt([]byte(msg.Error.Message)), ErrNoData)
		}
		if msg.Result == nil {
			break
		}
		// "codex" is the plan's own limit; the other buckets are limits of
		// single features. rateLimits mirrors it for older servers.
		snap := msg.Result.RateLimits
		if s, ok := msg.Result.RateLimitsByLimitID["codex"]; ok {
			snap = &s
		}
		u := core.Usage{WindowPercent: -1, WeeklyPercent: -1, UpdatedAt: now}
		if snap == nil || !snap.apply(&u) {
			return core.Usage{}, fmt.Errorf("usageprobe: codex answered without a rate-limit window: %w", ErrNoData)
		}
		// The answer lists every window of the plan, so one that is missing
		// does not exist, unless a window came that could not be placed.
		if snap.placed() {
			u.NoWindow, u.NoWeekly = u.WindowPercent < 0, u.WeeklyPercent < 0
		}
		u.ModelsKnown = msg.Result.RateLimitsByLimitID != nil
		for _, id := range slices.Sorted(maps.Keys(msg.Result.RateLimitsByLimitID)) {
			s := msg.Result.RateLimitsByLimitID[id]
			one := core.Usage{WindowPercent: -1, WeeklyPercent: -1}
			if !s.apply(&one) {
				continue
			}
			if s.placed() {
				one.NoWindow, one.NoWeekly = one.WindowPercent < 0, one.WeeklyPercent < 0
			}
			u.Models = append(u.Models, core.CodexLimit(one, id, s.name()).Models...)
		}
		return u, nil
	}
	return core.Usage{}, errNoAnswer
}

// apply stores the snapshot's windows. Codex names a window only by its
// length: six days and more is the weekly allowance (the rule internal/agent
// uses), anything shorter the rolling window. A window without a length
// cannot be placed and is left out.
func (s codexSnapshot) apply(u *core.Usage) bool {
	found := false
	for _, w := range []*codexWindow{s.Primary, s.Secondary} {
		if w == nil {
			continue
		}
		pct, mins, at := w.UsedPercent, w.WindowDurationMins, w.ResetsAt
		if pct == nil {
			pct, mins, at = w.UsedPercentSnake, w.WindowMinutes, w.ResetsAtSnake
		}
		if pct == nil || *pct < 0 || mins == nil || *mins <= 0 {
			continue
		}
		var resets time.Time
		if at != nil && *at > 0 {
			resets = time.Unix(*at, 0)
		}
		if *mins >= 6*24*60 {
			u.WeeklyPercent, u.WeeklyResets = *pct, resets
		} else {
			u.WindowPercent, u.WindowResets = *pct, resets
		}
		found = true
	}
	return found
}

// placed reports whether apply can place every window of the snapshot.
func (s codexSnapshot) placed() bool {
	for _, w := range []*codexWindow{s.Primary, s.Secondary} {
		if w != nil && !(codexSnapshot{Primary: w}).apply(&core.Usage{}) {
			return false
		}
	}
	return true
}

// CodexRollout returns the newest rate-limit snapshot in the rollout files
// under home (an account's CODEX_HOME). UpdatedAt is the time codex recorded
// it, so the caller sees how old it is.
func CodexRollout(home fs.FS) (core.Usage, error) {
	files, err := fs.Glob(home, "sessions/*/*/*/rollout-*.jsonl")
	if err != nil {
		return core.Usage{}, err
	}
	if len(files) == 0 {
		return core.Usage{}, fmt.Errorf("usageprobe: no codex rollout files: %w", ErrNoData)
	}
	// sessions/YYYY/MM/DD/rollout-<timestamp>-<id>.jsonl sorts by start time.
	// A long-running thread started earlier can hold a newer snapshot, so a
	// few of the newest files are compared by the time of their snapshot.
	sort.Sort(sort.Reverse(sort.StringSlice(files)))
	if len(files) > 8 {
		files = files[:8]
	}
	var best core.Usage
	for _, name := range files {
		if u, ok := rolloutSnapshot(home, name); ok && u.UpdatedAt.After(best.UpdatedAt) {
			best = u
		}
	}
	if best.UpdatedAt.IsZero() {
		return core.Usage{}, fmt.Errorf("usageprobe: no rate-limit snapshot in the newest codex rollout files: %w", ErrNoData)
	}
	return best, nil
}

func rolloutSnapshot(home fs.FS, name string) (core.Usage, bool) {
	f, err := home.Open(name)
	if err != nil {
		return core.Usage{}, false
	}
	defer f.Close()
	// The newest snapshot is near the end; a bounded tail is enough.
	const tail = 1 << 20
	if s, ok := f.(io.Seeker); ok {
		if st, err := f.Stat(); err == nil && st.Size() > tail {
			_, _ = s.Seek(-tail, io.SeekEnd)
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, 64<<20))
	if err != nil {
		return core.Usage{}, false
	}
	if len(b) > tail {
		b = b[len(b)-tail:]
	}
	lines := bytes.Split(b, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if !bytes.Contains(lines[i], []byte(`"rate_limits"`)) {
			continue
		}
		var rec struct {
			Timestamp time.Time `json:"timestamp"`
			Payload   struct {
				Type       string         `json:"type"`
				RateLimits *codexSnapshot `json:"rate_limits"`
			} `json:"payload"`
		}
		if json.Unmarshal(lines[i], &rec) != nil || rec.Payload.Type != "token_count" || rec.Payload.RateLimits == nil || rec.Timestamp.IsZero() {
			continue
		}
		u := core.Usage{WindowPercent: -1, WeeklyPercent: -1, UpdatedAt: rec.Timestamp}
		if s := rec.Payload.RateLimits; s.apply(&u) {
			if u = core.CodexLimit(u, s.id(), s.name()); len(u.Models) > 0 {
				continue // of one model; the account's own may be further up
			}
			return u, true
		}
	}
	return core.Usage{}, false
}
