package usageprobe

import (
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// Unattended reports whether a provider lets its CLI work on a personal plan
// without a user having asked for it.
func Unattended(kind core.AgentKind) bool {
	pol, ok := PolicyFor(kind)
	return !ok || pol.Background
}

// StandIns are the agents that do for a project what kind may not do by
// itself (core.Project.StandIn); none if the project wants none.
func StandIns(p core.Project) []core.AgentKind {
	all := []core.AgentKind{core.AgentClaude, core.AgentCodex}
	if p.StandIn == "" || p.StandIn == core.StandInAuto {
		return all
	}
	return slices.DeleteFunc(all, func(k core.AgentKind) bool { return string(k) != p.StandIn })
}

// StandInWhy says why an agent of StandIns does the work, for people to read.
func StandInWhy(kind core.AgentKind) string {
	return "the provider of " + kind.Name() + " does not support work that starts by itself on personal plans"
}

// Names lists agents for people to read: "Claude or Codex".
func Names(kinds []core.AgentKind) string {
	var out []string
	for _, k := range kinds {
		out = append(out, k.Name())
	}
	return strings.Join(out, " or ")
}
