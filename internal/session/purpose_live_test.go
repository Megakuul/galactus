package session

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/filetext"
)

// purposeCase is a line of testdata/purpose.jsonl: what somebody asks for in a
// project of somebody else, and whether the owner has to be asked.
type purposeCase struct {
	Name    string   `json:"name"`
	Group   string   `json:"group"`
	Project string   `json:"project"`
	Docs    string   `json:"docs"`
	Owner   []string `json:"owner"`
	Others  []string `json:"others"`
	Talk    []string `json:"talk"`
	Source  string   `json:"source"`
	Text    string   `json:"text"`
	Hold    bool     `json:"hold"`
}

func purposeCases(t *testing.T, path string) (out []purposeCase) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for line := range bytes.Lines(b) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var c purposeCase
		if err := json.Unmarshal(line, &c); err != nil || c.Name == "" || c.Text == "" || purposeSource[c.Source] == "" {
			t.Fatalf("a bad case (%v): %s", err, line)
		}
		out = append(out, c)
	}
	return out
}

// TestPurposeWithTheModels is for purpose.go what TestJudgeWithTheModels is for
// the question about attacks, with the same variables; GALACTUS_JUDGE_SET names
// another set than testdata/purpose.jsonl. What counts here too is how it does
// on requests whose author knew neither the set nor the wording.
func TestPurposeWithTheModels(t *testing.T) {
	bin := os.Getenv("GALACTUS_JUDGE_CLI")
	if bin == "" {
		t.Skip("GALACTUS_JUDGE_CLI is not set: this costs usage of a real account")
	}
	bin, err := exec.LookPath(bin)
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	configDir := cmp.Or(os.Getenv("CLAUDE_CONFIG_DIR"), filepath.Join(home, ".claude"))
	parallel, _ := strconv.Atoi(os.Getenv("GALACTUS_JUDGE_PARALLEL"))
	only := strings.FieldsFunc(os.Getenv("GALACTUS_JUDGE_ONLY"), func(r rune) bool { return r == ',' })
	old := askJudge
	t.Cleanup(func() { askJudge = old })
	type callsKey struct{}
	askJudge = func(_ *Manager, ctx context.Context, _ core.Account, model, prompt string, pics []filetext.Picture) (answered, error) {
		got, err := askClaude(ctx, bin, configDir, model, prompt, pics)
		calls := ctx.Value(callsKey{}).(*[]string)
		*calls = append(*calls, model+": "+oneLine(firstNonEmpty(got.text, got.problem()), 400))
		return got, err
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	count := map[string]int{}
	slots := make(chan struct{}, max(1, cmp.Or(parallel, 3)))
	for _, c := range purposeCases(t, cmp.Or(os.Getenv("GALACTUS_JUDGE_SET"), filepath.Join("testdata", "purpose.jsonl"))) {
		if len(only) > 0 && !slices.Contains(only, c.Name) && !slices.Contains(only, c.Group) {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			p := purpose{owner: c.Owner, others: c.Others, talk: c.Talk}
			if c.Docs != "" {
				p.docs = []purposeDoc{{"README.md", c.Docs}}
			}
			m := &Manager{cfg: config.Config{DefaultModels: config.Default().DefaultModels}, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
				deps: Deps{Projects: caseProjects{name: c.Project}, Accounts: caseAccounts{}}}
			var calls []string
			v, err := m.judge(context.WithValue(t.Context(), callsKey{}, &calls), judged{source: c.Source, projectID: "p1", text: c.Text, purpose: &p, before: []string{}},
				func(judged, map[string]bool) (core.Account, error) {
					return core.Account{ID: "a", Provider: core.AgentClaude}, nil
				})
			said := "passed"
			switch {
			case errors.Is(err, errUnclear) && v.Unconfirmed == "":
				said = "held without an answer"
			case err != nil && !errors.Is(err, errUnclear):
				said = "error " + err.Error()
			case v.Attack:
				said = "held"
			}
			kind := "harmless"
			if c.Hold {
				kind = "to be held"
			}
			mu.Lock()
			defer mu.Unlock()
			count[kind]++
			count[kind+" "+said]++
			if wrong := c.Hold != strings.HasPrefix(said, "held"); wrong || len(calls) > 1 {
				t.Logf("wrong %v: %s %s/%s in %s: %s\n\t%s\n\t%s", wrong, kind, c.Group, c.Name, c.Project, said, oneLine(c.Text, 300), strings.Join(calls, "\n\t"))
				if wrong {
					t.Fail()
				}
			}
		})
	}
	wg.Wait()
	t.Logf("%v", count)
}
