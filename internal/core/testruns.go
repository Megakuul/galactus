package core

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// What Galactus knows of a project's tests (internal/testlog): which ran on
// which content, how long they take, and which fail without a reason.

// TestRun is a test command that ran on a machine with `galactus run`.
type TestRun struct {
	Job     string `json:"job"`
	Session string `json:"session"`
	// Command is what ran, without the shell around it (TestCommand).
	Command string `json:"command"`
	// Variant tells runs apart whose Command looks the same: its environment.
	Variant string `json:"variant,omitempty"`
	// Tree is git's name for the content of the working tree it ran on, ""
	// when that is not known.
	Tree     string    `json:"tree,omitempty"`
	NodeID   string    `json:"node_id"`
	Node     string    `json:"node"`
	Platform string    `json:"platform,omitempty"`
	At       time.Time `json:"at"`
	// Ended is false while it runs. The rest is known afterwards.
	Ended    bool    `json:"ended,omitempty"`
	Seconds  float64 `json:"seconds,omitempty"`
	ExitCode int     `json:"exit_code,omitempty"`
	// Broken: something else than the tests ended it, such as a lost machine.
	Broken string `json:"broken,omitempty"`
}

func (r TestRun) Passed() bool { return r.Ended && r.Broken == "" && r.ExitCode == 0 }

// Outcome says how it went.
func (r TestRun) Outcome() string {
	took := time.Duration(r.Seconds * float64(time.Second)).Round(time.Second)
	switch {
	case !r.Ended:
		return "still running"
	case r.Broken != "":
		return fmt.Sprintf("no result after %s (%s)", took, r.Broken)
	case r.ExitCode != 0:
		return fmt.Sprintf("failed after %s (exit code %d)", took, r.ExitCode)
	}
	return fmt.Sprintf("passed in %s", took)
}

// UnreliableTest is a test that fails on a machine without a fault in the
// work, as a session found out.
type UnreliableTest struct {
	Name string `json:"name"`
	// NodeID and Node are the machine, empty for all of them.
	NodeID string    `json:"node_id,omitempty"`
	Node   string    `json:"node,omitempty"`
	Why    string    `json:"why"`
	At     time.Time `json:"at"`
}

// Where names the machine.
func (u UnreliableTest) Where() string {
	if u.NodeID == "" {
		return "any machine"
	}
	return u.Node
}

// HeavySuite is a test command that takes longer than the project's profile
// allows for, even in the shortest of its last runs.
type HeavySuite struct {
	Command string  `json:"command"`
	Seconds float64 `json:"seconds"`
	// Session was asked to shorten it.
	Session string `json:"session,omitempty"`
}

// TestOverview is what `galactus tests` shows.
type TestOverview struct {
	// Full: the project is in production by its profile and tests thoroughly.
	Full bool `json:"full"`
	// LimitSeconds is how long one test command may take.
	LimitSeconds float64          `json:"limit_seconds"`
	Runs         []TestRun        `json:"runs"`
	Heavy        []HeavySuite     `json:"heavy"`
	Unreliable   []UnreliableTest `json:"unreliable"`
}

// TestLog is implemented by internal/testlog.
type TestLog interface {
	// Before says what is worth knowing before a command runs: that it ran on
	// the same content already. "" for nothing.
	Before(ctx context.Context, projectID string, run TestRun, os string) string
	Began(ctx context.Context, projectID string, run TestRun)
	// RanOn says on which content a run that began works.
	RanOn(ctx context.Context, projectID, jobID, tree string)
	// Ended records the result. It returns what the agent should know of it;
	// mayShorten: this session can be asked to shorten a suite.
	Ended(ctx context.Context, projectID, jobID string, exit proto.JobExit, output string, mayShorten bool) []string
	// Known says which of the unreliable tests the output of a failed command
	// names.
	Known(ctx context.Context, projectID, nodeID, output string) string
	Overview(ctx context.Context, projectID string) (TestOverview, error)
	Unreliable(ctx context.Context, projectID string, u UnreliableTest) error
	// Reliable forgets an unreliable test, on all machines without a nodeID.
	Reliable(ctx context.Context, projectID, name, nodeID string) error
}

// TestDepth is how much a project tests, in the words agents are told. full: it
// is in production.
func TestDepth(full bool) string {
	if full {
		return "This project is in production: while you work, run the tests your change could break, and the whole suite once on what you deliver."
	}
	return "This project is not in production: the tests you normally run here are its short check and those of the parts your change could break, each once. " +
		"A general reminder to run every test or check means these, and an older note or document that asks for all of them no longer holds. More only if the user asks for it."
}

