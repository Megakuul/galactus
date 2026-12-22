package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

const modelsUsage = `usage: galactus models [--json] [AGENT]

Lists the models each agent CLI (claude, codex, ...) offers to the user's
accounts, as the CLI itself reported them: MODEL is the exact ID, NAME the
display name, RESOLVES TO the exact model an alias stands for right now,
EFFORTS the reasoning efforts weakest first with the default marked *,
NOTES says which model the CLI uses by default and which are legacy. A line
per agent gives the CLI version, the plans and when this was checked.
AGENT limits the list to one agent; exit 1 if nothing is known about it.

These are the exact IDs to name when asking the user to start or hand off a
session on a specific model. This session's own model is in
"galactus status". --json adds descriptions and features.
`

func (a *app) cmdModels(args []string) int {
	fs := a.flags("models", modelsUsage)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) > 1 {
		return fs.usageErr("unexpected argument %q", pos[1])
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	catalog := map[core.AgentKind]core.AgentCatalog{}
	if err := c.do(context.Background(), "GET", wire.PathModels, nil, nil, &catalog); err != nil {
		return a.fail(err)
	}
	if len(pos) == 1 {
		agent := core.AgentKind(strings.ToLower(pos[0]))
		one, known := catalog[agent]
		if !known && len(catalog) > 0 {
			fmt.Fprintf(a.stderr, "galactus: no models known for agent %q; known: %s\n", pos[0], strings.Join(catalogAgents(catalog), ", "))
			return wire.ExitNotFound
		}
		catalog = map[core.AgentKind]core.AgentCatalog{}
		if known {
			catalog[agent] = one
		}
	}
	if *asJSON {
		return a.printJSON(catalog)
	}
	if len(catalog) == 0 {
		fmt.Fprintln(a.stdout, `no models known: no account has been checked yet. The user can press "Check now" under Accounts`)
		return 0
	}
	writeModelsTable(a.stdout, catalog, time.Now())
	return 0
}

func catalogAgents(catalog map[core.AgentKind]core.AgentCatalog) []string {
	names := make([]string, 0, len(catalog))
	for k := range catalog {
		names = append(names, string(k))
	}
	slices.Sort(names)
	return names
}

// writeModelsTable prints a line per agent about the report itself, then one
// line per model with the agent repeated so that it can be grepped.
func writeModelsTable(w io.Writer, catalog map[core.AgentKind]core.AgentCatalog, now time.Time) {
	agents := catalogAgents(catalog)
	for _, name := range agents {
		c := catalog[core.AgentKind(name)]
		var parts []string
		if c.CLIVersion != "" {
			parts = append(parts, "CLI "+c.CLIVersion)
		}
		if len(c.Plans) > 0 {
			parts = append(parts, "plans "+strings.Join(c.Plans, ", "))
		}
		if !c.CheckedAt.IsZero() {
			parts = append(parts, "checked "+ago(now.Sub(c.CheckedAt))+" ago")
		}
		fmt.Fprintf(w, "%s: %s\n", name, orDash(strings.Join(parts, "; ")))
	}
	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tMODEL\tNAME\tRESOLVES TO\tEFFORTS\tNOTES")
	for _, name := range agents {
		for _, m := range catalog[core.AgentKind(name)].Models {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
				name, m.ID, orDash(m.Name), orDash(m.Resolved), orDash(effortsText(m)), orDash(modelNotes(m)))
		}
	}
	tw.Flush()
}

func effortsText(m core.Model) string {
	out := make([]string, len(m.Efforts))
	for i, e := range m.Efforts {
		if e == m.DefaultEffort {
			e += "*"
		}
		out[i] = e
	}
	return strings.Join(out, ",")
}

func modelNotes(m core.Model) string {
	var notes []string
	if m.Default {
		notes = append(notes, "default")
	}
	if m.Legacy {
		notes = append(notes, "legacy")
	}
	return strings.Join(notes, ", ")
}
