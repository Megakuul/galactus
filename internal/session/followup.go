package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/usageprobe"
)

// Follow-up (decision D112): nothing the user asked for gets stuck in a
// session that merely stopped. Once a minute the sessions at rest are looked
// at, and
//
//   - an answer to a question that its agent has not read is sent to it,
//     whatever the settings say: agents ask with --no-wait and end their turn,
//   - a session that has been at rest for a while is told once to compare what
//     was asked for with what is there, to do what is missing, and to file
//     questions it only wrote down. It ends with a verdict (parseVerdict),
//   - one that failed, that restarts of galactusd cut off or that waits for a
//     machine or service that is down is told to go on. Things go down and
//     come back, so this is tried for about a day (maxRetries) and is no
//     reason to ask the user (decision D132),
//   - one whose provider does not support turns nobody asked for is looked at
//     by another agent, which takes over if something is left (standin.go),
//   - one that built without some pictures, because the quota was used up or
//     Google had no capacity, is told to make them once that is possible
//     (pictures.go),
//   - one that ended with a question it did not file gets it filed by Galactus
//     when no check has it done soon: its account is switched off or at a
//     limit, or it calls itself done all the same (decision D166),
//   - and one that is still not done after maxFollowUps checks, or after all
//     these tries, gets a question filed in its name, so that the user hears
//     of it.
//
// The count starts again with every message and answer of the user. A turn the
// user interrupted, a pause and a usage limit are left alone.

var (
	// followPoll is how often sessions at rest are looked at; 0 leaves it to
	// the caller (tests).
	followPoll  = time.Minute
	followStart = 30 * time.Second
	// backgroundQuiet is how long work an agent left running may say nothing
	// before the session is checked like one at rest: it may never end.
	backgroundQuiet = 30 * time.Minute
)

const (
	followKey = "followup" // the settings, in kvNamespace
	// followSinceKey holds when answers began to be tracked. Earlier ones may
	// have been read without a record of it.
	followSinceKey = "followup-since"
	maxFollowUps   = 3
	// maxRetries bounds the turns after something went down: about a day with
	// the default wait.
	maxRetries = 12
	// maxChecking is how many sessions are checked at a time: each is an
	// agent process on the control plane.
	maxChecking = 2

	// askSoon is how long a question an agent only wrote down may wait for the
	// check that has it filed. Later than that Galactus files it itself.
	askSoon = 30 * time.Minute
	// maxTells bounds the checks that name something that may be a question.
	maxTells = 3

	followGoOn  = "Go on"
	followLeave = "Leave it as it is"
)

// followWaits are the waits before each check, in FollowUpSettings.WaitMinutes.
// The last one is also the wait between all further retries.
var followWaits = [maxFollowUps]int{1, 3, 12}

// followRecord is what was done about a session since the user's last word.
type followRecord struct {
	// Rounds counts the checks of a session that ended its turn properly,
	// Retries the turns in a row because something had gone down.
	Rounds int `json:"rounds,omitempty"`
	// Told are the passages that may ask the user something and that a check
	// has named to the agent, Tells how many checks did.
	Told    []string  `json:"told,omitempty"`
	Tells   int       `json:"tells,omitempty"`
	Retries int       `json:"retries,omitempty"`
	At      time.Time `json:"at,omitzero"` // when the last of them was sent
	// Question was filed in the session's name when these were used up.
	Question string `json:"question,omitempty"`
	// Left: the user said to leave the session as it is.
	Left bool `json:"left,omitempty"`
	// Look is what another agent found (standin.go).
	Look *lookRecord `json:"look,omitempty"`
}

// untold says how sure it is that a message asks something the agent was not
// told about yet. One that was told, and still says it is done, has settled
// what it was told, and nothing else. What it says about choices of its own
// is then taken for its answer.
func (rec *followRecord) untold(said string) asking {
	most := askingNot
	_, _, all := readAsked(said)
	for _, p := range all {
		if p.how > most && !slices.Contains(rec.Told, p.key) && (p.how > askingHint || rec.Tells == 0 || !ownChoice(p.key)) {
			most = p.how
		}
	}
	return most
}

func (rec *followRecord) tell(said string) {
	_, _, all := readAsked(said)
	if len(all) == 0 {
		return
	}
	rec.Tells++
	for _, p := range all {
		if !slices.Contains(rec.Told, p.key) {
			rec.Told = append(rec.Told, p.key)
		}
	}
}

type followUps struct {
	wake chan struct{}
	mu   sync.Mutex // one look at a time
	// pastMu guards pasts and looks, by session.
	pastMu sync.Mutex
	pasts  map[string]followPast
	looks  map[string]bool // another agent is looking at it (standin.go)
}

func newFollowUps() *followUps {
	return &followUps{wake: make(chan struct{}, 1), pasts: map[string]followPast{}, looks: map[string]bool{}}
}

// followPast is what a session's events say. It holds while nothing happens
// in it.
type followPast struct {
	at      time.Time // Session.UpdatedAt
	asked   bool
	stopped bool   // the last turn was interrupted, by the user or because they are blocked
	failure string // why the last turn failed or was cut off
	prompt  string // the last message
	said    string // the agent's last words
	verdict followVerdict
	left    string
	judged  time.Time // when the verdict was given
	// undelivered is the work Galactus sees that is not delivered, "" if there
	// is none or nobody needs to know.
	undelivered string
	looked      bool // undelivered was looked for
	// unchecked is why "done" does not count yet: nobody but the agent itself
	// has checked the work (work.go).
	unchecked string
}

type followVerdict string

const (
	verdictDone    followVerdict = "done"
	verdictWaiting followVerdict = "waiting"
	verdictOpen    followVerdict = "open"
	verdictDown    followVerdict = "down" // something the rest needs is not up
)

const verdictPrefix = "requirements:"

// parseVerdict finds the line a check asks the agent to end with.
func parseVerdict(text string) (v followVerdict, left string, ok bool) {
	for line := range strings.Lines(text) {
		line = strings.Trim(line, " \t\r\n*_`>-#")
		if len(line) < len(verdictPrefix) || !strings.EqualFold(line[:len(verdictPrefix)], verdictPrefix) {
			continue
		}
		rest := strings.TrimLeft(line[len(verdictPrefix):], " *_`")
		for _, c := range []followVerdict{verdictDone, verdictWaiting, verdictOpen, verdictDown} {
			if len(rest) >= len(c) && strings.EqualFold(rest[:len(c)], string(c)) {
				v, left, ok = c, strings.TrimLeft(rest[len(c):], " -:–—*_`"), true
			}
		}
	}
	return v, left, ok
}

