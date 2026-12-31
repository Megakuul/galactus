package main

import (
	"flag"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/agentapi/wire"
)

// The command tree for `galactus help --json`. It is generated from the
// commands themselves (their flag sets and help texts), so it cannot drift
// from what they accept. Its field names are a contract like those of every
// other --json output: add fields, do not rename them.

type helpDoc struct {
	Name     string       `json:"name"`
	Summary  string       `json:"summary"`
	Help     string       `json:"help"` // the text of galactus --help
	Env      []envDoc     `json:"env"`
	ExitCode []exitDoc    `json:"exit_codes"`
	Commands []commandDoc `json:"commands"`
	// MCPExcluded lists commands that have no MCP tool, with the reason.
	MCPExcluded map[string]string `json:"mcp_excluded"`
}

type envDoc struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type exitDoc struct {
	Code    int    `json:"code"`
	Meaning string `json:"meaning"`
}

type commandDoc struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
	// Synopsis is the usage line(s) without the leading "usage: ".
	Synopsis []string  `json:"synopsis"`
	Help     string    `json:"help"` // the text of galactus COMMAND --help
	Flags    []flagDoc `json:"flags"`
	// ExitCodes are the codes this command uses besides 0, 2 (usage) and
	// 125 (galactus failed), which every command can return.
	ExitCodes []exitDoc `json:"exit_codes"`
	// PassesExitCode: the remote command's own exit code (0-255) is the
	// exit code of this command.
	PassesExitCode bool `json:"passes_exit_code"`
	// MCPTool is the name of the tool exposing this command, if any.
	MCPTool string `json:"mcp_tool,omitempty"`
}

type flagDoc struct {
	Name string `json:"name"` // without dashes
	// Type is bool, string, int, float, duration, size (8G), list (comma
	// separated, repeatable) or repeat (repeatable, taken verbatim).
	Type    string `json:"type"`
	Arg     string `json:"arg,omitempty"` // placeholder in the help, e.g. NODE
	Default string `json:"default,omitempty"`
	Usage   string `json:"usage"`
}

// summaries are the one-line descriptions of the commands.
var summaries = map[string]string{
	"nodes":       "list the user's machines: hardware, OS, what is free right now",
	"run":         "sync the working tree to a machine and run a command there",
	"matrix":      "run a command on several platforms or machines at once",
	"jobs":        "list this session's jobs",
	"logs":        "print or follow the output of a job",
	"cancel":      "stop a job",
	"fetch":       "copy a file or directory a job created back into the sandbox",
	"ask":         "ask the user a question through their inbox",
	"answer":      "get the user's answer to an earlier question",
	"questions":   "list this session's unanswered questions",
	"brief":       "write down what the user really wants, before building; without flags: what they have",
	"round":       "hand in what a round of \"Go on your own\" decided",
	"check":       "have the work checked by an agent that did not build it",
	"tests":       "show how much this project tests, what ran and which tests are unreliable; note such a test",
	"report":      "tell the administrators that a user asked for an attack",
	"screen":      "create (or close) a URL where the user watches and operates a program with a window",
	"screenshot":  "capture the display of a job or the screen of a machine as PNG",
	"artifact":    "hand a file to the user for download, or delete one",
	"artifacts":   "list the files this session handed to the user",
	"sync":        "fetch the project's default branch to merge or rebase onto",
	"ship":        "deliver the session's commits: onto the default branch, or as a pull request, as the project is set",
	"pr":          "the older name of ship",
	"delegate":    "hand one isolated task to another coding agent and wait for its answer",
	"imagine":     "generate pictures: designs the user chooses from, views, textures and key poses for a 3D model",
	"compare":     "put a picture and what was built after it side by side, or key poses and the frames of an animation, for a few rounds of corrections",
	"make3d":      "have a paid service turn pictures of an object into a textured 3D model (GLB)",
	"edit3d":      "have a paid service cut a 3D model (GLB) into parts, or give it a skeleton and movements",
	"shrink3d":    "make a heavy 3D model light enough for a game, with its detail baked into the textures",
	"clusters":    "list the clusters this project can be deployed to and what of it runs there",
	"deploy":      "deploy a commit to a cluster and follow it until live",
	"deployments": "list this project's deployments and rollbacks",
	"deploy-logs": "print or follow the log of a deployment",
	"rollback":    "return a cluster to the version that ran before",
	"backup":      "back up this project's data in a cluster now",
	"backups":     "show backup state and snapshots in a cluster",
	"status":      "show the session, project, branch, questions, jobs",
	"models":      "list the models and reasoning efforts each agent CLI offers",
	"doctor":      "check what works right now",
	"mcp":         "serve these commands as Model Context Protocol tools on stdio",
}

