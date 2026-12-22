package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
)

const delegateUsage = `usage: galactus delegate [--agent A] [--model M] [--effort E]
                         [--file PATH]... [--timeout 30m] PROMPT

Hand one isolated task to another coding agent and wait for its answer.
The control plane starts a session of that agent in this project and in
THIS working tree: the delegate sees your uncommitted work and may edit
files here. It gets PROMPT (- reads it from stdin) and nothing else of your
conversation, so say everything it must know. Its final message is printed
to stdout; then its session is closed. It cannot open pull requests, deploy
or delegate further.

Use it for a task another model is clearly better at, or for an independent
second opinion or review of your work. It is not for splitting ordinary
work: do that yourself. Every call spends the other subscription's usage.

--agent defaults to the project's default agent; name another one to get a
different model's view. --file names files in the working tree the delegate
should start from. At most 2 delegates run for a session at a time (exit 12).
Exit 69 with the reason when the delegate fails, runs into a usage limit or
the timeout, or no account of that kind is free (the message says when one
frees up).

Examples:
  galactus delegate --agent codex --file internal/sched/sched.go "Review the aging logic in this file for starvation bugs. Report findings with line numbers; do not edit."
  galactus delegate --agent claude --timeout 15m "Write table tests for ParseBytes in internal/wire/size_test.go and run them."
`

func (a *app) cmdDelegate(args []string) int {
	fs := a.flags("delegate", delegateUsage)
	agent := fs.String("agent", "", "the delegate's `AGENT`: claude, codex or antigravity (default: the project's default agent)")
	model := fs.String("model", "", "`MODEL` for the delegate's CLI (default: its own)")
	effort := fs.String("effort", "", "reasoning `EFFORT` for the delegate's CLI, where it has one")
	var files []string
	fs.Var(repeatFlag{&files}, "file", "a `PATH` in the working tree the delegate should start from, repeatable")
	timeout := fs.Duration("timeout", 30*time.Minute, "stop the delegate after this long (exit 69)")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	prompt := strings.TrimSpace(strings.Join(pos, " "))
	if prompt == "-" {
		b, err := io.ReadAll(a.stdin)
		if err != nil {
			return a.fail(err)
		}
		prompt = strings.TrimSpace(string(b))
	}
	if prompt == "" {
		return fs.usageErr("no prompt given: say what the delegate should do")
	}
	if *timeout <= 0 {
		return fs.usageErr("--timeout must be positive")
	}
	if len(files) > 0 {
		prompt += "\n\nFiles to start from (paths in the working tree):\n- " + strings.Join(files, "\n- ")
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	fmt.Fprintln(a.stderr, "galactus: delegate started; waiting for its answer")
	var res wire.DelegateResult
	req := wire.DelegateRequest{Agent: *agent, Model: *model, Effort: *effort, Prompt: prompt, Timeout: timeout.String()}
	if err := c.do(context.Background(), "POST", wire.PathDelegate, nil, req, &res); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(res)
	}
	fmt.Fprintln(a.stdout, strings.TrimRight(res.Text, "\n"))
	return 0
}