// onlyVerdict reports whether a message is only the verdict of a check.
func onlyVerdict(text string) bool {
	_, _, ok := parseVerdict(text)
	return ok && !strings.Contains(strings.TrimSpace(text), "\n")
}

func readFollowPast(events []core.Event) followPast {
	var p followPast
	for _, e := range events {
		var d struct {
			Text   string            `json:"text"`
			State  core.SessionState `json:"state"`
			Detail string            `json:"detail"`
			Parent string            `json:"parent_tool_use_id"`
		}
		if json.Unmarshal(e.Data, &d) != nil || d.Parent != "" {
			continue
		}
		switch e.Kind {
		case core.EventUser:
			p.asked, p.stopped, p.failure, p.said = true, false, "", ""
			p.prompt = d.Text
		case core.EventAssistant:
			if onlyVerdict(d.Text) && p.said != "" {
				p.said += "\n\n" + d.Text // a verdict by itself: what it is about came before
			} else {
				p.said = d.Text
			}
			if v, left, ok := parseVerdict(d.Text); ok {
				p.verdict, p.left, p.judged = v, left, e.Time
			}
		case core.EventState:
			switch {
			case d.State == core.SessionIdle && (d.Detail == interruptedDetail || d.Detail == blockedDetail):
				p.stopped = true
			case d.State == core.SessionFailed && d.Detail != "":
				p.failure = d.Detail
			case strings.HasPrefix(d.Detail, shutdownDetail) || strings.HasPrefix(d.Detail, crashDetail):
				p.failure = "Galactus went down while you were working."
			}
		}
	}
	return p
}

func (m *Manager) followPastOf(ctx context.Context, s core.Session) (followPast, error) {
	m.follow.pastMu.Lock()
	p, ok := m.follow.pasts[s.ID]
	m.follow.pastMu.Unlock()
	if ok && p.at.Equal(s.UpdatedAt) {
		return p, nil
	}
	events, err := m.deps.Store.EventsOfKinds(ctx, s.ID, core.EventUser, core.EventState, core.EventAssistant)
	if err != nil {
		return p, err
	}
	p = readFollowPast(events)
	p.at = s.UpdatedAt
	if p.verdict == verdictDone || !usageprobe.Unattended(s.Agent) {
		p.undelivered, p.looked = m.undelivered(ctx, s), true
	}
	if p.verdict == verdictDone {
		meta, err := m.loadMeta(ctx, s.ID)
		if err == nil {
			p.unchecked, err = m.unfinished(ctx, s, meta)
		}
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			m.log.Warn("session: whether the work was checked cannot be told", "session", s.ID, "err", err)
			p.unchecked = "whether the work was checked cannot be told: " + err.Error()
		}
	}
	m.follow.pastMu.Lock()
	m.follow.pasts[s.ID] = p
	m.follow.pastMu.Unlock()
	return p, nil
}

var (
	// A question mark inside of an address is none.
	questionMark = regexp.MustCompile(`\?($|[^\w=&/%])`)
	listLine     = regexp.MustCompile(`^\s*([-*+•]|\(?\w{1,2}[.):])\s`)
	inlineCode   = regexp.MustCompile("`[^`\n]*`")

	// These decide only together with a place in the message, see askedIn.
	endsAsking = regexp.MustCompile(`\?[\s*_)"'”“»]*$`)
	advice     = regexp.MustCompile(`(?i)^[\s*_>(]*(i('d|’d| would| recommend| suggest| prefer| lean)|my (recommendation|suggestion|advice|pick)|recommend|` +
		`ich (würde|empfehle|rate|schlage)|mein(e)? (empfehlung|vorschlag))`)
	adviceAfter = regexp.MustCompile(`(?i)\?[\s*_)"'”]+(i('d|’d| would| recommend| suggest| prefer)|my (recommendation|suggestion|pick)|ich (würde|empfehle)|meine empfehlung)`)
	addressed   = regexp.MustCompile(`(?i)(^|[^\pL])(you|your|should|shall|or|want|which|du|dir|dein\pL*|sie|ihnen|soll|sollen|oder|möchtest|welche\pL*)($|[^\pL])`)

	// choice and musing tell a question that wants a decision from the kind a
	// text answers itself ("How do you use it?").
	choice = regexp.MustCompile(`(?i)(^|[^\pL])(should|shall|want|would you|prefer|or|soll|sollen|möcht\pL*|willst|wollen|oder)($|[^\pL])`)
	musing = regexp.MustCompile(`(?i)(^|[.!?]\s+|\n)[\s*_#]*(why|how|what happens|what if|warum|wieso|wie|was passiert)[^.!?]*\?[\s*_)"'”“»]*$`)

	// request is a decision asked for in so many words without a question mark.
	request = regexp.MustCompile(`(?i)(^|[.!:;,]\s+|\n)[*_\s]*((so |then |please |just )?tell me (which|what|whether|if you|how you)|(please )?let me know (which|whether|what you|if you (want|prefer))|` +
		`please (choose|pick|decide|confirm)|i (still )?need (a|your) (decision|choice|answer|approval|confirmation)|` +
		`(that|this|it|the choice|the decision)( is|'s) (up to you|yours|your (call|decision|choice)|for you to decide)|` +
		`(bitte )?sag(en sie)? mir(,)? (welche|was|ob|wie)|bitte (wähle|entscheide|bestätige)|du musst (noch |das )*(selbst )?(entscheiden|wählen)|` +
		`(das|die entscheidung|die wahl) (ist|liegt) (deine (entscheidung|wahl)|bei dir)|ich brauche (noch )?(eine|deine) (entscheidung|antwort|wahl))`)
	// hint is any word of choosing. It says little: enough to ask the agent
	// once more, never enough to ask the user.
	hint = regexp.MustCompile(`(?i)(^|[^\pL])(tell me|let me know (wh|how)|choos|chose|choice|pick|decid|decision|prefer|up to you|your call|approv|confirm|` +
		`wait(ing)? for you|undecided|open (question|point|issue)|(still|remains?|left) open|to be (settled|agreed|clarified)|your (answer|input|feedback|word)|` +
		`entsch(ei|ie)d|noch offen|offene (frage|punkt)|(zu|noch) klären|geklärt werden|deine (antwort|rückmeldung)|wähl|auswahl|wahl($|[^\pL])|bestätig|sag mir|bescheid|bei dir|warte auf d)`)
)

// asking is how sure it is that a message asks the user something.
type asking int

