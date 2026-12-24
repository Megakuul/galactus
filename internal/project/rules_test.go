package project

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// pendingCommands are named in the rules while the CLI's owner is adding
// them (second wave, 2026-12-21). A pending command that the CLI does not
// know yet is logged instead of failing; once it ships it is checked like
// every other. Remove entries when they ship.
var pendingCommands = map[string]bool{}

// cliHelp runs the built galactus binary and caches its help texts.
type cliHelp struct {
	bin   string
	cache map[string]*helpText
}

type helpText struct {
	text  string
	known bool
}

func (c *cliHelp) get(sub string) *helpText {
	if h, ok := c.cache[sub]; ok {
		return h
	}
	args := []string{"--help"}
	if sub != "" {
		args = []string{sub, "--help"}
	}
	cmd := exec.Command(c.bin, args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.DevNull}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	h := &helpText{text: out.String(), known: err == nil}
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		h.known = false
	}
	c.cache[sub] = h
	return h
}

var backtickSpan = regexp.MustCompile("`([^`\n]+)`")

// checkRules returns every `galactus` subcommand or flag mentioned in text
// that the CLI's help does not contain. A span `galactus SUB FLAGS... [--
// CMD]` names a subcommand and its flags; a span that starts with "-"
// names a flag of the subcommand mentioned last before it.
func checkRules(t *testing.T, c *cliHelp, text string) []string {
	var problems []string
	cur := ""
	skipFlags := false
	checkFlag := func(sub, flag string) {
		flag, _, _ = strings.Cut(flag, "=")
		if flag == "-" || flag == "--" || flag == "--help" { // every command takes --help
			return
		}
		re := regexp.MustCompile(`(^|[\s\[,|("'])` + regexp.QuoteMeta(flag) + `([\s\]=,|)"'.]|$)`)
		if !re.MatchString(c.get(sub).text) {
			name := "galactus"
			if sub != "" {
				name += " " + sub
			}
			problems = append(problems, "flag "+flag+" is not in `"+name+" --help`")
		}
	}
	for _, m := range backtickSpan.FindAllStringSubmatch(text, -1) {
		f := strings.Fields(m[1])
		if len(f) == 0 {
			continue
		}
		switch {
		case f[0] == "galactus":
			if len(f) == 1 {
				cur, skipFlags = "", false
				continue
			}
			sub := f[1]
			rest := f[2:]
			switch {
			case strings.HasPrefix(sub, "<"):
				cur, skipFlags = "", true
				continue
			case strings.HasPrefix(sub, "-"):
				cur, skipFlags = "", false
				rest = f[1:]
			default:
				cur, skipFlags = sub, false
				if !c.get(sub).known {
					if pendingCommands[sub] {
						t.Logf("rules name `galactus %s`, which the CLI does not have yet (pending)", sub)
						skipFlags = true
						continue
					}
					problems = append(problems, "subcommand "+sub+" is not known to the CLI")
					continue
				}
				if pendingCommands[sub] {
					t.Logf("`galactus %s` now exists; remove it from pendingCommands", sub)
				}
			}
			for _, a := range rest {
				if a == "--" {
					break
				}
				if strings.HasPrefix(a, "-") {
					checkFlag(cur, a)
				}
			}
		case strings.HasPrefix(f[0], "-"):
			switch {
			case skipFlags:
			case cur == "":
				problems = append(problems, "flag "+f[0]+" is mentioned without a galactus subcommand before it")
			default:
				checkFlag(cur, f[0])
			}
		}
	}
	return problems
}

// buildCLI builds cmd/galactus, or uses $GALACTUS_TEST_CLI (a prebuilt
// binary) while the tree does not build.
func buildCLI(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("GALACTUS_TEST_CLI"); p != "" {
		return p
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go binary to build cmd/galactus")
	}
	bin := filepath.Join(t.TempDir(), "galactus")
	cmd := exec.Command(goBin, "build", "-o", bin, "./cmd/galactus")
	cmd.Dir = filepath.Join("..", "..")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("cmd/galactus does not build right now, cannot check the rules against it: %v\n%s", err, out)
	}
	return bin
}

func TestRulesMatchCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("builds cmd/galactus")
	}
	c := &cliHelp{bin: buildCLI(t), cache: map[string]*helpText{}}
	if h := c.get(""); !h.known || !strings.Contains(h.text, "galactus") {
		t.Skipf("the built CLI gives no usable help:\n%s", c.get("").text)
	}

	// The checker itself catches what it is for.
	if p := checkRules(t, c, "`galactus run --needs gpu -- make` and `galactus frobnicate`, `--nope`"); len(p) != 3 {
		t.Fatalf("checker missed invented commands or flags: %v", p)
	}

	for _, d := range []rulesData{
		{ProjectName: "x", Branch: "galactus/abc", DefaultBranch: "main", InstructionFile: "CLAUDE.md", NewFile: true, OtherFiles: []string{"AGENTS.md"}},
		{ProjectName: "x", DefaultBranch: "main", InstructionFile: "AGENTS.md", External: true},
		{ProjectName: "x", Branch: "work/abc", DefaultBranch: "main", InstructionFile: "CLAUDE.md", Push: true, Hidden: true},
		{ProjectName: "x", DefaultBranch: "main", InstructionFile: "AGENTS.md", External: true, Push: true},
	} {
		var b bytes.Buffer
		if err := rulesTmpl.Execute(&b, d); err != nil {
			t.Fatal(err)
		}
		for _, p := range checkRules(t, c, b.String()) {
			t.Errorf("rules (external=%v push=%v): %s", d.External, d.Push, p)
		}
	}
}
