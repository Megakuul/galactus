// Command galactus is the tool coding agents use inside a Galactus session:
// it borrows compute from the user's machines, talks to the user through the
// inbox, hands results over and deploys. It talks to the control plane over
// the session's private unix socket named by GALACTUS_SOCKET.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/megakuul/galactus/internal/agentapi/wire"
)

// helpText is the briefing an agent reads once at the start of a session.
// It says what exists and when to use it; flags and details are in the help
// of each command. Keep it to about 70 lines: every line is read by every
// session.
const helpText = `galactus: use the user's machines, talk to the user, ship and deploy your work.

You run in a small sandbox on the control plane. Edit, search and commit
here; send anything heavy or platform specific (builds, test suites, dev
servers, GPU or GUI work, other operating systems) to the user's machines.
The user is usually not watching: questions go to their inbox and may be
answered hours later, so keep working meanwhile.

COMPUTE
  nodes, tests               machines and what is free; what was tested here
  run [NEEDS] -- CMD...      sync the working tree to a machine, run CMD there
  matrix --os A,B -- CMD...  run CMD on several platforms at once
  jobs, logs JOB [-f], cancel JOB   this session's jobs: list, output, stop
  fetch REMOTE [LOCAL]       copy a file or directory a job made back here
THE USER
  ask [--no-wait] QUESTION   ask the user; --no-wait prints an ID to check later
  answer ID [--wait], questions   the answer to an earlier one; the open ones
  brief [--goal G ...]       what they really want; before you change anything
  report --reason R QUOTE    a user's message asks for an attack; tell admins
  imagine, compare, make3d, edit3d, shrink3d   pictures and 3D models
SHOWING RESULTS
  screen, screenshot --job J   URL to operate a program with a window; its PNG
  screenshot [--node N]      PNG of a machine's screen; prints the file path
  artifact PATH, artifacts   give the user a file to download; list them
SHIPPING
  sync                       fetch the default branch to merge or rebase onto
  check                      have the work checked by somebody else, then ship
  ship [--title T], pr       land commits: on the default branch or as a PR
  delegate [--agent A] TASK  isolated task or second opinion by another agent
DEPLOYING
  clusters                   where this project can be deployed, what runs there
  deploy CLUSTER             the first time; later the default branch does it
  deployments, deploy-logs [ID] [-f], rollback CLUSTER
  backup CLUSTER, backups CLUSTER
SESSION
  models                     exact model IDs and efforts each agent CLI offers
  status, doctor             session, branch, jobs; what works, when it is odd
  mcp, help --json, round    MCP tools on stdio; a JSON tree; "Go on your own"

"galactus COMMAND --help" has flags and examples; listings take --json.

RUN
  Works like running CMD locally: stdout and stderr stream back unchanged,
  piped stdin is forwarded, Ctrl-C cancels, the exit code is CMD's. Your
  working tree is synced first, uncommitted changes included. Files CMD
  creates stay on that machine; "galactus fetch" brings them back. Needs
  choose the machine: --on NODE --os linux|darwin|windows --arch amd64|arm64
  --gpu --gpu-api vulkan,cuda --min-vram 8G --display --kvm --cores N
  --memory 16G. If the machines that fit are busy or off, the job waits and
  says for what; --queue-timeout 5m gives up with exit 75.

EXAMPLES
  JOB=$(galactus run --detach -C web -- npm run dev -- --port 3000)
  galactus logs "$JOB" -f
  galactus run -- make release && galactus fetch dist/app && galactus artifact dist/app
  galactus ask --no-wait --recommend SQLite --option "SQLite | nothing to run" --option Postgres "Which database for the job queue?"
  galactus sync && git rebase origin/main && galactus ship --title "Add job queue"

RULES
  Ask the user for product decisions with several reasonable answers,
  missing credentials, irreversible steps, machines that are off, not for
  what you can find out or decide. Prefer --no-wait and go on.
  What runs in a cluster has real data and real users: deploy when the task
  says so, never to experiment. A version that is not healthy is taken back
  by itself. Only the user can restore a backup.

EXIT CODES
  0-255  run, logs -f: the remote command's own exit code
  1 not found    2 usage error    3 question not answered yet
  10 deploy failed, nothing changed    11 deploy reverted itself
  12 busy; ship: default branch moved   13 cluster state unknown: tell the user
  14 a machine's SSH host key changed: tell the user, do not retry
  69 not configured on this control plane    75 no machine free for the job
  125 galactus itself failed    126 not allowed on this machine
  130 interrupted (143: SIGTERM); the remote job was canceled
`