const (
	askingNot asking = iota
	// askingHint: it speaks of choosing. Only its agent can tell.
	askingHint
	// askingMaybe: there is a question in it, maybe a figure of speech. The
	// agent is asked; if nobody is going to ask it, the user is.
	askingMaybe
	// askingLikely: it asks for a choice and goes on with other text, which
	// describes the choices or is the answer. The agent is asked, unless that
	// is days away.
	askingLikely
	// askingSure: it ends with a question, also with the choices or the
	// agent's advice below it, or asks for a decision in so many words.
	askingSure
)

var (
	sentenceEnd = regexp.MustCompile(`[.!?;:]\s+|\n`)
	// chose is a choice the agent says it made itself.
	chose = regexp.MustCompile(`(?i)(^|[^\pL])((i|we)(['’]ve| have)?( \pL+)? (picked|chose|chosen|decided|confirmed|preferred|approved)|` +
		`(ich|wir) habe?n?( \S+){0,6} (gewählt|ausgewählt|entschieden|bestätigt)|(gewählt|ausgewählt|entschieden|bestätigt) habe?n? (ich|wir))($|[^\pL])`)
	toUser = regexp.MustCompile(`(?i)(^|[^\pL])(you|your|yours|users?|du|dir|dich|dein\pL*|sie|ihnen|ihre?|nutzer\pL*)($|[^\pL])`)
)

// ownChoice reports whether all a passage says of choosing is what the agent
// chose itself.
func ownChoice(text string) bool {
	for _, sentence := range sentenceEnd.Split(text, -1) {
		if hint.MatchString(sentence) && (!chose.MatchString(sentence) || toUser.MatchString(sentence)) {
			return false
		}
	}
	return true
}

// passage is a paragraph that may ask the user something.
type passage struct {
	key string // its words, to know it again
	how asking
}

// askedIn is what a message may ask of the user, from there to its end, or "".
// The verdict of a check is no part of what is said, nor is code.
func askedIn(text string) (string, asking) {
	asked, how, _ := readAsked(text)
	return asked, how
}

func readAsked(text string) (string, asking, []passage) {
	var all []passage
	var paragraphs []string
	open, code := false, false
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, " \t\r\n")
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			code, open = !code, false
			continue
		}
		if _, _, verdict := parseVerdict(line); code || verdict || strings.Trim(line, " \t-*_") == "" {
			open = false
			continue
		}
		if open {
			paragraphs[len(paragraphs)-1] += "\n" + line
		} else {
			paragraphs = append(paragraphs, line)
		}
		open = true
	}
	from, how, atEnd := 0, askingNot, true
	for i := len(paragraphs) - 1; i >= 0; i-- {
		p := inlineCode.ReplaceAllString(paragraphs[i], "x")
		rest := func() string { return strings.TrimSpace(strings.Join(paragraphs[i:], "\n\n")) }
		head, choices := p, false // a list right below belongs to the question
		for {
			cut := strings.LastIndexByte(head, '\n')
			if cut < 0 || !listLine.MatchString(head[cut+1:]) || questionMark.MatchString(head[cut+1:]) {
				break
			}
			head, choices = head[:cut], true
		}
		last := i == len(paragraphs)-1 && !choices
		switch {
		case request.MatchString(p),
			atEnd && endsAsking.MatchString(head) && (last || addressed.MatchString(head)),
			atEnd && adviceAfter.MatchString(head) && addressed.MatchString(head):
			return rest(), askingSure, nil
		}
		this := askingNot
		switch {
		case endsAsking.MatchString(head) && choice.MatchString(head) && !musing.MatchString(head):
			this = askingLikely
		case questionMark.MatchString(p):
			this = askingMaybe
		case hint.MatchString(p):
			this = askingHint
		}
		if this != askingNot {
			all = append(all, passage{key: strings.ToLower(strings.Join(strings.Fields(paragraphs[i]), " ")), how: this})
		}
		if this > how || this == how && this > askingHint {
			from, how = i, this
		}
		atEnd = atEnd && (advice.MatchString(p) || onlyList(p))
	}
	if how == askingNot {
		return "", how, nil
	}
	return strings.TrimSpace(strings.Join(paragraphs[from:], "\n\n")), how, all
}

func onlyList(p string) bool {
	for line := range strings.Lines(p) {
		if !listLine.MatchString(line) {
			return false
		}
	}
	return true
}

func mayAsk(text string) bool { return asks(text, askingHint) }

func asks(text string, atLeast asking) bool {
	_, how := askedIn(text)
	return how >= atLeast
}

// ---------------------------------------------------------------- settings

func (m *Manager) followSettings(ctx context.Context) (core.FollowUpSettings, error) {
	set := core.DefaultFollowUpSettings
	b, err := m.deps.Store.KVGet(ctx, kvNamespace, followKey)
	if errors.Is(err, core.ErrNotFound) {
		return set, nil
	}
	if err != nil {
		return set, err
	}
	if err := json.Unmarshal(b, &set); err != nil {
		return set, fmt.Errorf("session: stored follow-up settings: %w", err)
	}
	return set, nil
}

// ConfigureFollowUps stores the settings and applies them at once.
func (m *Manager) ConfigureFollowUps(ctx context.Context, set core.FollowUpSettings) error {
	if err := set.Validate(); err != nil {
		return err
	}
	b, err := json.Marshal(set)
	if err != nil {
		return err
	}
	if err := m.deps.Store.KVPut(ctx, kvNamespace, followKey, b); err != nil {
		return err
	}
	m.wakeFollowUps()
	return nil
}

func (m *Manager) wakeFollowUps() {
	select {
	case m.follow.wake <- struct{}{}:
	default:
	}
}

// FollowUpStatus says for every session at rest what happens next.
func (m *Manager) FollowUpStatus(ctx context.Context) (core.FollowUpStatus, error) {
	out := core.FollowUpStatus{Sessions: []core.FollowUp{}}
	var err error
	if out.Settings, err = m.followSettings(ctx); err != nil {
		return out, err
	}
	v, err := m.survey(ctx)
	if err != nil {
		return out, err
	}
	since, err := m.followSince(ctx)
	if err != nil {
		return out, err
	}
	for _, s := range v.sessions {
		st, err := m.standing(ctx, v, s, out.Settings, since)
		if err != nil {
			return out, err
		}
		if st.State == "" || st.State == core.FollowUpOff {
			why, err := m.Stuck(ctx, s)
			if err != nil {
				return out, err
			}
			if why != "" {
				st.State, st.Reason, st.NeedsUser = core.FollowUpOff, why, true
			}
		}
		if st.State != "" {
			out.Sessions = append(out.Sessions, st.FollowUp)
		}
	}
	return out, nil
}

