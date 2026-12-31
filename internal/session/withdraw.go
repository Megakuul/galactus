package session

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/usageprobe"
)

// Sessions no longer ask about quotas and accounts for pictures or about paid
// services for 3D models (decision D198). Questions of that kind that were open
// at the update are withdrawn once, and their sessions go on. Pictures that
// sessions were still to make later are forgotten by themselves: nothing reads
// what was noted about them any more.

// withdrawnKey marks in the KV that this was done.
const withdrawnKey = "picture-questions-withdrawn"

// withdrawnMark begins the answer of a question that Galactus took back.
const withdrawnMark = "Withdrawn by Galactus"

const withdrawnAnswer = withdrawnMark + ", not answered by the user: pictures are not made with Antigravity any more, and there is no paid service for 3D models. " +
	"Go on without what you asked for and do not ask about it again. Choose the tool yourself: build 3D models with Blender (`galactus blender --help`) or in code. " +
	"If your question was about something else, ask that again."

// What a question is about, in the words agents use. English and German, the
// languages they ask in.
var (
	service3DRe = regexp.MustCompile(`(?i)\b(tripo(3d)?|make3d|edit3d|(paid|external) (image-to-)?3d service)\b`)
	// A model that came from the service is no question of using it.
	made3DRe  = regexp.MustCompile(`(?i)\b((be )?(made|built|generated|created|model|models|file|files|glb) (with|in) tripo(3d)?|(from|by|of|von|aus) tripo(3d)?|tripo(3d)?('s)?[ -](\w+ )?(models?|modelle?|files?|glb|mesh(es)?|tank|output|exports?|version|original|textures?))\b`)
	costs3DRe = regexp.MustCompile(`(?i)\b(credits?|log ?in|logged in|subscription|quota|anmelden|guthaben|kontingent)\b`)
	use3DRe   = regexp.MustCompile(`(?i)\b(use|make|build|create|generate|order|with|or|via|log ?in|logged in|credits?|pay|paid|costs?|quota|limit|accounts?|subscription|instead|wait|mit|oder|nutzen|verwenden|anmelden|guthaben|konto|kontingent|abo|warten)\b`)
	models3D  = regexp.MustCompile(`(?i)\b3d[ -]?(models?|service|modelle?)\b`)
	budgetRe  = regexp.MustCompile(`(?i)(\b(monthly|month's) (limit|credits?|budget)|\bcredits? (limit|are|is)|\b(limit|credits?|budget|kontingent|monatslimit|guthaben)\b[^.?!]{0,60}\b(reached|used up|exhausted|spent|erreicht|aufgebraucht)\b)`)

	perRe = regexp.MustCompile(`(?i)\b(per|in (a|each|the|every)|pro|je) (scenes?|levels?|games?|maps?|rooms?|szene|spiel)\b`)

	// Images of disks and containers are no pictures.
	diskImageRe    = regexp.MustCompile(`(?i)\b(docker|podman|container|oci|vm|disk|iso|cloud|system|base|registry)[ -]?(images?|image (limit|quota))\b`)
	pictureRe      = regexp.MustCompile(`(?i)\b(pictures?|images?|bild(er|kontingent|quota)?|bilderkontingent)\b`)
	makerRe        = regexp.MustCompile(`(?i)\b(nano ?banana|galactus imagine)\b`)
	agyRe          = regexp.MustCompile(`(?i)\bantigravity\b`)
	providerRe     = regexp.MustCompile(`(?i)\b(google|gemini|codex|chatgpt|openai)('s)?[ -](\w+ )?(accounts?|konto|konten|quota|kontingent|plan)\b`)
	quotaRe        = regexp.MustCompile(`(?i)(\b(quota|accounts?|konto|konten|credits?|plan|limit|models?|modell)\b|kontingent)`)
	makingRe       = regexp.MustCompile(`(?i)\b(make|making|generate|draw|create|get|use|erzeugen|erstellen|machen|nutzen|verwenden)\b`)
	shortRe        = regexp.MustCompile(`(?i)(\b(used up|exhausted|r[au]n out|out of (quota|credits|pictures|images)|no more|no (\w+ )?(quota|credits)|no (\w+ )?accounts? (can|is able)|(cannot|can't|can not|can no longer|could not|couldn't) (be )?(make|made|generated?)|refus\w+|declines?|unavailable|aufgebraucht|verbraucht|keine? (\w+ )?(bilder|kontingent|guthaben))\b|erschöpft|\b(quota|limit|credits|kontingent)\b[^.?!]{0,60}\b(reached|hit|left|empty|gone|until|over|erreicht)\b|\b(reached|hit)\b[^.?!]{0,30}\blimit\b)`)
	limitRe        = regexp.MustCompile(`(?i)(\b(quota|credits)\b|kontingent)`)
	wayOutRe       = regexp.MustCompile(`(?i)\b(wait|another|other|different|second|switch|without|instead|continue|go on|carry on|proceed|resume|later|tomorrow|warten|warte|ander(e|es|en|em|er)|wechseln|ohne|weiter\w*|später|morgen)\b`)
	accountMakesRe = regexp.MustCompile(`(?i)\b(accounts?|konto|konten)\b[^.?!]{0,30}\b(make|generate|draw|erzeugen|machen)\b`)
	selfRe         = regexp.MustCompile(`(?i)\b(i|we|ich|wir|this session)\b`)
	// Quotas, sizes and pictures of the thing that is being built. That it has a
	// page or an app says nothing: its pictures are what agents ran out of quota for.
	productRe = regexp.MustCompile(`(?i)(\b(users?|customers?|visitors?|members?|nutzer|kunden|besucher|sign ?ups?|upload(s|ed|ing)?|hochladen)\b|\b(app|website|site|page|game|shop|gallery|seite)('s)? (show|shows|make|makes|use|uses|display|displays|offer|offers|do|behave|quota|limit)\b|\brate limit|\blimit to\b|\bsize\b|\b\d+ ?([kmg]i?b|px|pixels?|/ ?min)\b)`)
)

