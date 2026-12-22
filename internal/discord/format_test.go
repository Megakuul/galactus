package discord

import (
	"strings"
	"testing"
)

func checkChunks(t *testing.T, chunks []string, limit int) {
	t.Helper()
	for i, c := range chunks {
		if dlen(c) > limit {
			t.Fatalf("chunk %d has %d units > %d", i, dlen(c), limit)
		}
		if strings.TrimSpace(c) == "" {
			t.Fatalf("chunk %d is empty", i)
		}
		fences := 0
		for _, l := range strings.Split(c, "\n") {
			if isFence(l) {
				fences++
			}
		}
		if fences%2 != 0 {
			t.Fatalf("chunk %d has an unclosed code block:\n%s", i, c)
		}
	}
}

func TestChunkShort(t *testing.T) {
	if c := chunk("hello", 2000); len(c) != 1 || c[0] != "hello" {
		t.Fatalf("%q", c)
	}
	if c := chunk("\n\n", 2000); len(c) != 0 {
		t.Fatalf("%q", c)
	}
}

func TestChunkPlain(t *testing.T) {
	text := strings.Repeat("A line of prose that is moderately long.\n", 200)
	c := chunk(text, 2000)
	checkChunks(t, c, 2000)
	if got := strings.Join(c, "\n"); got != strings.TrimRight(text, "\n") {
		t.Fatal("plain text not preserved")
	}
}

func TestChunkCodeFence(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("Intro text.\n```go\n")
	for i := range 300 {
		sb.WriteString("x := compute(" + strings.Repeat("a", i%20) + ")\n")
	}
	sb.WriteString("```\nAfter the code.\n```\nsecond block\n```")
	c := chunk(sb.String(), 2000)
	if len(c) < 3 {
		t.Fatalf("%d chunks", len(c))
	}
	checkChunks(t, c, 2000)
	for i := 1; i < len(c)-1; i++ {
		if !strings.HasPrefix(c[i], "```go\n") {
			t.Fatalf("chunk %d does not reopen the block with its language: %q", i, c[i][:20])
		}
	}
	// Removing the added closers and reopeners gives back the original.
	var rebuilt []string
	for i, s := range c {
		if i > 0 {
			s = strings.TrimPrefix(s, "```go\n")
		}
		if i < len(c)-1 {
			s = strings.TrimSuffix(s, "\n```")
		}
		rebuilt = append(rebuilt, s)
	}
	if strings.Join(rebuilt, "\n") != sb.String() {
		t.Fatal("content changed by chunking")
	}
	if !strings.Contains(c[len(c)-1], "After the code.") {
		t.Fatal("tail lost")
	}
}

func TestChunkLongLine(t *testing.T) {
	line := strings.Repeat("word ", 1000) // 5000 chars, one line
	c := chunk(line, 2000)
	checkChunks(t, c, 2000)
	if len(c) != 3 {
		t.Fatalf("%d chunks", len(c))
	}
	inFence := "```\n" + strings.Repeat("z", 4500) + "\n```"
	c = chunk(inFence, 2000)
	checkChunks(t, c, 2000)
	if n := strings.Count(strings.Join(c, ""), "z"); n != 4500 {
		t.Fatalf("lost characters: %d", n)
	}
}

func TestChunkCountsUTF16(t *testing.T) {
	// 🚀 is two UTF-16 units; 1500 of them must not fit in one message.
	c := chunk(strings.Repeat("🚀", 1500), 2000)
	checkChunks(t, c, 2000)
	if len(c) != 2 {
		t.Fatalf("%d chunks", len(c))
	}
}

func TestChunkFenceAtBoundary(t *testing.T) {
	// The block closes exactly where a chunk would end; no empty block.
	body := strings.Repeat("y", 1990)
	c := chunk("```\n"+body+"\n```\nafter", 2000)
	checkChunks(t, c, 2000)
	for _, s := range c {
		if strings.Contains(s, "```\n```") {
			t.Fatalf("empty code block emitted: %q", s)
		}
	}
}

func TestParseBytes(t *testing.T) {
	for in, want := range map[string]uint64{"16G": 16 << 30, "512M": 512 << 20, "8GiB": 8 << 30, "1.5g": 3 << 29, "100": 100, "2T": 2 << 40, "4kb": 4096} {
		got, err := parseBytes(in)
		if err != nil || got != want {
			t.Errorf("%s: %d %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "lots", "-1G"} {
		if _, err := parseBytes(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestQuestionMode(t *testing.T) {
	cases := []struct {
		opts []string
		want string
	}{
		{nil, modeText},
		{[]string{"a", "b"}, modeButtons},
		{make20("x"), modeButtons},
		{append(make20("x"), "y"), modeSelect},
		{[]string{strings.Repeat("l", 81)}, modeSelect},
		{[]string{strings.Repeat("l", 101)}, modeNumbered},
		{[]string{"a", " "}, modeNumbered},
	}
	for _, c := range cases {
		if got := questionMode(c.opts); got != c.want {
			t.Errorf("%d opts: %s, want %s", len(c.opts), got, c.want)
		}
	}
}

func make20(s string) []string {
	out := make([]string, 20)
	for i := range out {
		out[i] = s
	}
	return out
}
