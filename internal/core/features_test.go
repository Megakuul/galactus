package core

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
)

var updateDocs = flag.Bool("update", false, "write docs/AGENTS-COMPARED.md")

// Every gap names its reason, and the document says the same as the console.
func TestAgentFeatures(t *testing.T) {
	seen := map[string]bool{}
	for _, f := range AgentFeatures() {
		if seen[f.ID] || f.Name == "" {
			t.Errorf("feature %q is there twice or has no name", f.ID)
		}
		seen[f.ID] = true
		for _, a := range ComparedAgents {
			s := f.Agents[a]
			switch s.State {
			case FeatureYes:
				if s != (FeatureSupport{State: FeatureYes}) {
					t.Errorf("%s, %s: a gap where there is none: %+v", f.ID, a, s)
				}
			case FeaturePartly, FeatureNo:
				if s.Why == "" || s.Reason != GapCLI && s.Reason != GapTerms && s.Reason != GapOpen && s.Reason != GapChoice {
					t.Errorf("%s, %s: no reason: %+v", f.ID, a, s)
				}
			default:
				t.Errorf("%s, %s: state %q", f.ID, a, s.State)
			}
		}
	}
	for _, id := range []string{FeatureSideQuestions, FeatureUnattended, FeatureWindows} {
		if !seen[id] {
			t.Errorf("the console asks about %q", id)
		}
	}

	const path = "../../docs/AGENTS-COMPARED.md"
	want := comparedDoc()
	if *updateDocs {
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Errorf("docs/AGENTS-COMPARED.md is not what features.go says (%v); run `go test ./internal/core -run TestAgentFeatures -update`", err)
	}
}

func comparedDoc() string {
	var b strings.Builder
	b.WriteString("# What each agent can do in Galactus\n\n" +
		"Written from `internal/core/features.go`, which the console shows too (Accounts); change it there\n" +
		"and run `go test ./internal/core -run TestAgentFeatures -update`.\n\n")
	fmt.Fprintf(&b, "Versions and terms read on %s: %s. Sources: `spikes/agent-clis.md` and\n`spikes/subscription-usage.md`.\n\n", FeaturesCheckedAt, FeaturesCheckedWith)
	b.WriteString("| Feature |")
	for _, a := range ComparedAgents {
		b.WriteString(" " + a.Name() + " |")
	}
	b.WriteString("\n|---|" + strings.Repeat("---|", len(ComparedAgents)) + "\n")
	word := map[GapReason]string{GapCLI: "CLI", GapTerms: "provider", GapOpen: "not built yet", GapChoice: "left out by choice"}
	var gaps strings.Builder
	for _, f := range AgentFeatures() {
		b.WriteString("| " + f.Name + " |")
		for _, a := range ComparedAgents {
			s := f.Agents[a]
			cell := string(s.State)
			if s.State != FeatureYes {
				cell += " (" + word[s.Reason] + ")"
				fmt.Fprintf(&gaps, "- **%s, %s** (%s): %s\n", f.Name, a.Name(), word[s.Reason], strings.TrimSpace(s.Why+" "+s.Instead))
			}
			b.WriteString(" " + cell + " |")
		}
		b.WriteString("\n")
	}
	b.WriteString("\n## The gaps, their reasons, and what does the job instead\n\n" + gaps.String())
	return b.String()
}