var globalExits = []exitDoc{
	{0, "success"},
	{wire.ExitNotFound, "not found: no such job, question, machine, cluster, deployment, file; check: something to fix, or no verdict"},
	{wire.ExitUsage, "usage error or request rejected at once; nothing was started"},
	{wire.ExitNotAnswered, "the question is not answered yet, or the check (ship: the project's checks) still runs: run it again"},
	{wire.ExitDeployFailed, "deployment failed or was canceled by the user; the cluster still runs what it ran before"},
	{wire.ExitDeployReverted, "deployment started, found broken, taken back automatically"},
	{wire.ExitConflict, "busy: another operation runs (in the cluster), or a per-session limit is reached; retry later. ship: the default branch moved; sync, rebase or merge, ship again"},
	{wire.ExitDeployAttention, "the state of the cluster is unknown or wrong; tell the user"},
	{wire.ExitHostKeyChanged, "a machine's SSH host key changed; tell the user, do not retry"},
	{wire.ExitUnavailable, "the feature is not configured on this control plane"},
	{wire.ExitNoCapacity, "no machine can take the job now"},
	{wire.ExitFailure, "galactus itself failed"},
	{wire.ExitForbidden, "not allowed (machine setting, owner's consent)"},
	{wire.ExitSIGINT, "interrupted by SIGINT; a remote job that was not detached was canceled"},
	{wire.ExitSIGTERM, "interrupted by SIGTERM"},
}

// commandExits lists per command the codes from globalExits it uses besides
// 0, 2 and 125.
var commandExits = map[string][]int{
	"nodes":       {},
	"run":         {wire.ExitNoCapacity, wire.ExitConflict, wire.ExitSIGINT, wire.ExitSIGTERM},
	"matrix":      {1, wire.ExitNoCapacity, wire.ExitConflict, wire.ExitSIGINT, wire.ExitSIGTERM},
	"jobs":        {},
	"logs":        {wire.ExitNotFound, wire.ExitSIGINT},
	"cancel":      {wire.ExitNotFound},
	"fetch":       {wire.ExitNotFound, wire.ExitNoCapacity, wire.ExitConflict, wire.ExitSIGINT},
	"ask":         {wire.ExitNotAnswered, wire.ExitConflict, wire.ExitSIGINT},
	"answer":      {wire.ExitNotFound, wire.ExitNotAnswered, wire.ExitSIGINT},
	"questions":   {},
	"brief":       {wire.ExitUnavailable, wire.ExitForbidden},
	"round":       {wire.ExitNotFound, wire.ExitConflict, wire.ExitUnavailable, wire.ExitForbidden},
	"check":       {wire.ExitNotFound, wire.ExitNotAnswered, wire.ExitUnavailable, wire.ExitForbidden},
	"report":      {wire.ExitConflict, wire.ExitUnavailable},
	"screen":      {wire.ExitNotFound, wire.ExitConflict, wire.ExitUnavailable, wire.ExitForbidden},
	"screenshot":  {wire.ExitNotFound, wire.ExitForbidden},
	"artifact":    {wire.ExitNotFound, wire.ExitUnavailable},
	"artifacts":   {wire.ExitUnavailable},
	"sync":        {wire.ExitUnavailable},
	"ship":        {wire.ExitNotAnswered, wire.ExitConflict},
	"pr":          {wire.ExitNotAnswered, wire.ExitConflict},
	"delegate":    {wire.ExitConflict, wire.ExitUnavailable, wire.ExitForbidden},
	"imagine":     {wire.ExitNotFound, wire.ExitNotAnswered, wire.ExitConflict, wire.ExitUnavailable, wire.ExitForbidden},
	"compare":     {wire.ExitNotFound, wire.ExitConflict},
	"make3d":      {wire.ExitNotFound, wire.ExitConflict, wire.ExitUnavailable, wire.ExitForbidden},
	"edit3d":      {wire.ExitNotFound, wire.ExitConflict, wire.ExitUnavailable, wire.ExitForbidden},
	"shrink3d":    {wire.ExitNotFound, wire.ExitConflict, wire.ExitNoCapacity, wire.ExitSIGINT, wire.ExitSIGTERM},
	"clusters":    {wire.ExitUnavailable},
	"deploy":      {wire.ExitNotFound, wire.ExitNotAnswered, wire.ExitDeployFailed, wire.ExitDeployReverted, wire.ExitConflict, wire.ExitDeployAttention, wire.ExitHostKeyChanged, wire.ExitUnavailable, wire.ExitSIGINT},
	"deployments": {wire.ExitNotFound, wire.ExitUnavailable},
	"deploy-logs": {wire.ExitNotFound, wire.ExitDeployFailed, wire.ExitDeployReverted, wire.ExitDeployAttention, wire.ExitUnavailable, wire.ExitSIGINT},
	"rollback":    {wire.ExitNotFound, wire.ExitDeployFailed, wire.ExitDeployReverted, wire.ExitConflict, wire.ExitDeployAttention, wire.ExitHostKeyChanged, wire.ExitUnavailable, wire.ExitSIGINT},
	"backup":      {wire.ExitNotFound, wire.ExitConflict, wire.ExitHostKeyChanged, wire.ExitUnavailable},
	"backups":     {wire.ExitNotFound, wire.ExitUnavailable},
	"status":      {},
	"models":      {wire.ExitNotFound},
	"doctor":      {},
	"mcp":         {},
}

