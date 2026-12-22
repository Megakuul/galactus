package core

import (
	"encoding/base32"
	"encoding/binary"
	"sort"
	"strings"
	"testing"
	"time"
)

var idEncoding = base32.HexEncoding.WithPadding(base32.NoPadding)

// idMillis decodes the timestamp NewID puts in the first six bytes.
func idMillis(t *testing.T, id string) uint64 {
	t.Helper()
	b, err := idEncoding.DecodeString(strings.ToUpper(id))
	if err != nil || len(b) != 16 {
		t.Fatalf("%q is not 16 base32 bytes: %v", id, err)
	}
	var ms [8]byte
	copy(ms[2:], b[:6])
	return binary.BigEndian.Uint64(ms[:])
}

func TestNewIDShapeAndUniquenessProp(t *testing.T) {
	seen := map[string]bool{}
	before := uint64(time.Now().UnixMilli())
	for i := 0; i < 200000; i++ {
		id := NewID()
		if len(id) != 26 || strings.ToLower(id) != id || strings.Trim(id, "0123456789abcdefghijklmnopqrstuv") != "" {
			t.Fatalf("NewID() = %q", id)
		}
		if seen[id] {
			t.Fatalf("duplicate ID %q after %d", id, i)
		}
		seen[id] = true
		if ms := idMillis(t, id); ms < before || ms > uint64(time.Now().UnixMilli()) {
			t.Fatalf("%q carries %d ms, outside [%d, now]", id, ms, before)
		}
	}
}

// Was a finding: with the standard base32 alphabet the digits 2-7 (values
// 26-31) sorted before the letters, so a later ID could sort before an
// earlier one. NewID uses the "hex" alphabet since, which is in byte order.
func TestFindingNewIDNotLexicallyTimeOrdered(t *testing.T) {
	var prev string
	var prevMS uint64
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		id := NewID()
		ms := idMillis(t, id)
		if prev != "" && ms > prevMS && id < prev {
			t.Fatalf("%q (at %d ms) sorts before the earlier %q (at %d ms)", id, ms, prev, prevMS)
		}
		prev, prevMS = id, ms
		time.Sleep(100 * time.Microsecond)
	}
}

// Error texts: NoAccountError is one line for every provider; NoCapacityError
// has the designed shape, one header line plus one line per excluded node,
// sorted, whatever the names and reasons hold except newlines.
func TestErrorMessagesShapeProp(t *testing.T) {
	providers := []AgentKind{AgentClaude, AgentCodex, AgentGemini, AgentAntigravity, ""}
	for _, p := range providers {
		for _, until := range []time.Time{{}, time.Unix(0, 0), time.Date(9999, 1, 1, 0, 0, 0, 0, time.FixedZone("x", 3600))} {
			msg := (&NoAccountError{Provider: p, Until: until}).Error()
			if strings.ContainsAny(msg, "\r\n") {
				t.Fatalf("NoAccountError %q spans lines", msg)
			}
		}
	}
	names := []string{"a", "b c", "ü", "", "x:y", "\t"}
	for mask := 0; mask < 1<<len(names); mask++ {
		ex := map[string][]string{}
		for i, n := range names {
			if mask&(1<<i) != 0 {
				ex[n] = []string{"needs gpu", "", "offline; really"}[:i%3+1]
			}
		}
		msg := (&NoCapacityError{Needs: "gpu", Excluded: ex}).Error()
		lines := strings.Split(msg, "\n")
		if want := 1 + len(ex); len(ex) > 0 && len(lines) != want {
			t.Fatalf("%d lines for %d nodes: %q", len(lines), len(ex), msg)
		}
		if len(ex) == 0 && len(lines) != 1 {
			t.Fatalf("no nodes: %q", msg)
		}
		sorted := make([]string, 0, len(ex))
		for n := range ex {
			sorted = append(sorted, n)
		}
		sort.Strings(sorted)
		for i, n := range sorted {
			if !strings.HasPrefix(lines[1+i], "- "+n+": ") {
				t.Fatalf("line %d is %q, want node %q (sorted): %q", 1+i, lines[1+i], n, msg)
			}
		}
	}
}
