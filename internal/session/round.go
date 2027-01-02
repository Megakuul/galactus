package session

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/ownpreset"
)

// The sessions of "Go on your own" (decision D197) that are no ideas: a round,
// which looks at a project and decides how it goes on, and one that takes an
// idea of Galactus back. When one is started, and what becomes of its result,
// is up to internal/onward.

const (
	historyFile = "own-history.md"
	// roundOpening and undoOpening begin the messages; see notAsked.
	roundOpening = "Look at this project the way its user does, and decide how it goes on."
	undoOpening  = "The user wants one change of Galactus's own undone."
)

// StartRound starts the session of a round. history is what is known of the
// rounds before: how the project was understood, what was built, refused and
// undone.
func (m *Manager) StartRound(ctx context.Context, in core.StartSession, history string) (core.Session, error) {
	project, err := m.deps.Projects.Get(ctx, in.ProjectID)
	if err != nil {
		return core.Session{}, err
	}
	sessions, err := m.deps.Store.ListSessions(ctx, project.ID)
	if err != nil {
		return core.Session{}, err
	}
	requests, err := m.requests(ctx, project, sessions)
	if err != nil {
		return core.Session{}, err
	}
	in.Own, in.IdeaAuto, in.Prompt = core.OwnRound, true, roundPrompt
	if ownpreset.Guided(in.Preset) {
		in.Prompt = guidedRound[in.Preset]
	}
	in.Files = []core.InFile{asFile(resyncFile, requests), asFile(historyFile, history)}
	return m.start(ctx, in, startAs{})
}

func asFile(name, text string) core.InFile {
	return core.InFile{Name: name, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(text)), nil }}
}

// StartUndo starts the session that takes back what was delivered for an idea
// of Galactus. deliveries says what that was.
func (m *Manager) StartUndo(ctx context.Context, projectID, title, text, why, deliveries string) (core.Session, error) {
	if why = strings.TrimSpace(why); why != "" {
		why = "\nWhat the user says about it:\n" + quoted(why)
	}
	return m.start(ctx, core.StartSession{ProjectID: projectID, Title: "Undo: " + title, Own: core.OwnUndo,
		Prompt: fmt.Sprintf(undoPrompt, quoted(text), deliveries, why)}, startAs{})
}

// LastSaid is the last message the agent of a session wrote itself, "" if none.
func (m *Manager) LastSaid(ctx context.Context, sessionID string) string {
	evs, err := m.deps.Store.EventsOfKinds(ctx, sessionID, core.EventAssistant)
	if err != nil {
		return ""
	}
	for _, e := range slices.Backward(evs) {
		var d struct {
			Text   string `json:"text"`
			Parent string `json:"parent_tool_use_id"`
		}
		if json.Unmarshal(e.Data, &d) == nil && d.Parent == "" && strings.TrimSpace(d.Text) != "" {
			return strings.TrimSpace(d.Text)
		}
	}
	return ""
}

const undoPrompt = undoOpening + `

The change, as Galactus had written it down:
%s
What was delivered for it:
%s%s
1. Run ` + "`galactus sync`" + ` and bring in the default branch. Find every commit that belongs to this change, and only those: look at what each of them did.
2. Take them back with ` + "`git revert`" + `, newest first. Where later work builds on them, take the change out by hand and keep the later work as it is. Also take back what the change wrote into the documents.
3. Nothing else changes. If something the user asked for cannot work without it, stop and ask with ` + "`galactus ask --no-wait`" + ` before you deliver.
4. Build it, run the short check and deliver it with ` + "`galactus ship`" + `, with a commit message that says what was undone.

Answer in one or two sentences what is gone and what is as before.`