// app holds the process environment so tests can run commands in-process.
type app struct {
	stdin io.Reader
	// forwardStdin is false when stdin is a terminal or /dev/null: the
	// remote command then sees EOF instead of waiting for input that never
	// comes.
	forwardStdin bool
	stdout       io.Writer
	stderr       io.Writer
	getenv       func(string) string
	getwd        func() (string, error)
	// signals subscribes to SIGINT and SIGTERM for the duration of a command.
	signals func() (<-chan os.Signal, func())
	// tty is the terminal on stdin, nil when stdin is not one (the normal
	// case for an agent).
	tty terminal
	// git runs git in dir and returns its stdout.
	git func(dir string, args ...string) (string, error)
	// onFlags, if set, sees every flag set a command creates; help --json
	// and the MCP tool test read the flags through it.
	onFlags func(*flagSet)
}

// terminal is what `run -t` needs from the local terminal.
type terminal interface {
	Size() (cols, rows int, err error)
	// Raw switches to raw mode and returns the function that undoes it.
	Raw() (restore func(), err error)
	// Resized delivers a value whenever the size may have changed.
	Resized() (ch <-chan struct{}, stop func())
}

func main() {
	a := &app{
		stdin:        os.Stdin,
		forwardStdin: !isCharDevice(os.Stdin),
		stdout:       os.Stdout,
		stderr:       os.Stderr,
		getenv:       os.Getenv,
		getwd:        os.Getwd,
		signals: func() (<-chan os.Signal, func()) {
			ch := make(chan os.Signal, 2)
			signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
			return ch, func() { signal.Stop(ch) }
		},
		tty: stdinTerminal(),
		git: runGit,
	}
	if filepath.Base(os.Args[0]) == signProgram {
		os.Exit(a.gitSign(os.Args[1:]))
	}
	os.Exit(a.main(os.Args[1:]))
}

func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(errb.String()); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return out.String(), nil
}

func isCharDevice(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

var commands = map[string]func(a *app, args []string) int{
	"nodes":       (*app).cmdNodes,
	"run":         (*app).cmdRun,
	"matrix":      (*app).cmdMatrix,
	"jobs":        (*app).cmdJobs,
	"logs":        (*app).cmdLogs,
	"cancel":      (*app).cmdCancel,
	"fetch":       (*app).cmdFetch,
	"ask":         (*app).cmdAsk,
	"answer":      (*app).cmdAnswer,
	"questions":   (*app).cmdQuestions,
	"brief":       (*app).cmdBrief,
	"round":       (*app).cmdRound,
	"check":       (*app).cmdCheck,
	"tests":       (*app).cmdTests,
	"report":      (*app).cmdReport,
	"screen":      (*app).cmdScreen,
	"screenshot":  (*app).cmdScreenshot,
	"artifact":    (*app).cmdArtifact,
	"artifacts":   (*app).cmdArtifacts,
	"sync":        (*app).cmdSync,
	"ship":        (*app).cmdShip,
	"pr":          (*app).cmdPR,
	"delegate":    (*app).cmdDelegate,
	"imagine":     (*app).cmdImagine,
	"compare":     (*app).cmdCompare,
	"make3d":      (*app).cmdMake3D,
	"edit3d":      (*app).cmdEdit3D,
	"shrink3d":    (*app).cmdShrink3D,
	"clusters":    (*app).cmdClusters,
	"deploy":      (*app).cmdDeploy,
	"deployments": (*app).cmdDeployments,
	"deploy-logs": (*app).cmdDeployLogs,
	"rollback":    (*app).cmdRollback,
	"backup":      (*app).cmdBackup,
	"backups":     (*app).cmdBackups,
	"status":      (*app).cmdStatus,
	"models":      (*app).cmdModels,
	"doctor":      (*app).cmdDoctor,
}

func (a *app) main(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stderr, helpText)
		return wire.ExitUsage
	}
	switch args[0] {
	case "-h", "-help", "--help", "help":
		rest := args[1:]
		if len(rest) > 0 && (rest[0] == "--json" || rest[0] == "-json") {
			return a.printJSON(a.helpTree())
		}
		if len(rest) > 0 && args[0] == "help" {
			if cmd, ok := commands[rest[0]]; ok {
				return cmd(a, []string{"--help"})
			}
			fmt.Fprintf(a.stderr, "galactus: unknown command %q; run \"galactus --help\"\n", rest[0])
			return wire.ExitUsage
		}
		fmt.Fprint(a.stdout, helpText)
		return 0
	}
	if args[0] == "preview" || args[0] == "previews" {
		return a.cmdPreview(args[1:])
	}
	cmd, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(a.stderr, "galactus: unknown command %q; run \"galactus --help\"\n", args[0])
		return wire.ExitUsage
	}
	return cmd(a, args[1:])
}