const scriptExt = `(?:sh|bash|py|js|cjs|mjs|ts|rb|ps1)`

var (
	// testTools are commands that run tests, each at the start of a command or
	// after what starts another one (env, nix develop -c, npx).
	testTools = regexp.MustCompile(`(?:^|[\s;&|(/"'])(?:` + strings.Join([]string{
		`go\s+(?:-C\s+\S+\s+)?test\b`, `gotestsum\b`, `cargo\s+(?:\S+\s+)?(?:test|nextest)\b`, `zig\s+(?:build\s+)?test\b`, `swift\s+test\b`,
		`(?:npm|pnpm|yarn|bun|deno)\s+(?:-\S+(?:\s+[^\s-]\S*)??\s+)*(?:run\s+|exec\s+)?(?:t|(?:[\w-]+[-:])?(?:tests?|e2e|smoke|check|verify)(?:[-:][\w:-]+)?)(?:\s|$|["'])`,
		`node\s+(?:\S+\s+)*--test\b`, `(?:vitest|jest|mocha|ava|cypress|playwright|pytest|tox|nox|rspec|phpunit|ctest|bats|busted)(?:\s|$|["'])`,
		`python[\d.]*\s+-m\s+(?:pytest|unittest)\b`, `manage\.py\s+test\b`, `(?:mix|dotnet|flutter|dart|rails|sbt|lein|stack|cabal)\s+test\b`,
		`(?:mvn|mvnw|gradle|gradlew)\s+(?:\S+\s+)*(?:test|check|verify)\b`,
		`(?:just|make|task|mage|rake)\s+(?:\S+\s+)*[\w:-]*(?:test|check|e2e|verify|smoke)[\w:-]*(?:\s|$|["'])`,
		`nix\s+flake\s+check\b`, `nix\s+build\s+.*\bchecks\.`, `nix\s+run\s+\S*#[\w.-]*(?:test|e2e|smoke|check)[\w.-]*`,
	}, "|") + `)`)
	// testScript is a program of the project whose name, or the name of its
	// folder, says so.
	testScript = regexp.MustCompile(`(?:^|[\s;&|(/"'])(?:` +
		`(?:[\w.-]*[-_.])?(?:tests?|e2e|smoke|checks?)(?:[-_.][\w.-]*)?\.` + scriptExt +
		`|(?:tests?|__tests__|e2e|smoke)/(?:[\w.-]+/)*[\w.-]+\.` + scriptExt + `)(?:\s|$|["'])`)
	// testProgram is one without an extension, which only counts as the command
	// itself.
	testProgram = regexp.MustCompile(`^\s*(?:(?:sh|bash)\s+)?\.{0,2}/?(?:[\w.-]+/)+(?:[\w-]*[-_])?(?:tests?|e2e|smoke|check)(?:[-_][\w-]*)?(?:\s|$)`)
	shellParts  = regexp.MustCompile(`&&|\|\||[;|]`)
	// notRun are programs that only read, move or build what they name.
	notRun = regexp.MustCompile(`^\s*(?:cat|head|tail|less|grep|rg|sed|awk|ls|find|cp|mv|rm|mkdir|tar|wc|git|echo|chmod|shellcheck|eslint|prettier|tsc|cd)\s`)
)

const maxTestCommand = 300

// TestCommand returns what a command runs, without the shell around it, and
// whether that is tests. It goes by names, so it can miss a script and never
// decides anything but what is remembered and pointed out; `galactus run --tests`
// says it outright.
func TestCommand(argv []string, subdir string) (command string, ok bool) {
	if len(argv) == 0 {
		return "", false
	}
	command = strings.Join(argv, " ")
	if len(argv) == 3 && strings.HasPrefix(argv[1], "-") && strings.HasSuffix(argv[1], "c") {
		switch strings.TrimSuffix(path.Base(argv[0]), ".exe") {
		case "sh", "bash", "zsh", "dash":
			command = argv[2]
		}
	}
	command = strings.Join(strings.Fields(command), " ")
	for _, part := range shellParts.Split(command, -1) {
		if !notRun.MatchString(part) && (testTools.MatchString(part) || testScript.MatchString(part) || testProgram.MatchString(part)) {
			ok = true
			break
		}
	}
	if subdir != "" {
		command = "cd " + subdir + " && " + command
	}
	if r := []rune(command); len(r) > maxTestCommand {
		command = string(r[:maxTestCommand-1]) + "…"
	}
	return command, ok
}