var passesExitCode = map[string]bool{"run": true, "logs": true}

func exitMeaning(code int) string {
	for _, e := range globalExits {
		if e.Code == code {
			return e.Meaning
		}
	}
	return ""
}

// commandFlags runs a command's --help in-process with its output discarded
// and returns the flag set it built, and its help text.
func (a *app) commandFlags(name string) (*flagSet, string) {
	var got *flagSet
	var out strings.Builder
	sub := *a
	sub.stdout, sub.stderr = &out, io.Discard
	sub.onFlags = func(f *flagSet) { got = f }
	commands[name](&sub, []string{"--help"})
	return got, out.String()
}

var argNameRE = regexp.MustCompile("`([^`]*)`")

func flagDocs(fs *flagSet) []flagDoc {
	out := []flagDoc{}
	if fs == nil {
		return out
	}
	fs.VisitAll(func(f *flag.Flag) {
		d := flagDoc{Name: f.Name, Default: f.DefValue}
		if m := argNameRE.FindStringSubmatch(f.Usage); m != nil {
			d.Arg = m[1]
		}
		_, d.Usage = flag.UnquoteUsage(f)
		switch v := f.Value.(type) {
		case listFlag:
			d.Type = "list"
		case repeatFlag:
			d.Type = "repeat"
		case sizeFlag:
			d.Type = "size"
		default:
			if bf, ok := v.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
				d.Type = "bool"
			} else {
				typ := fmt.Sprintf("%T", f.Value)
				switch typ {
				case "*flag.float64Value":
					d.Type = "float"
				case "*flag.intValue":
					d.Type = "int"
				case "*flag.durationValue":
					d.Type = "duration"
				default:
					d.Type = "string"
				}
			}
		}
		if d.Default == "false" || d.Default == "0" || d.Default == "0s" {
			d.Default = ""
		}
		out = append(out, d)
	})
	return out
}

func (a *app) helpTree() helpDoc {
	doc := helpDoc{
		Name:        "galactus",
		Summary:     strings.SplitN(helpText, "\n", 2)[0],
		Help:        helpText,
		Env:         []envDoc{{wire.EnvSocket, "path of the session's unix socket to the control plane; set by Galactus inside every session"}},
		ExitCode:    globalExits,
		Commands:    []commandDoc{},
		MCPExcluded: mcpExcluded,
	}
	toolOf := map[string]string{}
	for _, t := range mcpTools() {
		if t.cli != "" {
			toolOf[t.cli] = t.name
		}
	}
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		fs, help := a.commandFlags(n)
		cd := commandDoc{Name: n, Summary: summaries[n], Help: help, Flags: flagDocs(fs), ExitCodes: []exitDoc{}, PassesExitCode: passesExitCode[n], MCPTool: toolOf[n]}
		for _, l := range strings.Split(help, "\n") {
			l = strings.TrimSpace(l)
			if s, ok := strings.CutPrefix(l, "usage: "); ok {
				cd.Synopsis = append(cd.Synopsis, s)
			} else if strings.HasPrefix(l, "galactus "+n) && len(cd.Synopsis) > 0 {
				cd.Synopsis = append(cd.Synopsis, l)
			} else if len(cd.Synopsis) > 0 {
				break
			}
		}
		for _, c := range commandExits[n] {
			cd.ExitCodes = append(cd.ExitCodes, exitDoc{c, exitMeaning(c)})
		}
		if n == "matrix" {
			cd.ExitCodes[0].Meaning = "a command failed in at least one run"
		}
		doc.Commands = append(doc.Commands, cd)
	}
	return doc
}