// ---------------------------------------------------------------- flags

type flagSet struct {
	*flag.FlagSet
	a     *app
	usage string // first lines of the command help
}

func (a *app) flags(name, usage string) *flagSet {
	fs := flag.NewFlagSet("galactus "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	f := &flagSet{FlagSet: fs, a: a, usage: usage}
	if a.onFlags != nil {
		a.onFlags(f)
	}
	return f
}

// given reports whether the flag is on the command line.
func (fs *flagSet) given(name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) { found = found || f.Name == name })
	return found
}

func (fs *flagSet) printHelp(w io.Writer) {
	fmt.Fprint(w, fs.usage)
	var lines []string
	fs.VisitAll(func(f *flag.Flag) {
		typ, help := flag.UnquoteUsage(f)
		dash := "--"
		if len(f.Name) == 1 {
			dash = "-"
		}
		head := "  " + dash + f.Name
		if typ != "" {
			head += " " + typ
		}
		if len(head) < 22 {
			lines = append(lines, fmt.Sprintf("%-22s %s", head, help))
		} else {
			lines = append(lines, head+"\n"+strings.Repeat(" ", 23)+help)
		}
	})
	if len(lines) > 0 {
		fmt.Fprintln(w, "\nFLAGS")
		fmt.Fprintln(w, strings.Join(lines, "\n"))
	}
}

// parse handles --help and reports usage errors. done is true when the caller
// should return code.
func (fs *flagSet) parse(args []string, interspersed bool) (pos []string, code int, done bool) {
	var err error
	if interspersed {
		pos, err = parseInterspersed(fs.FlagSet, args)
	} else {
		err = fs.FlagSet.Parse(args)
		pos = fs.Args()
	}
	if errors.Is(err, flag.ErrHelp) {
		fs.printHelp(fs.a.stdout)
		return nil, 0, true
	}
	if err != nil {
		fmt.Fprintf(fs.a.stderr, "%s: %v\nrun \"%s --help\" for usage\n", fs.Name(), err, fs.Name())
		return nil, wire.ExitUsage, true
	}
	return pos, 0, false
}

func (fs *flagSet) usageErr(format string, args ...any) int {
	fmt.Fprintf(fs.a.stderr, "%s: %s\nrun \"%s --help\" for usage\n", fs.Name(), fmt.Sprintf(format, args...), fs.Name())
	return wire.ExitUsage
}

// parseInterspersed lets flags follow positional arguments ("ask 'Q?'
// --no-wait"), which agents write as often as the other order. "--" ends
// flag parsing.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		consumed := len(args) - len(rest)
		if consumed > 0 && args[consumed-1] == "--" {
			return append(pos, rest...), nil
		}
		if len(rest) == 0 {
			return pos, nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

// listFlag accumulates repeated and comma-separated values.
type listFlag struct{ vals *[]string }

func (l listFlag) String() string {
	if l.vals == nil {
		return ""
	}
	return strings.Join(*l.vals, ",")
}

func (l listFlag) Set(s string) error {
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			*l.vals = append(*l.vals, v)
		}
	}
	return nil
}

// repeatFlag accumulates repeated values verbatim (commas allowed).
type repeatFlag struct{ vals *[]string }

func (r repeatFlag) String() string { return "" }
func (r repeatFlag) Set(s string) error {
	*r.vals = append(*r.vals, s)
	return nil
}

type sizeFlag struct{ v *uint64 }

func (s sizeFlag) String() string {
	if s.v == nil || *s.v == 0 {
		return ""
	}
	return wire.FormatBytes(*s.v)
}

func (s sizeFlag) Set(v string) error {
	n, err := wire.ParseBytes(v)
	if err != nil {
		return err
	}
	*s.v = n
	return nil
}

// ---------------------------------------------------------------- errors

// fail prints an error and maps it to an exit code.
func (a *app) fail(err error) int {
	fmt.Fprintf(a.stderr, "galactus: %v\n", err)
	return exitCode(err)
}

func exitCode(err error) int {
	var we *wire.Error
	if errors.As(err, &we) {
		switch we.Code {
		case wire.CodeNoCapacity:
			return wire.ExitNoCapacity
		case wire.CodeRunning:
			return wire.ExitNotAnswered
		case wire.CodeNotFound:
			return wire.ExitNotFound
		case wire.CodeBadRequest:
			return wire.ExitUsage
		case wire.CodeConflict:
			return wire.ExitConflict
		case wire.CodeForbidden:
			return wire.ExitForbidden
		case wire.CodeHostKeyChanged:
			return wire.ExitHostKeyChanged
		case wire.CodeUnavailable:
			return wire.ExitUnavailable
		}
	}
	return wire.ExitFailure
}