func (m *Manager) followSince(ctx context.Context) (time.Time, error) {
	b, err := m.deps.Store.KVGet(ctx, kvNamespace, followSinceKey)
	if err == nil {
		var t time.Time
		err = t.UnmarshalText(b)
		return t, err
	}
	if !errors.Is(err, core.ErrNotFound) {
		return time.Time{}, err
	}
	now := time.Now()
	b, err = now.MarshalText()
	if err != nil {
		return now, err
	}
	return now, m.deps.Store.KVPut(ctx, kvNamespace, followSinceKey, b)
}

// ---------------------------------------------------------------- deciding

type followAct int

const (
	followNothing  followAct = iota
	followAnswers            // send what the user answered
	followDrop               // the user said to leave it
	followCheck              // the next check, or go on after a failure
	followTell               // file a question in its name
	followPictures           // tell it to make the pictures that were missing
	followLook               // have another agent look at it (standin.go)
)

// standing is where a session is and what to do about it once At has come.
type standing struct {
	core.FollowUp
	act     followAct
	rec     followRecord
	past    followPast
	line    []string
	answers []core.Question
	open    int          // unanswered questions
	standIn core.Account // who looks at it or takes it over, for followLook and followPictures
	// alone: nobody may look at it, which pictures do not wait for.
	alone bool
	// down: it stopped because something went down, not because it was done
	// or did not get further.
	down bool
	// unasked: it is not told to check itself, by a setting or its provider's
	// terms, and not because something is wrong with it.
	unasked bool
	// halted: the user it works for or its project is out of use, or the user
	// stopped it. Nobody is asked anything about it.
	halted bool
	// held: a usage limit of its account puts the next step off for longer
	// than a question may wait. The usual wait between checks does not count.
	held bool
	// wrote: it is told to the user for the question in its last message.
	wrote bool
	// stuck: its account cannot go on until the user does something.
	stuck bool
}

// standing says where a session is, with the pictures it still waits for.
func (m *Manager) standing(ctx context.Context, v survey, s core.Session, set core.FollowUpSettings, since time.Time) (standing, error) {
	st, err := m.standingWork(ctx, v, s, set, since)
	if err != nil || st.State == "" || st.rec.Left {
		return st, err
	}
	now := time.Now()
	if (st.State != core.FollowUpOff || st.alone) && set.Enabled {
		if st, err = m.standingPictures(ctx, s, st, now); err != nil {
			return st, err
		}
	}
	if st.wroteQuestion(s, now) {
		// The user has to hear of a decision it only wrote down, whatever
		// becomes of the session.
		last := s.UpdatedAt
		if st.rec.At.After(last) {
			last = st.rec.At
		}
		st.wrote = true
		st.State, st.act, st.Reason = core.FollowUpScheduled, followTell, "you are asked what it wants to know"
		st.At = last.Add(time.Duration(set.WaitMinutes) * time.Minute)
		return st, nil
	}
	if st.stuck && st.open == 0 && s.State != core.SessionFailed {
		m.needsUser(ctx, s, &st)
	}
	return st, nil
}

// wroteQuestion reports whether its last message ends with a question that is
// not filed and that no check is going to have filed soon.
func (st *standing) wroteQuestion(s core.Session, now time.Time) bool {
	least := askingSure
	if st.unasked || st.alone || st.stuck {
		least = askingMaybe // no check is going to settle it
	} else if st.State == core.FollowUpDone && st.rec.untold(st.past.said) >= askingMaybe {
		least = askingMaybe // something new came up in every check
	} else if st.held && (st.act == followCheck || st.act == followLook) {
		least = askingLikely // one does, but its account is at a limit for long
	}
	if st.halted || st.open > 0 || len(st.answers) > 0 || st.rec.Question != "" ||
		s.State == core.SessionFailed || st.past.failure != "" || !asks(st.past.said, least) {
		return false
	}
	switch st.act {
	case followNothing:
		return st.State == core.FollowUpDone || st.State == core.FollowUpOff
	case followPictures:
		return true
	case followCheck, followLook:
		return st.At.Sub(now) > askSoon
	}
	return false
}

// needsUser marks a session at rest whose account cannot go on, if something
// of what was asked for is still to come.
func (m *Manager) needsUser(ctx context.Context, s core.Session, st *standing) {
	if !st.past.looked {
		st.past.undelivered, st.past.looked = m.undelivered(ctx, s), true
		m.follow.pastMu.Lock()
		if p, ok := m.follow.pasts[s.ID]; ok && p.at.Equal(st.past.at) {
			m.follow.pasts[s.ID] = st.past
		}
		m.follow.pastMu.Unlock()
	}
	switch {
	case len(st.answers) > 0:
		st.Reason += ", so your answer does not reach it"
	case st.past.failure != "":
		st.Reason += ", and its last turn was cut off"
	case st.past.undelivered != "":
		st.Reason += ", and its work is not delivered: " + clip(st.past.undelivered, 200)
	case !st.rec.At.IsZero() && st.past.judged.After(st.rec.At) && st.past.verdict != verdictDone:
		st.Reason += ", and it is not done"
		if st.past.left != "" {
			st.Reason += ": " + clip(st.past.left, 200)
		}
	default:
		return // nothing is known to be left
	}
	st.NeedsUser = true
}