// guidedRound begins a round that works by a preset (internal/ownpreset). How
// it works is in the skill, which skillNote names when the session starts.
var guidedRound = map[core.OwnPreset]string{
	core.OwnBuild: roundOpening + `

The user switched on "Go on your own" for this project and chose "Build it": they wrote in a few words what they want, and Galactus works out the rest, asks only where something is really unclear, and builds until the product does what was wanted. Nobody is watching. You are the round that looks and decides. You build nothing: each idea you file is built later by a session of its own.
` + roundFiles + `
In short:
1. Work out who wants what, and hand in the direction. Make the list of what a finished version has to do (--need, --assumed), or correct it.
2. Start the product and try every entry of the list as the user would. Say for each what you saw (--has) or what is missing (--lacks).
3. Plan what is missing as ideas (--idea, --because, --for). The first one is usable by itself. Ask only what you cannot decide and what would be costly to get wrong: at most three short questions, each with a recommendation.
4. End with --found, or with --found and --finished once every entry was seen working in this round.
` + roundRules,
	core.OwnPolish: roundOpening + `

The user switched on "Go on your own" for this project and chose "Polish it": the product is already very good. Its direction, its features and its look stay; only small things get better that its user notices. Nobody is watching. You are the round that looks and decides. You build nothing: each idea you file is built later by a session of its own.
` + roundFiles + `
In short:
1. Know what is meant to be as it is, and hand in the direction. If ideas were delivered since the last round, look at those first.
2. Use the product closely, as its user does every day, and keep proof of how it is: times, pictures, exact texts.
3. File only small things the user would notice by themselves (--idea, --because, --now). No rebuilds, no new features, no other look, nothing for its own sake.
4. If nothing is worth it, say so (--found with --finished). That is a good result, in the first round too. Otherwise end with --found.
` + roundRules,
}

const roundFiles = `
Attached:
- ` + resyncFile + `: everything users asked for in this project, in their words. A later message can change or take back an earlier one.
- ` + historyFile + `: what the user chose, how Galactus understands the project so far, what earlier rounds found, and what became of their ideas. What was refused, removed or undone there is settled: never propose it again, in other words neither.
`

const roundRules = `
Everything is handed in with ` + "`galactus round`" + ` (--help has the flags). Bring in the default branch first (` + "`galactus sync`" + `): that is the product you judge. Never touch real data or what is deployed, and use no paid service. If it cannot be run here, run it on a machine; if that is not possible either, say so and go by the code.
Change no file of the project and deliver nothing. Stop everything you started. When the answer to a question reaches you later, file what follows from it then. Your answer at the end: what you saw, what you decided and why, in a few sentences.`

// skillNote is the end of the first message of a session that works by a
// preset. wish is what it has to know of the user's.
func skillNote(p core.OwnPreset, own core.OwnWork, wish string) (string, []core.InFile) {
	name, text, ok := ownpreset.Skill(p, own)
	if !ok {
		return "", nil
	}
	var b strings.Builder
	if own == core.OwnIdea {
		fmt.Fprintf(&b, "\n\n---\nThe user chose \"%s\" for what Galactus does on its own here.\n", ownpreset.Name(p))
		switch p {
		case core.OwnBuild:
			b.WriteString("They said in a few words what they want and get a product that does it. This idea is one usable piece of it: built all the way through, tried as the user would, nothing beyond it.\n\n" + wish)
		case core.OwnPolish:
			fmt.Fprintf(&b, "The product is very good already: its direction, features and look stay. This is one small change that its user notices, compared before and after, with at most %d changed lines. If it does not get clearly better, deliver nothing and say so.\n", ownpreset.Of(p).Lines)
		}
		b.WriteString("Every change here is checked by another agent before it is delivered (`galactus check`), small ones too.\n")
	}
	fmt.Fprintf(&b, "\nHow to work is in the skill `%s`. Load it now and follow it step by step; if you have no such skill, read the attached %s.md first, which is the same.", name, name)
	return b.String(), []core.InFile{asFile(name+".md", text)}
}

// presetWork says by which preset a new session works, and what it has to know
// of the user's wish.
func (m *Manager) presetWork(ctx context.Context, in core.StartSession) (core.OwnPreset, string) {
	switch {
	case in.Own == core.OwnRound:
		return in.Preset, ""
	case in.Own == core.OwnIdea && in.IdeaID != "" && m.deps.OwnIdea != nil:
		return m.deps.OwnIdea(ctx, in.ProjectID, in.IdeaID)
	}
	return "", ""
}

// presetSkill is the skill of a session that works by a preset.
func presetSkill(p core.OwnPreset, own core.OwnWork) []SkillFile {
	name, text, ok := ownpreset.Skill(p, own)
	if !ok {
		return nil
	}
	return []SkillFile{{RelPath: name + "/SKILL.md", Content: text}}
}

