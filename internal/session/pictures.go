package session

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/usageprobe"
)

// Pictures that could not be made, because an account's quota was used up or
// Google had no capacity, do not hold up the work (decision D153): the agent
// builds without them, and the session is told to make them, and to put them
// into what it built, when that is likely to work. `galactus imagine` reports
// what is missing and takes the entry back once it is all there.

// latePictures are the missing pictures of one directory.
type latePictures struct {
	Dir     string    `json:"dir"` // in the working tree
	Missing []string  `json:"missing"`
	At      time.Time `json:"at"`
	Tries   int       `json:"tries,omitempty"` // how often the session was told
}

const maxPictureTries = 8

// waits reports whether the session is still going to be told.
func (l latePictures) waits() bool { return l.Tries < maxPictureTries }

// pictureWait is how long to wait when Google names no time: 30 minutes
// first, then twice as long each time, at most 8 hours.
func pictureWait(tries int) time.Duration {
	return min(30*time.Minute<<min(tries, 4), 8*time.Hour)
}

// PicturesLater remembers which pictures of dir the session is still to make,
// and returns when it will be told: never (zero) once nothing is missing or it
// was told too often. by is who else will be asked then, because the session's
// own agent may not be: another agent, or the user.
func (m *Manager) PicturesLater(ctx context.Context, sessionID, dir string, missing []string, until time.Time) (at time.Time, by core.PicturesBy, err error) {
	s, err := m.deps.Store.GetSession(ctx, sessionID)
	if err != nil {
		return at, by, err
	}
	if len(missing) > 0 && !usageprobe.Unattended(s.Agent) {
		_, _, none, err := m.standInFor(ctx, s, time.Now())
		if err != nil {
			return at, by, err
		}
		if by = core.PicturesByAgent; none != "" {
			by = core.PicturesByUser
		}
	}
	err = m.changeMeta(ctx, sessionID, func(meta *sessionMeta) {
		tries := 0
		if i := slices.IndexFunc(meta.PicturesLater, func(l latePictures) bool { return l.Dir == dir }); i >= 0 {
			tries = meta.PicturesLater[i].Tries
			meta.PicturesLater = slices.Delete(slices.Clone(meta.PicturesLater), i, i+1)
		}
		if len(missing) == 0 {
			return
		}
		if tries >= maxPictureTries {
			// It stays, so that the count does not start over.
			meta.PicturesLater = append(meta.PicturesLater, latePictures{Dir: dir, Missing: missing, Tries: tries})
			return
		}
		if at = time.Now().Add(pictureWait(tries)); until.After(time.Now()) {
			at = until.Add(time.Minute) // the clocks may differ
		}
		meta.PicturesLater = append(meta.PicturesLater, latePictures{Dir: dir, Missing: missing, At: at, Tries: tries})
	})
	return at, by, err
}

// standingPictures puts missing pictures into where a session at rest stands:
// they come after what the user did and before a check that is due later.
func (m *Manager) standingPictures(ctx context.Context, s core.Session, st standing, now time.Time) (standing, error) {
	if st.act == followAnswers || st.act == followDrop {
		return st, nil
	}
	unattended := usageprobe.Unattended(s.Agent)
	if !unattended && (st.rec.Question != "" || m.looking(s.ID)) {
		return st, nil // the answer sends it on, or whoever looks takes it over
	}
	meta, err := m.loadMeta(ctx, s.ID)
	if err != nil {
		return st, err
	}
	waiting := slices.DeleteFunc(slices.Clone(meta.PicturesLater), func(l latePictures) bool { return !l.waits() })
	if len(waiting) == 0 {
		return st, nil
	}
	next := slices.MinFunc(waiting, func(a, b latePictures) int { return a.At.Compare(b.At) })
	switch {
	case st.State == core.FollowUpScheduled && !next.At.Before(st.At),
		st.State == core.FollowUpAsked && next.At.After(now): // the question matters more until then
		return st, nil
	}
	names := clip(strings.Join(next.Missing, ", "), 200)
	if !unattended {
		if err := m.hindered(ctx, s, &st); err != nil {
			st.State, st.act, st.At, st.Reason = core.FollowUpOff, followNothing, time.Time{}, err.Error()
			return st, nil
		}
		acc, at, none, err := m.standInFor(ctx, s, now)
		if err != nil {
			return st, err
		}
		st.State, st.act, st.At = core.FollowUpScheduled, followPictures, next.At
		st.standIn, st.Reason = acc, "you are asked whether it makes the pictures that were missing: "+names
		if none == "" {
			by := "a Claude or Codex account"
			if acc.ID != "" {
				by = acc.Provider.Name()
			} else if at.After(st.At) {
				st.At = at
			}
			st.Reason = by + " takes it over and has the pictures made that were missing (" + names + "), because " + usageprobe.StandInWhy(s.Agent)
		}
		return st, nil
	}
	st.State, st.act, st.At = core.FollowUpScheduled, followPictures, next.At
	st.Reason = "it makes the pictures that were missing: " + names
	return m.whenAble(ctx, s, meta, st, false)
}