// standingWork decides from everything but git; State is empty for a session
// that is at work, or stopped in a way its state tells.
func (m *Manager) standingWork(ctx context.Context, v survey, s core.Session, set core.FollowUpSettings, since time.Time) (standing, error) {
	st := standing{FollowUp: core.FollowUp{SessionID: s.ID, ProjectID: s.ProjectID}}
	r := m.lookup(s.ID)
	// Its turn is over and only what it left running goes on, a dev server
	// for example, which may never end: an answer goes in like a message.
	between, silent := false, time.Time{}
	if r != nil {
		between, silent = r.betweenTurns()
	}
	if (!between && s.State != core.SessionIdle && s.State != core.SessionFailed) || m.Continuing(s.ID) {
		return st, nil
	}
	if r != nil && !between && !r.settled() {
		return st, nil
	}
	meta, err := m.loadMeta(ctx, s.ID)
	if err != nil {
		return st, err
	}
	if meta.Pause != nil || meta.DelegateOf != "" { // the parent looks after a delegate
		return st, nil
	}
	if meta.Follow != nil {
		st.rec = *meta.Follow
	}
	if st.past, err = m.followPastOf(ctx, s); err != nil {
		return st, err
	}
	queued := len(m.loadQueue(ctx, s.ID)) > 0
	if !st.past.asked && !queued {
		return st, nil // nothing was asked of it yet
	}
	off := func(reason string) (standing, error) {
		st.State, st.Reason, st.At, st.act = core.FollowUpOff, reason, time.Time{}, followNothing
		return st, nil
	}
	st.line = v.line(s)
	for _, id := range st.line {
		for _, q := range v.questions[id] {
			switch {
			case !q.Answered:
				st.open++
			case unread(meta, s, q, since):
				st.answers = append(st.answers, q)
			}
		}
	}

	// What the user did comes first and needs no wait.
	if len(st.answers) > 0 {
		st.State, st.act, st.Reason = core.FollowUpScheduled, followAnswers, "it gets your answer"
		if len(st.answers) == 1 && st.answers[0].ID == st.rec.Question && st.answers[0].Answer == followLeave {
			st.act, st.Reason = followDrop, "you left it as it is"
			return st, nil
		}
		return m.whenAble(ctx, s, meta, st, true)
	}
	switch {
	case st.rec.Left:
		st.State, st.Reason = core.FollowUpDone, "you left it as it is"
		return st, nil
	case st.past.stopped:
		st.halted = true
		return off("its last turn was stopped")
	case !set.Enabled:
		st.unasked = true
		return off("checking sessions is switched off")
	}
	failed := s.State == core.SessionFailed || st.past.failure != ""
	st.down = failed
	unclear := false // only whether it asks something is left to settle
	if !st.rec.At.IsZero() && !failed && st.past.judged.After(st.rec.At) {
		settled := st.open > 0 || st.rec.Question != "" || st.rec.Tells >= maxTells || st.rec.untold(st.past.said) == askingNot
		switch {
		case st.past.verdict == verdictDone && !settled:
			// What it wrote may be a question: it is told to file it, or to
			// leave it out if it is none. Until then "done" does not count.
			unclear = true
		case st.past.verdict == verdictDone && st.past.unchecked == "" && (st.past.undelivered == "" || st.rec.Rounds > 1):
			// Told once that its work is not delivered, it says so again:
			// the user may not have wanted a delivery.
			st.State, st.Reason = core.FollowUpDone, "it checked that everything you asked for is done"
			if st.past.undelivered != "" {
				st.Reason = "it says that everything you asked for is done, but not delivered: " + clip(st.past.undelivered, 200)
			}
			return st, nil
		case st.past.verdict == verdictWaiting && st.open > 0:
			st.State, st.Reason = core.FollowUpAsked, "the rest waits for your answer"
			return st, nil
		case st.past.verdict == verdictDown:
			st.down = true
		}
	}
	last := s.UpdatedAt
	if st.rec.At.After(last) {
		last = st.rec.At
	}
	wait := time.Duration(set.WaitMinutes) * time.Minute
	st.State = core.FollowUpScheduled
	tries, most := st.rec.Rounds, maxFollowUps
	if st.down {
		tries, most = st.rec.Retries, maxRetries
	}
	if tries >= most && !unclear {
		if st.rec.Question != "" {
			st.State, st.Reason = core.FollowUpAsked, "it did not finish by itself and waits for your answer"
			return st, nil
		}
		st.act, st.At, st.Reason = followTell, last, "you are asked how it goes on"
		return st, nil
	}
	if !usageprobe.Unattended(s.Agent) {
		return m.standingIn(ctx, s, st, failed, last.Add(wait))
	}
	waits := followWaits[min(tries, len(followWaits)-1)]
	if unclear {
		waits = 1
	}
	st.act, st.At = followCheck, last.Add(time.Duration(waits)*wait)
	st.Reason = "it checks that everything you asked for is done"
	switch {
	case failed:
		st.Reason = "it is told to go on after the failure"
	case st.down:
		st.Reason = "it goes on when what it needs is up again"
		if st.past.left != "" {
			st.Reason += ": " + clip(st.past.left, 200)
		}
	}
	if quiet := silent.Add(backgroundQuiet); between && quiet.After(st.At) {
		st.At = quiet // what it started may still report back
	}
	return m.whenAble(ctx, s, meta, st, false)
}

// unread reports whether the agent has not got the answer to q.
func unread(meta sessionMeta, s core.Session, q core.Question, since time.Time) bool {
	return q.Answered && !slices.Contains(meta.AnswersRead, q.ID) && (q.AnsweredAt.After(since) || q.AnsweredAt.After(s.UpdatedAt))
}

// answerAfterLimit makes a session at its limit, which would not continue by
// itself, do so for an answer of the user, like for a message.
func (m *Manager) answerAfterLimit(ctx context.Context, v survey, s core.Session, since time.Time) error {
	meta, err := m.loadMeta(ctx, s.ID)
	if err != nil || meta.LimitMessage || meta.autoResume() {
		return err
	}
	for _, id := range v.line(s) {
		for _, q := range v.questions[id] {
			if unread(meta, s, q, since) {
				return m.changeMeta(ctx, s.ID, func(meta *sessionMeta) { meta.LimitMessage = true })
			}
		}
	}
	return nil
}

// hindered says why nothing may be done for the session's user, and marks in
// st whether that is for the user to settle.
func (m *Manager) hindered(ctx context.Context, s core.Session, st *standing) error {
	if g, acc := m.deps.Guard, m.deps.Access; g != nil && acc != nil && g.Barred(ctx, acc.SessionActor(ctx, s.ID)) {
		st.halted = true
		return errors.New("the user it works for is blocked or disabled")
	}
	err := m.mayContinue(ctx, s)
	if err == nil {
		return nil
	}
	p, perr := m.deps.Projects.Get(ctx, s.ProjectID)
	st.halted = perr == nil && p.Archived
	st.stuck = !st.halted
	if perr == nil && errors.Is(err, core.ErrNotFound) {
		return errors.New("its account was removed")
	}
	return err
}

// whenAble moves the next step to when the session's account can take it.
func (m *Manager) whenAble(ctx context.Context, s core.Session, meta sessionMeta, st standing, answer bool) (standing, error) {
	off := func(reason string) (standing, error) {
		st.State, st.Reason, st.At, st.act = core.FollowUpOff, reason, time.Time{}, followNothing
		return st, nil
	}
	if err := m.hindered(ctx, s, &st); err != nil {
		return off(err.Error())
	}
	a, err := m.deps.Accounts.Get(ctx, s.AccountID)
	if err != nil {
		return st, err
	}
	if meta.AwaitLogin || (a.NeedsLogin && !answer) {
		st.stuck = true
		return off("its account needs a login")
	}
	if until := meta.waitsUntil(a, time.Now()); until.After(st.At) {
		st.At, st.held = until, time.Until(until) > askSoon
	}
	return st, nil
}

