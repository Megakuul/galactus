// Package realcheck holds the documents to the rule of docs/REAL.md: "done"
// is only what was seen working for real.
package realcheck

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", name))
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("the documents are not here (the Nix build leaves them out)")
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var (
	mark   = regexp.MustCompile(`(?m)(^|\s)\[([xb~ ])\] `)
	proven = regexp.MustCompile(`(Seen|Decided) 20\d\d-\d\d-\d\d`)
	date   = regexp.MustCompile(`20\d\d-\d\d-\d\d`)
)

// unproven returns the entries that are ticked without saying when and how
// they were seen working. An entry ends at the next mark, heading or blank
// line.
func unproven(text string) (bad []string) {
	at := mark.FindAllStringSubmatchIndex(text, -1)
	for i, m := range at {
		if text[m[4]:m[5]] != "x" {
			continue
		}
		entry := text[m[0]:]
		if i+1 < len(at) {
			entry = text[m[0]:at[i+1][0]]
		}
		if before, _, ok := strings.Cut(strings.TrimLeft(entry, "\n"), "\n\n"); ok {
			entry = before
		}
		if !proven.MatchString(entry) {
			bad = append(bad, strings.Join(strings.Fields(entry), " "))
		}
	}
	return bad
}

func TestDoneWasSeen(t *testing.T) {
	for _, e := range unproven(read(t, "REQUESTS.md")) {
		t.Errorf("ticked as done, but nobody saw it for real (add \"Seen <date>: <what>\", or mark it [b]):\n  %.160s", e)
	}
}

func TestUnproven(t *testing.T) {
	text := "1. [x] one\n   Seen 2026-12-25: it ran.\n2. [x] two, tested\n   Seen by nobody\n\n**Audit:** [x] three. Seen 2026-12-25: a. [x] four\n- [b] five\n"
	if got := unproven(text); len(got) != 2 || !strings.Contains(got[0], "two") || !strings.Contains(got[1], "four") {
		t.Errorf("%q", got)
	}
}

func TestRealList(t *testing.T) {
	list, checklist, _ := strings.Cut(read(t, "REAL.md"), "## What only the user can do")
	rows := 0
	for line := range strings.Lines(list) {
		f := strings.Split(line, "|")
		if len(f) != 6 || strings.TrimSpace(f[1]) == "" || strings.Trim(f[1], "- ") == "" || strings.TrimSpace(f[1]) == "#" {
			continue
		}
		rows++
		feature, state, text := strings.TrimSpace(f[2]), strings.TrimSpace(f[3]), f[4]
		switch state {
		case "seen":
			if !date.MatchString(text) {
				t.Errorf("%s: seen, but not when", feature)
			}
		case "partly", "built":
		default:
			t.Errorf("%s: state %q", feature, state)
		}
		for _, m := range regexp.MustCompile(`(?i)\[checklist (\d+)\]`).FindAllStringSubmatch(text, -1) {
			if !strings.Contains(checklist, "\n"+m[1]+". ") {
				t.Errorf("%s: there is no checklist %s", feature, m[1])
			}
		}
	}
	if rows < 30 {
		t.Errorf("only %d rows were read", rows)
	}
}
