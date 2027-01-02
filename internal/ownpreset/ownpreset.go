// Package ownpreset has what makes the presets of "Go on your own" different
// (decision D207): the limits Galactus keeps itself, and the working methods of
// the rounds, of the sessions that build their ideas and of the check before
// delivery.
//
// The methods are Agent Skills, written into the session's own skills directory,
// which Claude Code, Codex and Antigravity read. The first message names the skill
// and its file, and has in short what must hold even if the skill is not read.
package ownpreset

import (
	"embed"
	"io/fs"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Limits are what holds whatever a model does.
type Limits struct {
	// Ideas is how many ideas of Galactus wait, are built or wait for the
	// user in one project at once.
	Ideas int
	// IdeaText is how long the text of an idea may be, in characters.
	IdeaText int
	// Lines is how many lines one idea may change, 0 for any number.
	Lines int
	// Questions is how many of its questions may be unanswered in the
	// project, and how many one session may ask; 0: as in every session.
	Questions int
	// Rounds is how many rounds follow each other without a word of the user.
	Rounds int
	// EmptyWait is the time to the next round after one that had no idea and
	// did not call the project finished.
	EmptyWait time.Duration
	// Settled is how old "finished" is at least before a change of the
	// project has it looked at again; 0: only when the user wants it.
	Settled time.Duration
}

// Of returns the limits of a preset.
func Of(p core.OwnPreset) Limits {
	switch p {
	case core.OwnBuild:
		// More ideas, because they build on each other and mostly wait in
		// line. What was wanted is there once; a later change by the user is no
		// reason to build on.
		return Limits{Ideas: 5, IdeaText: 4000, Questions: 3, Rounds: 15, EmptyWait: 6 * time.Hour}
	case core.OwnPolish:
		return Limits{Ideas: 6, IdeaText: 900, Lines: 150, Questions: 1, Rounds: 5, EmptyWait: 24 * time.Hour, Settled: 24 * time.Hour}
	}
	return Limits{Ideas: 3, IdeaText: 4000, EmptyWait: 24 * time.Hour, Settled: 6 * time.Hour}
}

// Valid reports whether there is such a preset.
func Valid(p core.OwnPreset) bool {
	return p == core.OwnFree || p == core.OwnBuild || p == core.OwnPolish
}

// Guided reports whether a preset has a method of its own.
func Guided(p core.OwnPreset) bool { return p == core.OwnBuild || p == core.OwnPolish }

// Name is what the user reads.
func Name(p core.OwnPreset) string {
	switch p {
	case core.OwnBuild:
		return "Build it"
	case core.OwnPolish:
		return "Polish it"
	}
	return "Free hand"
}

//go:embed build polish
var files embed.FS

// Skill returns the name and the text of the skill for a kind of session; ok
// is false where there is none.
func Skill(p core.OwnPreset, own core.OwnWork) (name, text string, ok bool) {
	if !Guided(p) || own != core.OwnRound && own != core.OwnIdea {
		return "", "", false
	}
	name = "galactus-" + string(p) + "-" + string(own)
	b, err := fs.ReadFile(files, string(p)+"/"+name+"/SKILL.md")
	return name, string(b), err == nil
}

// Check is what the agent that checks an idea's work goes by besides what
// holds for all work, "" for nothing.
func Check(p core.OwnPreset) string {
	if !Guided(p) {
		return ""
	}
	b, _ := fs.ReadFile(files, string(p)+"/check.md")
	return strings.TrimSpace(string(b))
}