// followed reports whether the session is still going to be checked, so that
// it must not be closed before, and whether its check has confirmed that
// everything is done and nothing is left to deliver.
func (m *Manager) followed(ctx context.Context, v survey, s core.Session, meta sessionMeta) (pending, confirmed bool, err error) {
	set, err := m.followSettings(ctx)
	if err != nil {
		return false, false, err
	}
	since, err := m.followSince(ctx)
	if err != nil {
		return false, false, err
	}
	st, err := m.standing(ctx, v, s, set, since)
	if err != nil {
		return false, false, err
	}
	switch st.State {
	case core.FollowUpScheduled:
		return true, false, nil
	case core.FollowUpDone:
		return false, !st.rec.Left && st.past.undelivered == "", nil
	case core.FollowUpOff:
		if st.NeedsUser {
			return true, false, nil // once the user has seen to its account
		}
		if st.stuck && st.open == 0 && mayAsk(st.past.said) {
			return true, false, nil // its agent has yet to say whether that is a question
		}
		// Nobody asks it whether it is done (Antigravity, or switched off),
		// but the agent that checked its work before the delivery said so.
		if !st.unasked && !st.alone || mayAsk(st.past.said) || !meta.Work.passed() {
			return false, false, nil
		}
		left, err := m.unfinished(ctx, s, meta)
		return false, err == nil && left == "" && m.undelivered(ctx, s) == "", err
	}
	return false, false, nil
}

// Stuck says why a session that failed or waits at a limit does not go on
// without the user, "" if it does, or if nobody has to do anything about it.
func (m *Manager) Stuck(ctx context.Context, s core.Session) (string, error) {
	if s.State != core.SessionFailed && s.State != core.SessionLimited || m.Continuing(s.ID) {
		return "", nil
	}
	meta, err := m.loadMeta(ctx, s.ID)
	if err != nil {
		return "", err
	}
	if meta.Pause != nil || meta.DelegateOf != "" || meta.Follow != nil && meta.Follow.Left {
		return "", nil
	}
	p, err := m.deps.Projects.Get(ctx, s.ProjectID)
	if err != nil || p.Archived {
		return "", err
	}
	if g, acc := m.deps.Guard, m.deps.Access; g != nil && acc != nil && g.Barred(ctx, acc.SessionActor(ctx, s.ID)) {
		return "", nil
	}
	a, err := m.deps.Accounts.Get(ctx, s.AccountID)
	if errors.Is(err, core.ErrNotFound) {
		return "its account was removed", nil
	}
	if err != nil {
		return "", err
	}
	if err := refuseAccount(p, a); err != nil {
		return err.Error(), nil
	}
	if s.State == core.SessionLimited {
		if !meta.autoResume() && !meta.LimitMessage {
			return "going on by itself after a usage limit is switched off for it", nil
		}
		return "", nil
	}
	if err := m.mayContinue(ctx, s); err != nil {
		return err.Error(), nil
	}
	if !usageprobe.Unattended(s.Agent) {
		return "", nil // another agent looks at it, or the user gets a question
	}
	if meta.AwaitLogin || a.NeedsLogin {
		return "its account needs a login", nil
	}
	set, err := m.followSettings(ctx)
	if err == nil && !set.Enabled {
		return "checking sessions is switched off, so nobody tells it to go on", nil
	}
	return "", err
}

