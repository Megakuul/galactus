package session

import (
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func TestObsoleteQuestions(t *testing.T) {
	for want, qs := range map[bool][]core.Question{
		true: {
			{Text: `Google makes no more pictures on "Main" until 3 Jan 10:00 UTC. Go on with another account?`, Options: []string{"Second", "Go on without"}},
			{Text: `Pictures missing in "A tank" can probably be made now: view top. Should the session make them?`, Options: []string{followGoOn, followLeave}},
			{Text: "The Google account has no quota left for images. How do I go on?", Options: []string{"Wait", "Use the Codex account"}},
			{Text: "Antigravity cannot make more pictures now. Wait or build without?"},
			{Text: "Nano Banana is exhausted. Go on with another model?"},
			{Text: "The picture quota is used up until 3 January. Should I wait or go on without pictures?"},
			{Text: "No more pictures can be made today. Use another account?"},
			{Text: "Das Bildkontingent von Google ist aufgebraucht. Mit anderem Konto weitermachen?"},
			{Text: "Should I use the Codex account for the pictures?"},
			{Text: "Google has hit its limit for pictures. Switch to another account?"},
			{Text: "The side views are missing because the image limit was hit. Use another account?"},
			{Text: "The image generator has hit its limit. Continue without reference pictures or wait?"},
			{Text: "Should I wait for new image quota on 3 January, or continue with what I have?"},
			{Text: "The Google picture quota resets on 3 January. Wait for it?"},
			{Text: "Google refuses to make more images until tomorrow. Shall I wait?"},
			{Text: "Picture generation is unavailable. How do I go on?"},
			{Text: "Für heute gibt es keine Bilder mehr. Soll ich warten?"},
			{Text: "Codex' limit for images is over at 18:00. Later, or build now?"},
			{Text: "The app icon could not be generated: picture quota exhausted. Another account?"},
			{Text: "I could not generate the landing page images because the quota ran out. Wait until 3 January?"},
			{Text: "The page needs a hero picture but the image quota is used up. Wait or use a gradient?"},
			{Text: "The player's tank pictures are missing, Google's quota is empty. Go on without?"},
			{Text: "No account can make pictures right now. Build the tank from the description?"},
			{Text: "Both Google accounts are out of pictures. Should I buy more or go on?"},
			{Text: "Which account should make the reference pictures?"},
			{Text: "Should I buy more credits from Tripo?"},
			{Text: "May I make the tank with Tripo?"},
			{Text: "Should the tank be made with Tripo?"},
			{Text: "Tripo or Blender for the tank?"},
			{Text: "Please log in with Tripo again under Settings > Integrations."},
			{Text: "The monthly limit for 3D models is reached. Raise it?"},
			{Text: "Should I make the tank with Tripo?", OptionNotes: []string{"costs 45 credits"}, Options: []string{"Yes", "No"}},
		},
		false: {
			{Text: "Which look?", Options: []string{"Desert", "Forest"}},
			{Text: "How many pictures may an account upload in the free plan?", Options: []string{"10", "100"}},
			{Text: "Which of your three Tripo models is the enemy?"},
			{Text: "Which Google account should the login use?"},
			{Text: "Should users log in with a Google account to upload images?"},
			{Text: "Which image should the Google account page show?"},
			{Text: "Which of the Tripo models do you plan to use as the enemy?"},
			{Text: "The tank was made with Tripo. Is it the boss of level 3?"},
			{Text: "What should the app show when the image quota of a user is used up?"},
			{Text: "Should the app make images with Nano Banana or with OpenAI?", Options: []string{"Nano Banana", "OpenAI"}},
			{Text: "How many 3D models may a level hold?", Options: []string{"50", "no limit"}},
			{Text: "Which pictures should the landing page use?"},
			{Text: "The limit of 3D models per scene is reached at 50. Raise it?"},
			{Text: "Tripo export has 142k triangles. Use the light version or the original in the game?"},
			{Text: "Docker image limit reached on the registry. Use another account?"},
			{Text: "Which look?", Options: []string{"Picture 1", "Picture 2", "Another picture"}},
			{Text: "The image is over the 5 MB limit. Compress it or use another?"},
			{Text: "Max image size limit: 5 MB or another?"},
			{Text: "Pictures in the gallery: limit to 20 or continue loading?"},
			{Text: "Rate limit for image endpoint: 10/min or another value?"},
			{Text: "The tank from Tripo costs 60 MB. Use the light version?"},
			{Text: "The first picture shows the menu without a frame. Continue like that?"},
			{Text: "Should Antigravity or Codex do the reviews?"},
		},
	} {
		for _, q := range qs {
			if obsolete(q) != want {
				t.Errorf("%q: %v", q.Text, !want)
			}
		}
	}
}

// At the first start after the update such questions are taken back, and their
// sessions go on: by themselves, or looked after by another agent where the
// provider wants a person behind every request. Other questions stay.
func TestWithdrawObsolete(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	ask := func(id, text string) string {
		q, err := h.inbox.Ask(ctx, core.Question{ProjectID: "p1", SessionID: id, Text: text, Options: []string{"Second", "Go on without"}})
		if err != nil {
			t.Fatal(err)
		}
		return q.ID
	}
	const pictures = `Google makes no more pictures on "Main" until 3 Jan 10:00 UTC. Go on with another account?`
	s, other, agy := h.rested("say:asked"), h.rested("say:asked"), h.antigravity("say:asked")
	mine, look, theirs := ask(s.ID, pictures), ask(other.ID, "Which look?"), ask(agy.ID, pictures)
	if err := h.store.KVDelete(ctx, kvNamespace, withdrawnKey); err != nil {
		t.Fatal(err)
	}
	h.shutdown(h.m)
	h.open()
	for id, want := range map[string]bool{mine: true, theirs: true, look: false} {
		if q, _ := h.inbox.Get(ctx, id); q.Answered != want || want && !strings.HasPrefix(q.Answer, withdrawnMark) {
			t.Errorf("%q: %+v", q.Text, q)
		}
	}
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventUser, "A question of yours was withdrawn")
	h.wantUntouched(agy.ID)
	h.wantFollow(agy.ID, core.FollowUpScheduled, "checks whether everything")

	// Once: a later question is the user's.
	h.waitState(s.ID, core.SessionIdle)
	again := ask(s.ID, pictures)
	h.shutdown(h.m)
	h.open()
	if q, _ := h.inbox.Get(ctx, again); q.Answered {
		t.Error("withdrawn a second time")
	}
}