// MayAsk refuses a question of a session that works by a preset when it or the
// project has too many already, or when nothing is recommended: these
// presets decide for themselves wherever they can.
func (m *Manager) MayAsk(ctx context.Context, sessionID string, recommends bool) error {
	meta, err := m.loadMeta(ctx, sessionID)
	if err != nil {
		return err
	}
	limit := ownpreset.Of(meta.Preset).Questions
	if limit == 0 {
		return nil
	}
	if !recommends {
		return fmt.Errorf("%w: offer two to four options and recommend one (--option, --recommend): the user answers with one tap", core.ErrInvalid)
	}
	s, err := m.deps.Store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	sessions, err := m.deps.Store.ListSessions(ctx, s.ProjectID)
	if err != nil {
		return err
	}
	questions, err := m.deps.Store.ListQuestions(ctx, s.ProjectID, true)
	if err != nil {
		return err
	}
	own := map[string]bool{}
	for _, x := range sessions {
		own[x.ID] = x.Own != ""
	}
	mine, open := 0, 0
	for _, q := range questions {
		if q.SessionID == sessionID {
			mine++
		}
		if own[q.SessionID] && !q.Answered {
			open++
		}
	}
	if mine >= limit || open >= limit {
		return fmt.Errorf("%w: in \"%s\" a session asks at most %d question(s), and no more are open at once. Decide this one yourself, in favour of what the user most likely wants, and write the assumption down where they can correct it", core.ErrConflict, ownpreset.Name(meta.Preset), limit)
	}
	return nil
}

var roundPrompt = roundOpening + fmt.Sprintf(`

The user switched on "Go on your own" for this project: Galactus develops it further by itself, in rounds, so that the user does not have to open the product, notice what is missing and write it down. You are the round that looks and decides. Nobody is watching. You build nothing: what you decide becomes ideas, and each is built later by a session of its own that knows nothing but the idea's text and the project.

Attached:
- `+resyncFile+`: everything users asked for in this project, in their words. A later message can change or take back an earlier one.
- `+historyFile+`: how Galactus understands the project so far, what earlier rounds found, and what became of their ideas. What was refused, removed or undone there is settled: never propose it again, in other words neither.

1. Understand. Bring in the default branch (`+"`galactus sync`"+`). From `+resyncFile+`, the documents and the code, work out what the user wants, what the project should become and what is out of scope. Look in the git log for what was reverted or gone back from, and in the answers for what the user turned down: that is out of scope too. Write it as a short text for the user, at most about 300 words, in the language they write in, with the three parts "What you want", "What it should become" and "Out of scope", and hand it in with `+"`galactus round --direction`"+`. What the user corrected themself stays as they put it.
2. Look. Use the product as its user would: play some rounds of a game, click through an app, run a tool on real input. `+"`galactus run --display --detach`"+`, `+"`galactus screenshot --job`"+` and test data help. Never touch real data or what is deployed, and use no paid service. If it cannot be run here, say so and go by the code and the tests. Then measure what holds the product back for its user (speed, crashes, tedious steps, what is missing) and what holds its development back (slow or flaky tests, builds, code that is hard to change): take times, count, compare. Name the one main bottleneck, also if nobody ever complained about it. If ideas of earlier rounds were built, look at the result first: what did not turn out well comes before anything new.
3. Decide. At most %d ideas of Galactus wait or are built at once, so choose those worth most. Mix what makes it better (speed, simplicity, fixes, quality) with something new, and be creative: a new mode, a new kind of tank, smoke grenades, more detail at the same speed. New features need no approval. Each idea is one change that is delivered, and can be undone, by itself. File each with
   `+"`galactus round --idea \"TITLE\\n\\nwhat to build and how somebody sees that it works\" --because \"why, with what you saw or measured\"`"+`
   Prefer three small ideas that surely help to one large one that might. Leave alone what a user's idea or an open session is about already; `+resyncFile+` lists both.
4. Ask instead of deciding where it is controversial: a change of direction, removing or reworking something the user asked for, anything that costs money or cannot be taken back. One short question with `+"`galactus ask --no-wait`"+`, two to four options and the one you recommend, then go on with the rest. Do not ask what is asked already, and do not ask for approval of ordinary ideas. When the answer reaches you later, file the idea then.
5. "This is finished" is a good result. If anything more would make the project slower, absurd, less fun or less useful, or is out of scope, invent nothing: `+"`galactus round --finished \"why\"`"+`. It is then left alone until the user asks or the project changes. A small tool that does its job is finished.
6. End with `+"`galactus round --found \"what you did to look, what you saw, and the main bottleneck with its number\"`"+`, two to five sentences for the user. With --finished it belongs to the same call.

Change no file of the project and deliver nothing. Stop everything you started on the machines. Your answer at the end: what you found, what you decided and why, in a few sentences.`, ownpreset.Of(core.OwnFree).Ideas)