// obsolete reports whether a question asks how to go on without quota for
// pictures, which account is to make them, or whether to use a paid service for
// 3D models: those Galactus asked, and the same in an agent's own words.
// Questions about accounts, pictures and models of the user's product are not
// meant. In doubt a question of that kind goes: its answer tells the session to
// ask again if it was about something else.
func obsolete(q core.Question) bool {
	if slices.Contains(q.Options, "Go on without") && strings.Contains(q.Text, "Go on with another account?") ||
		strings.HasPrefix(q.Text, "Pictures missing in ") && strings.Contains(q.Text, "can probably be made now") {
		return true
	}
	text := strings.Join(append([]string{q.Text}, append(slices.Clone(q.Options), q.OptionNotes...)...), "\n")
	rest := made3DRe.ReplaceAllStringFunc(text, func(s string) string {
		if strings.HasPrefix(strings.ToLower(s), "be ") || costs3DRe.MatchString(text) { // "Should it be made with Tripo?"
			return s
		}
		return ""
	})
	if service3DRe.MatchString(rest) && use3DRe.MatchString(rest) || models3D.MatchString(text) && budgetRe.MatchString(text) && !perRe.MatchString(text) {
		return true
	}
	text = diskImageRe.ReplaceAllString(text, "")
	picture, short, product := pictureRe.MatchString(text), shortRe.MatchString(text), productRe.MatchString(text)
	if makerRe.MatchString(text) || picture && agyRe.MatchString(text) {
		return short || makingRe.MatchString(text) && selfRe.MatchString(text) || quotaRe.MatchString(text) && !product
	}
	return picture && !product &&
		(short && quotaRe.MatchString(text) || (short || limitRe.MatchString(text)) && wayOutRe.MatchString(text) || providerRe.MatchString(text) && makingRe.MatchString(text) || accountMakesRe.MatchString(text))
}

// withdrawObsolete runs before anything else can answer or wait for a question.
func (m *Manager) withdrawObsolete(ctx context.Context) error {
	if done, err := m.deps.Store.KVGet(ctx, kvNamespace, withdrawnKey); err == nil && len(done) > 0 {
		return nil
	}
	v, err := m.survey(ctx)
	if err != nil {
		return err
	}
	gone := map[string]bool{}
	for _, qs := range v.questions {
		for _, q := range qs {
			// One that was withdrawn before a crash is still to be told.
			if q.Answered && q.Answer == withdrawnAnswer {
				gone[q.ID] = true
			}
			if q.Answered || !obsolete(q) {
				continue
			}
			// Not through the inbox, which makes an idea of the answer to a
			// question whose session is not here.
			q.Answer, q.Answered, q.AnsweredAt = withdrawnAnswer, true, time.Now()
			if err := m.deps.Store.PutQuestion(ctx, q); err != nil {
				return fmt.Errorf("withdraw question %s: %w", q.ID, err)
			}
			gone[q.ID] = true
			m.deps.Bus.Publish(core.TopicQuestion, q)
			m.log.Info("session: withdrew a question about pictures or 3D services", "session", q.SessionID, "question", q.ID)
		}
	}
	for _, s := range v.sessions {
		if s.State == core.SessionClosed {
			continue
		}
		var mine []string
		for _, id := range v.line(s) {
			for _, q := range v.questions[id] {
				if gone[q.ID] {
					mine = append(mine, q.ID)
				}
			}
		}
		if len(mine) == 0 {
			continue
		}
		past, err := m.followPastOf(ctx, s)
		if err != nil {
			return err
		}
		// Most are sent it like an answer and go on with it. A session the user
		// stopped or left as it is stays so, and one whose provider wants a
		// person behind every request is looked after like any other at rest.
		attended := !usageprobe.Unattended(s.Agent)
		if err := m.changeMeta(ctx, s.ID, func(meta *sessionMeta) {
			left := meta.Follow != nil && meta.Follow.Left
			if attended || past.stopped || left {
				for _, id := range mine {
					meta.answerRead(id)
				}
			}
			if !left {
				meta.Follow = nil
			}
		}); err != nil {
			return err
		}
	}
	// What was ordered at the service for 3D models. Its login goes with
	// internal/settings.
	orders, err := m.deps.Store.KVList(ctx, "models3d")
	if err != nil {
		return err
	}
	for id := range orders {
		if err := m.deps.Store.KVDelete(ctx, "models3d", id); err != nil {
			return err
		}
	}
	return m.deps.Store.KVPut(ctx, kvNamespace, withdrawnKey, []byte("1"))
}