// settled reports whether nothing happens in the session: at rest, or
// stopped by a failure, with whatever that left in its queue.
func (r *run) settled() bool {
	if r.atRest() {
		return true
	}
	select {
	case <-r.ready:
	default:
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settledLocked()
}

func (r *run) settledLocked() bool {
	return r.atRestLocked() || (!r.closed && r.s.State == core.SessionFailed && r.turn == nil && len(r.tasks) == 0 &&
		!r.selfTurn && !r.attached && !r.moving && r.meta.Pause == nil)
}

// betweenTurns reports whether only background work of the agent runs, and
// when its process last said something.
func (r *run) betweenTurns() (bool, time.Time) {
	select {
	case <-r.ready:
	default:
		return false, time.Time{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.betweenTurnsLocked() || r.proc == nil {
		return false, time.Time{}
	}
	return true, r.proc.lastOutput()
}

func (r *run) betweenTurnsLocked() bool {
	return r.err == nil && !r.closed && r.s.State == core.SessionRunning && r.turn == nil && len(r.tasks) > 0 && !r.selfTurn &&
		len(r.queue) == 0 && !r.attached && !r.moving && !r.hold && r.meta.Pause == nil
}

// ---------------------------------------------------------------- the sweep

func (m *Manager) watchFollowUps(start, poll time.Duration) {
	defer m.wg.Done()
	ctx, cancel := m.stopContext()
	defer cancel()
	timer := time.NewTimer(start)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.follow.wake:
		case <-timer.C:
		}
		if err := m.followSweep(ctx, time.Now()); err != nil && ctx.Err() == nil {
			m.log.Warn("session: following up on sessions at rest", "err", err)
		}
		timer.Reset(poll)
	}
}

func (m *Manager) followSweep(ctx context.Context, now time.Time) error {
	m.follow.mu.Lock()
	defer m.follow.mu.Unlock()
	set, err := m.followSettings(ctx)
	if err != nil {
		return err
	}
	since, err := m.followSince(ctx)
	if err != nil {
		return err
	}
	v, err := m.survey(ctx)
	if err != nil {
		return err
	}
	m.forgetFollowPasts(v)
	checking := m.checking()
	full := m.deps.DiskFull != nil && m.deps.DiskFull(ctx) != nil
	var errs []error
	for _, s := range v.sessions {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.State == core.SessionLimited {
			if err := m.answerAfterLimit(ctx, v, s, since); err != nil {
				errs = append(errs, fmt.Errorf("session %s: %w", s.ID, err))
			}
			continue
		}
		st, err := m.standing(ctx, v, s, set, since)
		if err == nil && st.act != followNothing && !st.At.After(now) {
			switch st.act {
			case followAnswers:
				err = m.sendAnswers(ctx, s, st)
			case followDrop:
				st.rec.Left = true
				err = m.setFollow(ctx, s.ID, &st.rec, st.answers)
			case followTell:
				err = m.tellUser(ctx, s, st)
			case followCheck:
				if full || checking >= maxChecking {
					continue
				}
				checking++
				err = m.sendCheck(ctx, s, st)
			case followLook:
				if full || checking >= maxChecking {
					continue
				}
				checking++
				err = m.startLook(ctx, s, st)
			case followPictures:
				if full || checking >= maxChecking {
					continue
				}
				checking++
				err = m.sendPictures(ctx, s, st, now)
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("session %s: %w", s.ID, err))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) forgetFollowPasts(v survey) {
	m.follow.pastMu.Lock()
	defer m.follow.pastMu.Unlock()
	for id := range m.follow.pasts {
		if s, ok := v.byID[id]; !ok || s.State == core.SessionClosed {
			delete(m.follow.pasts, id)
		}
	}
}

// checking counts the checks under way, also those by another agent.
func (m *Manager) checking() int {
	m.mu.Lock()
	runs := make([]*run, 0, len(m.runs))
	for _, r := range m.runs {
		runs = append(runs, r)
	}
	m.mu.Unlock()
	m.follow.pastMu.Lock()
	n := len(m.follow.looks)
	m.follow.pastMu.Unlock()
	for _, r := range runs {
		select {
		case <-r.ready:
		default:
			continue
		}
		r.mu.Lock()
		if r.turn != nil && r.s.Quiet {
			n++
		}
		r.mu.Unlock()
	}
	return n
}

// setFollow stores what was done about a session and which answers its agent
// has now.
func (m *Manager) setFollow(ctx context.Context, id string, rec *followRecord, read []core.Question) error {
	return m.changeMeta(ctx, id, func(meta *sessionMeta) {
		meta.Follow = rec
		for _, q := range read {
			meta.answerRead(q.ID)
		}
	})
}

func (meta *sessionMeta) answerRead(id string) {
	if !slices.Contains(meta.AnswersRead, id) {
		meta.AnswersRead = append(meta.AnswersRead, id)
	}
}

func (m *Manager) changeMeta(ctx context.Context, id string, change func(*sessionMeta)) error {
	if r := m.lookup(id); r != nil {
		<-r.ready
		if r.err == nil {
			r.mu.Lock()
			defer r.mu.Unlock()
			change(&r.meta)
			return m.saveMeta(ctx, id, r.meta)
		}
	}
	meta, err := m.loadMeta(ctx, id)
	if err != nil {
		return err
	}
	change(&meta)
	return m.saveMeta(ctx, id, meta)
}

// AnswerRead records that the session's agent got the answer to a question
// itself, so that it is not sent to it.
func (m *Manager) AnswerRead(ctx context.Context, sessionID, questionID string) error {
	return m.changeMeta(ctx, sessionID, func(meta *sessionMeta) { meta.answerRead(questionID) })
}

// nudge sends a prompt of the follow-up to a session at rest, unless
// something happened in it meanwhile. Without a text it only lets go of what
// a failure left in the queue.
func (m *Manager) nudge(ctx context.Context, s core.Session, msg message) (bool, error) {
	r, err := m.active(ctx, s.ID)
	if err != nil {
		return false, err
	}
	r.mu.Lock()
	if !(r.settledLocked() || r.betweenTurnsLocked()) || !r.s.UpdatedAt.Equal(s.UpdatedAt) {
		r.mu.Unlock()
		return false, nil
	}
	r.hold = false
	r.mu.Unlock()
	if msg.Text == "" {
		r.kick()
		return true, nil
	}
	msg.Auto, msg.OwnWork = true, true
	_, err = r.enqueue(msg, true)
	return err == nil, err
}

func (m *Manager) sendAnswers(ctx context.Context, s core.Session, st standing) error {
	var b strings.Builder
	b.WriteString("The user answered:\n\n")
	for _, q := range st.answers {
		fmt.Fprintf(&b, "Question %s: %s\n\nAnswer: %s\n\n", q.ID, q.Text, q.Answer)
		if i := slices.Index(q.Options, q.Answer); i >= 0 && i < len(q.Images) {
			fmt.Fprintf(&b, "That is picture %d of the question (%s).\n\n", i+1, q.Images[i].Name)
		}
	}
	b.WriteString("Act on this now: carry out what waited for it, and whatever else is still open in this session, then deliver it.")
	sent, err := m.nudge(ctx, s, message{Text: b.String(), Answer: true})
	if !sent || err != nil {
		return err
	}
	m.log.Info("session: sent the user's answer", "session", s.ID, "questions", len(st.answers))
	return m.setFollow(context.WithoutCancel(ctx), s.ID, nil, st.answers)
}

func (m *Manager) sendCheck(ctx context.Context, s core.Session, st standing) error {
	meta, err := m.loadMeta(ctx, s.ID)
	if err != nil {
		return err
	}
	text := ""
	switch {
	case !st.past.asked:
		// Its first message is still in the queue.
	case strings.HasPrefix(st.past.failure, uncheckedDetail):
		// What waits in the queue is judged again (screen.go).
	case s.AgentRef == "" || !meta.RefCreated:
		text = st.past.prompt // the agent never saw it
	default:
		text = checkPrompt(st.past.failure, m.facts(ctx, s, st))
	}
	// Before the attempt: one that cannot even start counts as well.
	if st.down {
		st.rec.Retries++
	} else {
		st.rec.Rounds++
		if st.open == 0 {
			st.rec.tell(st.past.said)
		}
		st.rec.Retries = 0
	}
	st.rec.At = time.Now()
	if err := m.setFollow(ctx, s.ID, &st.rec, nil); err != nil {
		return err
	}
	sent, err := m.nudge(ctx, s, message{Text: text, FollowUp: true})
	if sent {
		m.log.Info("session: following up", "session", s.ID, "project", s.ProjectID, "round", st.rec.Rounds, "retry", st.rec.Retries, "failed", st.past.failure != "")
	}
	return err
}

func (m *Manager) undelivered(ctx context.Context, s core.Session) string {
	if f, ok := m.deps.Projects.(finisher); ok {
		if left, err := f.Unfinished(ctx, s.ProjectID, s.Checkout()); err == nil {
			return left
		}
	}
	return ""
}

// facts are what Galactus sees that is not finished.
func (m *Manager) facts(ctx context.Context, s core.Session, st standing) []string {
	var out []string
	if left := m.undelivered(ctx, s); left != "" {
		out = append(out, "Not delivered: "+left)
	}
	for _, id := range st.line {
		jobs, err := m.deps.Store.ListJobs(ctx, id, 0)
		if err != nil {
			continue
		}
		for _, j := range jobs {
			if j.State != core.JobDone && j.State != core.JobFailed && j.State != core.JobCanceled {
				fact := fmt.Sprintf("Job %s has not ended: %s", j.ID, clip(strings.Join(j.Argv, " "), 80))
				if j.Detail != "" {
					fact += " (" + clip(j.Detail, 200) + ")"
				}
				out = append(out, fact)
			}
		}
	}
	if q, _ := askedIn(st.past.said); q != "" && st.open == 0 {
		out = append(out, "Your last message seems to ask the user something. If they have to decide it, file it now; if not, leave it out of your last message: "+clip(q, 500))
	}
	if st.open > 0 {
		out = append(out, fmt.Sprintf("Questions the user has not answered yet: %d (`galactus questions`)", st.open))
	} else {
		out = append(out, "No question of yours is filed. What you only asked in a message has not reached the user.")
	}
	if !st.rec.At.IsZero() {
		switch {
		case !st.past.judged.After(st.rec.At):
			out = append(out, "The last check did not end with the line asked for below.")
		case st.past.verdict == verdictDone && st.past.unchecked != "":
			out = append(out, "You said it is done, which does not count yet: "+st.past.unchecked)
		case st.past.verdict == verdictWaiting:
			out = append(out, "You said that you wait for the user, but no question of yours is open.")
		case st.past.left != "":
			out = append(out, "You said this was left: "+clip(st.past.left, 500))
		}
	}
	return out
}

func checkPrompt(failure string, facts []string) string {
	var b strings.Builder
	b.WriteString("Automatic check: is everything the user asked for taken care of?\n\n")
	if failure != "" {
		b.WriteString("Your last turn ended with an error: " + clip(failure, 500) + "\nLook at the state of the working tree and carry on where you were.\n\n")
	} else {
		b.WriteString("This session came to rest, and nobody is watching it. ")
	}
	b.WriteString("Nothing the user asked for may be left undone without them knowing.\n\n")
	for _, f := range facts {
		b.WriteString("- " + f + "\n")
	}
	b.WriteString(`
1. Go through everything the user asked for in this session, in their messages, in the idea it started from and in their answers. Compare it with what is really there, not with what you said about it, and with what they wanted to achieve, not only with the wording.
2. Do now what is missing, half done, untested or not delivered. Do not describe it, do it.
3. A question or a choice you only put in a message does not reach the user. File it with ` + "`galactus ask --no-wait`" + `, unless ` + "`galactus questions`" + ` lists it already, and carry on with what does not depend on it.
4. What went down is yours to get over, without asking the user or waiting for them: a restart of Galactus, a job that was cut off, a machine that is offline, a service that does not answer. Start again what was stopped. Cancel a job that waits for a machine that is offline and run it on one that is up (` + "`galactus nodes`" + `).
5. Do not add work nobody asked for, and leave alone what the user declined or put off. If all they wanted was an answer and they have it, that is done.
6. Work that was not delivered needs a brief and a passed ` + "`galactus check`" + `; without them "done" does not count.

End your last message with exactly one of these lines. "done" also says that nothing is left for the user to decide, choose or confirm: the session is closed, and they do not read this message.
Requirements: done
Requirements: waiting for the user (only with a filed question that is still open)
Requirements: down - which machine or service is down and what waits for it (only if nothing that is up will do; you are told to go on later)
Requirements: open - what is left, and why you cannot do it`)
	return b.String()
}

// tellUser files a question in the session's name.
func (m *Manager) tellUser(ctx context.Context, s core.Session, st standing) error {
	told := "It was told to go on several times, but "
	if st.rec.Rounds == 0 {
		told = "It stopped by itself; " // it may not be told to go on (Antigravity)
	}
	look := lookRecord{}
	if st.rec.Look != nil {
		look = *st.rec.Look
	}
	why := "it did not say that everything you asked for is done"
	switch {
	case look.Verdict == verdictWaiting:
		told, why = look.By+" looked at it: ", firstNonEmpty(clip(look.Left, 1000), "it waits for you")
	case look.Verdict != "":
		told, why = look.By+" looked at it but could not take it over ("+clip(look.Problem, 300)+"). ", "This is left: "+clip(look.Left, 1000)
	case st.past.failure != "":
		why = "its last turn failed: " + clip(st.past.failure, 500)
	case st.rec.Rounds == 0 && st.past.undelivered != "":
		why = "its work is not delivered: " + clip(st.past.undelivered, 1000)
	case st.past.judged.After(st.rec.At) && st.past.verdict == verdictDone && st.past.unchecked != "":
		why = "it said that it is done, and that was not confirmed: " + clip(st.past.unchecked, 1000)
	case st.past.judged.After(st.rec.At) && st.past.left != "":
		why = "this is left: " + clip(st.past.left, 1000)
	case st.past.said != "":
		said := []rune(strings.TrimSpace(st.past.said))
		if len(said) > 1000 {
			said = append([]rune("…"), said[len(said)-1000:]...)
		}
		why = "its last words were:\n\n" + string(said)
	}
	text := fmt.Sprintf("The session %q stopped before it was done. How should it go on?", s.Title)
	details := told + why
	if (st.wrote || look.Verdict == "" && (asks(st.past.said, askingSure) || st.rec.Rounds == 0 && asks(st.past.said, askingMaybe))) && st.past.failure == "" {
		text = fmt.Sprintf("The session %q stopped with a question to you. What do you answer?", s.Title)
		said := []rune(strings.TrimSpace(st.past.said))
		if n := 1500; len(said) > n {
			said = append([]rune("…"), said[len(said)-n:]...)
		}
		details = "Its last words were:\n\n" + string(said)
		if st.past.undelivered != "" {
			details += "\n\nIts work is not delivered: " + clip(st.past.undelivered, 1000)
		}
	}
	q, err := m.deps.Inbox.Ask(ctx, core.Question{ProjectID: s.ProjectID, SessionID: s.ID, Options: []string{followGoOn, followLeave}, Recommended: followGoOn,
		Text:    text,
		Details: details + "\n\nYour answer is sent to the session."})
	if err != nil {
		return err
	}
	st.rec.Question = q.ID
	m.log.Info("session: asked the user about a session that is stuck", "session", s.ID, "question", q.ID)
	return m.setFollow(context.WithoutCancel(ctx), s.ID, &st.rec, nil)
}