// picturesMissing names the pictures a session still waits for, for whoever
// looks at it.
func picturesMissing(meta sessionMeta) string {
	var names []string
	for _, l := range meta.PicturesLater {
		if l.waits() {
			names = append(names, l.Missing...)
		}
	}
	return strings.Join(names, ", ")
}

// sendPictures has the pictures made that are due: by the session, or by
// whom its provider's terms leave for it.
func (m *Manager) sendPictures(ctx context.Context, s core.Session, st standing, now time.Time) error {
	var due []latePictures
	err := m.changeMeta(ctx, s.ID, func(meta *sessionMeta) {
		// Counted before the attempt, and kept until `galactus imagine` says
		// that they are there: the turn can be cut off.
		var left []latePictures
		for _, l := range meta.PicturesLater {
			if l.waits() && !l.At.After(now) {
				l.Tries++
				l.At = now.Add(pictureWait(l.Tries))
				due = append(due, l)
			}
			left = append(left, l)
		}
		meta.PicturesLater = left
	})
	if err != nil || len(due) == 0 {
		return err
	}
	if !usageprobe.Unattended(s.Agent) {
		if st.standIn.ID == "" {
			return m.askPictures(ctx, s, st, due)
		}
		m.setLooking(s.ID, true)
		m.wg.Go(func() {
			defer m.wakeFollowUps()
			defer m.setLooking(s.ID, false)
			// Told again after the wait if this does not work out.
			next, err := m.Handoff(context.Background(), s.ID, core.HandoffTarget{AccountID: st.standIn.ID, Check: picturesPrompt(due)})
			if err != nil {
				if !m.isClosed() {
					m.log.Warn("session: having missing pictures made by another agent", "session", s.ID, "account", st.standIn.ID, "err", err)
				}
				return
			}
			m.log.Info("session: another agent has the missing pictures made", "session", s.ID, "next", next.ID)
		})
		return nil
	}
	sent, err := m.nudge(ctx, s, message{Text: picturesPrompt(due) + `

End your last message with one line: "Requirements: done", or "Requirements: open - what is left".`, FollowUp: true})
	if !sent || err != nil {
		return err
	}
	m.log.Info("session: told to make missing pictures", "session", s.ID, "directories", len(due))
	// New work: the checks of the session start over.
	return m.setFollow(context.WithoutCancel(ctx), s.ID, nil, nil)
}

// askPictures asks the user: nobody else may start the session again.
func (m *Manager) askPictures(ctx context.Context, s core.Session, st standing, due []latePictures) error {
	var names []string
	for _, l := range due {
		names = append(names, l.Missing...)
	}
	q, err := m.deps.Inbox.Ask(ctx, core.Question{ProjectID: s.ProjectID, SessionID: s.ID, Options: []string{followGoOn, followLeave}, Recommended: followGoOn,
		Text:    fmt.Sprintf("Pictures missing in %q can probably be made now: %s. Should the session make them?", s.Title, clip(strings.Join(names, ", "), 200)),
		Details: "It built without them, because the quota was used up or Google had no capacity. Your answer is sent to the session.\n\nFor the session:\n\n" + picturesPrompt(due)})
	if err != nil {
		return err
	}
	st.rec.Question = q.ID
	m.log.Info("session: asked the user about missing pictures", "session", s.ID, "question", q.ID)
	return m.setFollow(context.WithoutCancel(ctx), s.ID, &st.rec, nil)
}

func picturesPrompt(due []latePictures) string {
	var b strings.Builder
	b.WriteString("Pictures that could not be made before can probably be made now:\n\n")
	for _, l := range due {
		fmt.Fprintf(&b, "- %s: `galactus imagine --resume %s`\n", strings.Join(l.Missing, ", "), shellWord(l.Dir))
		if l.Tries >= maxPictureTries {
			b.WriteString("  This was the last reminder. If it fails again, tell the user which pictures are missing.\n")
		}
	}
	b.WriteString(`
Run that; it makes only what is missing. If you still need them, put the new pictures into what you built without them (textures on the model, the shape corrected after the views, the animation after the key poses, first without those that show another design), compare the result with the picked picture again (` + "`galactus compare`" + `), and deliver the better version. If it is the picture a 3D model was to be built after, get its views and materials next (` + "`galactus imagine --help`" + `, step 4), and its key poses if its movement matters (step 7). If the work has moved on and they are of no use any more, run it with --forget instead and change nothing. If they still cannot be made, do nothing else: you are told again.`)
	return b.String()
}

func shellWord(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._/-", r))
	}) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
