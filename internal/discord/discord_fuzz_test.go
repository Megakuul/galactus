package discord

import (
	"context"
	"fmt"
	"math/rand"
	"regexp"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the DST properties need zones on any host
	"unicode"
	"unicode/utf8"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/core"
)

// ------------------------------------------------------------------ chunk

// content is the non-space text of s with the backticks of fence lines
// removed.
func content(s string, _ bool) string {
	var b strings.Builder
	open := false
	for _, l := range strings.Split(s, "\n") {
		if isFence(l) {
			open = !open
			l = strings.TrimLeft(strings.TrimSpace(l), "`")
		}
		for _, r := range l {
			if !unicode.IsSpace(r) {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// isSubsequence reports whether a's runes appear in b in order (b may hold
// extra text: the language of a reopened fence).
func isSubsequence(a, b string) bool {
	for _, r := range a {
		i := strings.IndexRune(b, r)
		if i < 0 {
			return false
		}
		b = b[i+utf8.RuneLen(r):]
	}
	return true
}

func checkChunksProp(t *testing.T, text string, limit int) {
	t.Helper()
	chunks := chunk(text, limit)
	if strings.TrimRight(text, "\n") == "" {
		if len(chunks) != 0 {
			t.Fatalf("empty text gave %d chunks", len(chunks))
		}
		return
	}
	var joined []string
	for i, c := range chunks {
		if n := dlen(c); n > limit {
			t.Fatalf("chunk %d has %d units, limit %d", i, n, limit)
		}
		if strings.TrimSpace(c) == "" {
			t.Fatalf("chunk %d is empty or only white space (%d bytes)", i, len(c))
		}
		fences := 0
		for _, l := range strings.Split(c, "\n") {
			if isFence(l) {
				fences++
			}
		}
		if fences%2 != 0 && len(chunks) > 1 {
			t.Fatalf("chunk %d has unbalanced fences (%d):\n%s", i, fences, c)
		}
		joined = append(joined, c)
	}
	if got, want := content(strings.Join(joined, "\n"), false), content(text, true); !isSubsequence(want, got) {
		t.Fatalf("content changed by chunking (limit %d):\n got %q\nwant %q", limit, trunc(got), trunc(want))
	}
}

func trunc(s string) string {
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}

var chunkSeeds = []string{
	"",
	"\n\n\n",
	"hello",
	strings.Repeat("word ", 1000),
	strings.Repeat("x", 4500),
	strings.Repeat("🙂", 1500),
	"before\n```go\n" + strings.Repeat("fmt.Println(1)\n", 300) + "```\nafter",
	"```\n" + strings.Repeat("a", 5000) + "\n```",
	"```py\n```\n```\n```",
	"  ```  \ncode\n   ```",
	"```\nunclosed " + strings.Repeat("y\n", 2000),
	"\xff\xfe" + strings.Repeat("\xff", 2500),
	strings.Repeat("á", 1200),
	strings.Repeat("\r\n", 1500) + "x",
	"```\n" + strings.Repeat("🙂", 999) + "\n```",
}

func FuzzChunk(f *testing.F) {
	for i, s := range chunkSeeds {
		f.Add(s, uint16(i*37))
	}
	f.Fuzz(func(t *testing.T, text string, lim uint16) {
		if len(text) > 50000 {
			return
		}
		checkChunksProp(t, text, msgLimit)
		// Small limits reach the edge cases with small inputs.
		checkChunksProp(t, text, 16+int(lim)%200)
	})
}

// Finding: chunk never terminates once it is inside a code block whose
// opening fence line, plus the closing fence, leaves no room in a message:
// every flush reopens the block with that fence and the loop that cuts long
// lines retries forever ("room < 1 { flush(); continue }"). Before it hangs
// it also emits a chunk over the limit. Agent turn text and question text
// go through chunk, so one assistant message starting a fence with a long
// line (minified JSON after the backticks, say) spins the bot's goroutine
// for good.
func TestFindingChunkHangsOnLongFenceLine(t *testing.T) {
	text := "```" + strings.Repeat("l", 1992) + "\ncode\n```"
	done := make(chan []string, 1)
	go func() { done <- chunk(text, msgLimit) }()
	select {
	case chunks := <-done:
		for i, c := range chunks {
			if dlen(c) > msgLimit {
				t.Fatalf("chunk %d has %d units", i, dlen(c))
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("chunk does not terminate")
	}
}

// Finding: chunk can emit an empty message (a leading empty line followed
// by a line that needs a message of its own) or one of nothing but white
// space (carriage returns: the text is split on "\n" only). Discord refuses
// both as empty messages, so the whole post fails.
func TestFindingChunkEmptyOrWhitespaceOnlyMessage(t *testing.T) {
	for _, text := range []string{"\n" + strings.Repeat("0", 2001), strings.Repeat("\r\n", 1000) + "x"} {
		for i, c := range chunk(text, msgLimit) {
			if strings.TrimSpace(c) == "" {
				t.Errorf("chunk %d of %q... is empty or only white space (%d bytes)", i, text[:8], len(c))
			}
		}
	}
}

// Finding: once the text needs more than one message, a line that closes a
// code block and carries text after the backticks ("``` and then...") is
// dropped whole when it does not fit in the current message: the flush
// reopens the block, sees nothing in it and skips the line, text included.
func TestFindingChunkDropsTextAfterClosingFence(t *testing.T) {
	text := "```\nx\n```" + strings.Repeat("y", 2000)
	n := 0
	for _, c := range chunk(text, msgLimit) {
		n += strings.Count(c, "y")
	}
	if n != 2000 {
		t.Fatalf("%d of 2000 characters after the closing fence survive", n)
	}
}

// maxFence is the longest fence line in text, in units.
func maxFence(text string) int {
	n := 0
	for _, l := range strings.Split(text, "\n") {
		if isFence(l) && dlen(strings.TrimSpace(l)) > n {
			n = dlen(strings.TrimSpace(l))
		}
	}
	return n
}

// ------------------------------------------------------------- mentions

// mentionLike is what Discord turns into a notification when it is allowed
// to parse it: @everyone and @here, <@id>, <@!id> and <@&role>. Zero-width
// characters and homoglyphs inside these break them for Discord as well,
// so the real defence is allowed_mentions, which this property checks.
var mentionLike = regexp.MustCompile(`(?i)@(everyone|here)|<@[!&]?\d+>`)

func agentText(r *rand.Rand) string {
	parts := []string{
		"@everyone", "@here", "@Everyone", "<@&123456789>", "<@987654321>", "<@!987654321>", "<@" + testUser + ">",
		"@​everyone", "＠everyone", "@еveryone", "<@​&1>", "<‮@&1>", "`@everyone`", "```\n@here\n```",
		"normal text", "\n", "🙂", "**bold**", "<#123>", "<t:0:R>", "\xff",
	}
	var b strings.Builder
	for range 1 + r.Intn(6) {
		b.WriteString(parts[r.Intn(len(parts))])
		b.WriteByte(' ')
	}
	if r.Intn(8) == 0 {
		// On its own line: a long line that starts with a fence hangs chunk
		// (TestFindingChunkHangsOnLongFenceLine).
		b.WriteString("\n" + strings.Repeat("long @here ", 400))
	}
	return b.String()
}

type outMsg struct {
	where   string
	content string
	allowed *dg.MessageAllowedMentions
}

func (f *fakeAPI) outgoing() []outMsg {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []outMsg
	for _, id := range f.order {
		m := f.msgs[id]
		out = append(out, outMsg{"send " + m.ChannelID, m.Content, m.Mentions})
	}
	for _, e := range f.edits {
		if e.Content != nil {
			out = append(out, outMsg{"edit", *e.Content, e.AllowedMentions})
		}
	}
	for _, r := range f.responses {
		if r.Data != nil && r.Data.Content != "" {
			out = append(out, outMsg{fmt.Sprintf("response type %d", r.Type), r.Data.Content, r.Data.AllowedMentions})
		}
	}
	for _, e := range f.webEdits {
		if e.Content != nil {
			out = append(out, outMsg{"webhook edit", *e.Content, e.AllowedMentions})
		}
	}
	for _, p := range f.followups {
		out = append(out, outMsg{"followup", p.Content, p.AllowedMentions})
	}
	return out
}

func checkMentions(t *testing.T, h *harness) {
	t.Helper()
	for _, m := range h.api.outgoing() {
		if !mentionLike.MatchString(m.content) {
			continue
		}
		a := m.allowed
		if a == nil {
			t.Fatalf("%s carries %q without allowed_mentions (Discord then parses everything):\n%s", m.where, mentionLike.FindString(m.content), trunc(m.content))
		}
		if len(a.Parse) != 0 || len(a.Roles) != 0 {
			t.Fatalf("%s allows parse=%v roles=%v", m.where, a.Parse, a.Roles)
		}
		for _, u := range a.Users {
			if u != testUser {
				t.Fatalf("%s allows mentioning %s", m.where, u)
			}
		}
	}
}

// Agent-controlled text reaches Discord through turns, state details,
// questions, pull requests, deployments and session titles. Whatever it
// contains, nothing the bot sends may notify anyone but the user.
func TestAgentTextNeverPingsProp(t *testing.T) {
	for seed := int64(1); seed <= 40; seed++ {
		r := rand.New(rand.NewSource(seed))
		h := newHarness(t)
		s := h.sessions.sessions["s1"]
		s.Title = agentText(r)
		h.sessions.sessions["s1"] = s
		h.sync()
		ctx := context.Background()
		seq := int64(0)
		next := func() int64 { seq++; return seq }
		if seed%3 == 0 {
			// Quiet hours change which mentions are allowed.
			h.bot.quietC = &quietConfig{From: 0, To: 23*60 + 59, TZ: "UTC"}
		}
		for range 12 {
			switch r.Intn(7) {
			case 0, 1:
				h.bot.handleBus(ctx, ev("s1", next(), core.EventState, map[string]string{"state": "running"}))
				h.bot.handleBus(ctx, ev("s1", next(), core.EventAssistant, map[string]string{"text": agentText(r)}))
				h.bot.handleBus(ctx, ev("s1", next(), core.EventState, map[string]string{"state": "idle"}))
			case 2:
				st := []string{"failed", "limited", "idle"}[r.Intn(3)]
				h.bot.handleBus(ctx, ev("s1", next(), core.EventState, map[string]string{"state": "running"}))
				h.bot.handleBus(ctx, ev("s1", next(), core.EventState, map[string]string{"state": st, "detail": agentText(r)}))
			case 3:
				q := core.Question{ID: fmt.Sprintf("q%d", next()), SessionID: "s1", ProjectID: "proj1", Text: agentText(r)}
				for range r.Intn(4) {
					q.Options = append(q.Options, agentText(r))
				}
				h.inbox.questions[q.ID] = q
				h.bot.handleBus(ctx, core.Message{Topic: core.TopicQuestion, Payload: q})
				if r.Intn(2) == 0 {
					// The user replies; the answer echoes agent text back.
					var rec questionPost
					if ok, _ := h.bot.kvGetJSON(ctx, nsQuestion, q.ID, &rec); ok && len(rec.MessageIDs) > 0 {
						if len(q.Options) > 0 {
							h.bot.onInteraction(h.componentClick(rec.last(), rec.ChannelID, fmt.Sprintf("%s%s:0", cidOption, q.ID)))
						}
					}
				}
			case 4:
				h.bot.handleBus(ctx, core.Message{Topic: core.TopicPullRequest, Payload: core.PullRequestOpened{
					ProjectID: "proj1", SessionID: "s1", PR: core.PullRequest{Number: int(next()), URL: "https://github.com/o/r/pull/1 " + agentText(r), Title: agentText(r)}}})
			case 5:
				h.bot.handleBus(ctx, depMsg(core.Deployment{ID: fmt.Sprintf("d%d", next()), ProjectID: "proj1", ClusterID: "c1", SessionID: "s1",
					Commit: agentText(r), State: core.DeployFailed, Error: agentText(r)}))
			case 6:
				h.bot.onInteraction(h.command("", "status"))
				h.bot.onInteraction(h.command("", "sessions"))
			}
		}
		h.bot.quietC = &quietConfig{}
		h.bot.flushQueued(ctx, testNow.Add(-24*time.Hour))
		checkMentions(t, h)
	}
}

// ------------------------------------------------------------ custom IDs

// Arbitrary custom IDs from interactions (the user's own client sends them)
// never panic and never deploy or roll back without the stored, unexpired
// confirmation of that user.
func FuzzComponentCustomID(f *testing.F) {
	for _, s := range []string{"", "q:o:", "q:o:q1:", "q:o:q1:0", "q:o::0", "q:o:q1:-1", "q:o:q1:99999999999999999999", "q:s:q1", "q:t:q1", "q:m:q1",
		"i:s:", "i:s:proj1:", "i:s::idea1", "i:p:idea1", "c:y:", "c:n:", "c:y:token", "c:y:../../x", "c:y:" + strings.Repeat("A", 5000), "\x00", "q:o:q1:0\x00"} {
		f.Add(s, "0", true)
	}
	f.Fuzz(func(t *testing.T, id, value string, asModal bool) {
		h := newHarness(t)
		h.inbox.questions["q1"] = core.Question{ID: "q1", SessionID: "s1", ProjectID: "proj1", Text: "?", Options: []string{"a"}}
		var i *dg.Interaction
		if asModal && strings.HasPrefix(id, "q:m:") {
			i = &dg.Interaction{ID: "ia", Type: dg.InteractionModalSubmit, GuildID: testGuild, ChannelID: "c",
				Member: &dg.Member{User: &dg.User{ID: testUser}},
				Data:   dg.ModalSubmitInteractionData{CustomID: id, Components: modalRows(value)}}
		} else {
			var vals []string
			if value != "" {
				vals = []string{value}
			}
			i = h.componentClick("m1", "c1", id, vals...)
		}
		h.bot.onInteraction(i)
		h.deploys.mu.Lock()
		defer h.deploys.mu.Unlock()
		if len(h.deploys.requests) != 0 || len(h.deploys.rollbacks) != 0 {
			t.Fatalf("custom ID %q deployed without a confirmation: %v %v", id, h.deploys.requests, h.deploys.rollbacks)
		}
	})
}

// A confirmation is single use, bound to the user who asked for it, and
// expires.
func TestConfirmationTokensProp(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	for iter := 0; iter < 30; iter++ {
		h := newHarness(t)
		h.sync()
		ctx := context.Background()
		token := core.NewID()
		pc := pendingConfirm{UserID: testUser, ProjectID: "proj1", ClusterID: "c1", Action: "deploy", Expires: h.now().Add(time.Minute)}
		if err := h.bot.kvPutJSON(ctx, nsConfirm, token, pc); err != nil {
			t.Fatal(err)
		}
		used := false
		for range 6 {
			user := []string{testUser, "intruder", ""}[r.Intn(3)]
			_, err := h.bot.takeConfirm(ctx, token, user)
			switch {
			case err == nil && (used || user != testUser):
				t.Fatalf("token taken twice or by %q", user)
			case err == nil:
				used = true
			}
			if r.Intn(3) == 0 {
				h.advance(30 * time.Second)
			}
		}
	}
}

// ---------------------------------------------------------- quiet hours

var quietZones = []string{"UTC", "Europe/Berlin", "America/New_York", "America/Santiago", "Australia/Lord_Howe", "Pacific/Apia", "Asia/Kolkata", "America/Havana"}

// flushQuiet's decision, minute by minute around DST changes and midnight:
// the night's flush happens once per quiet period, at the first minute that
// is no longer quiet, and never while quiet or twice for one period.
// (lastEnd may name a wall time that does not exist on a spring-forward
// day; that only matters if it moved the flush, which this checks.)
func clockBack(now time.Time, step time.Duration, loc *time.Location) bool {
	_, a := now.Add(-step).In(loc).Zone()
	_, b := now.In(loc).Zone()
	return b < a
}

func TestQuietHoursFlushOncePerPeriodProp(t *testing.T) {
	r := rand.New(rand.NewSource(11))
	days := []time.Time{
		time.Date(2026, 3, 8, 0, 0, 0, 0, time.UTC), time.Date(2026, 3, 29, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 4, 5, 0, 0, 0, 0, time.UTC), time.Date(2026, 9, 6, 0, 0, 0, 0, time.UTC),
		time.Date(2011, 12, 29, 0, 0, 0, 0, time.UTC),
	}
	problems := 0
	for _, tz := range quietZones {
		if _, err := time.LoadLocation(tz); err != nil {
			t.Fatalf("zone %s: %v", tz, err)
		}
		for range 3 {
			q := quietConfig{From: r.Intn(48) * 30, To: r.Intn(48) * 30, TZ: tz}
			if !q.on() {
				continue
			}
			for _, d := range days {
				var marker time.Time // last flush, as metaQuietFlush
				wasQuiet, seenQuiet := false, false
				const step = 5 * time.Minute
				for now := d.Add(-30 * time.Hour); now.Before(d.Add(30 * time.Hour)); now = now.Add(step) {
					quiet := q.contains(now)
					flushed := false
					if !quiet {
						end := q.lastEnd(now)
						if marker.IsZero() || marker.Before(end) {
							flushed = true
							marker = now
						}
					}
					// The very first evaluation may flush a period before the window.
					first := now.Equal(d.Add(-30 * time.Hour))
					switch {
					case flushed && !first && !(wasQuiet && seenQuiet):
						t.Errorf("%+v: flush at %v without a quiet period just ending", q, now.In(q.loc()))
						problems++
					case !quiet && wasQuiet && !flushed && !clockBack(now, step, q.loc()):
						// When the clock falls back into the hours before
						// the window, the window did not really end.
						t.Errorf("%+v: quiet period ended at %v without a flush", q, now.In(q.loc()))
						problems++
					}
					if problems > 5 {
						t.FailNow()
					}
					seenQuiet = seenQuiet || quiet
					wasQuiet = quiet
				}
			}
		}
	}
}

func FuzzParseHHMM(f *testing.F) {
	for _, s := range []string{"22:30", "7", "07:05", "24:00", "-1", "23:60", "１:00", "+7", "7:", ":30", " 7 : 30 ", "99999999999999999999:0"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		m, err := parseHHMM(s)
		if err != nil {
			return
		}
		if m < 0 || m >= 24*60 {
			t.Fatalf("parseHHMM(%q) = %d", s, m)
		}
		if back, err := parseHHMM(hhmm(m)); err != nil || back != m {
			t.Fatalf("hhmm(%d) = %q does not parse back: %d %v", m, hhmm(m), back, err)
		}
	})
}

// ------------------------------------------------------------ /limit size

func FuzzParseBytesLimit(f *testing.F) {
	for _, s := range []string{"16G", "512M", "8GiB", "1.5g", "0", "-1", "inf", "NaN", "1e30", "16777216T", "0x10", "１６G", "", "G", " 4 G "} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		v, err := parseBytes(s)
		if err != nil {
			return
		}
		up := strings.ToUpper(s)
		if strings.Contains(up, "NAN") || strings.Contains(up, "INF") || strings.Contains(up, "X") || v >= 1<<63 {
			return // TestFindingLimitParseBytesOverflow
		}
		if !utf8.ValidString(s) {
			return
		}
		if humanBytes(v) == "" {
			t.Fatal("empty rendering")
		}
	})
}

// Finding: /limit memory takes "inf", "NaN" and out-of-range sizes and
// turns them into 2^63 bytes (the result of an out-of-range float to uint64
// conversion on amd64), which is then pushed to the node as its limit.
func TestFindingLimitParseBytesOverflow(t *testing.T) {
	for _, s := range []string{"inf", "NaN", "1e30", "16777216T"} {
		if v, err := parseBytes(s); err == nil {
			t.Errorf("parseBytes(%q) = %d, want an error", s, v)
		}
	}
}

// FuzzAgentTextMentions feeds one arbitrary agent text through a turn, a
// failure detail, a question and a pull request title.
func FuzzAgentTextMentions(f *testing.F) {
	for _, s := range []string{"@everyone", "<@&1> <@2> <@!3>", "@here\n```\n@everyone\n```", "＠everyone @​here", strings.Repeat("@here ", 500)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 20000 || maxFence(text)+8 >= msgLimit/2 {
			return // long fences hang chunk: TestFindingChunkHangsOnLongFenceLine
		}
		h := newHarness(t)
		h.sync()
		ctx := context.Background()
		h.bot.handleBus(ctx, ev("s1", 1, core.EventState, map[string]string{"state": "running"}))
		h.bot.handleBus(ctx, ev("s1", 2, core.EventAssistant, map[string]string{"text": text}))
		h.bot.handleBus(ctx, ev("s1", 3, core.EventState, map[string]string{"state": "failed", "detail": text}))
		q := core.Question{ID: "qf", SessionID: "s1", ProjectID: "proj1", Text: text, Options: []string{text}}
		h.inbox.questions[q.ID] = q
		h.bot.handleBus(ctx, core.Message{Topic: core.TopicQuestion, Payload: q})
		h.bot.handleBus(ctx, core.Message{Topic: core.TopicPullRequest, Payload: core.PullRequestOpened{
			ProjectID: "proj1", SessionID: "s1", PR: core.PullRequest{Number: 1, URL: "https://github.com/o/r/pull/1", Title: text}}})
		checkMentions(t, h)
	})
}
