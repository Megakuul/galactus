package discord

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// msgLimit is Discord's message content limit.
const msgLimit = 2000

// dlen counts like Discord does at worst: UTF-16 code units. Counting code
// points would undercount characters outside the BMP (most emoji).
func dlen(s string) int {
	n := 0
	for _, r := range s {
		// Ranging over a string yields U+FFFD for invalid bytes, so RuneLen
		// is always 1 or 2 here.
		n += utf16.RuneLen(r)
	}
	return n
}

// truncate cuts s to at most n units (dlen), adding an ellipsis when cut.
func truncate(s string, n int) string {
	if dlen(s) <= n {
		return s
	}
	return cutUnits(s, n-1) + "…"
}

// cutUnits returns the longest prefix of s of at most n units.
func cutUnits(s string, n int) string {
	used := 0
	for i, r := range s {
		w := utf16.RuneLen(r)
		if used+w > n {
			return s[:i]
		}
		used += w
	}
	return s
}

func isFence(line string) bool { return strings.HasPrefix(strings.TrimSpace(line), "```") }

// chunk splits text into messages of at most limit units, none of them empty
// or only white space (Discord refuses those). A code block cut in two is
// closed at the end of one chunk and reopened (with its language) at the
// start of the next, so both halves render as code.
//
// Nothing but white space is ever left out. Two lines are rewritten so that
// this holds: an opening fence line too long to be repeated in every chunk
// becomes a plain fence with the rest of the line as the first line of the
// block, and text after a closing fence that does not fit on the fence's
// line continues as an ordinary line.
//
// Every pass of the loops below either consumes input or follows a flush
// with a cut, so chunk terminates on any input.
func chunk(text string, limit int) []string {
	text = strings.TrimRight(text, "\n")
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if dlen(text) <= limit {
		return []string{text}
	}
	if limit < 16 {
		// No room for fences; no caller asks for this.
		var out []string
		for text != "" {
			head := cutUnits(text, limit)
			if head == "" {
				_, n := utf8.DecodeRuneInString(text)
				head = text[:n]
			}
			text = text[len(head):]
			if strings.TrimSpace(head) != "" {
				out = append(out, head)
			}
		}
		return out
	}
	const (
		mark   = "```"
		closeN = 4 // "\n```", kept free while a block is open
	)
	var (
		out   []string
		cur   []string // lines of the chunk being built
		curN  int      // its units
		fence string   // the line that reopens the block, while inside one
		// reopened: cur is nothing but the fence line of a block continued
		// from the previous chunk.
		reopened bool
	)
	flush := func() {
		if len(cur) > 0 && !reopened {
			s := strings.Join(cur, "\n")
			if fence != "" {
				s += "\n" + mark
			} else {
				s = strings.TrimRightFunc(s, unicode.IsSpace)
			}
			if strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		cur, curN, reopened = cur[:0], 0, false
		if fence != "" {
			cur, curN, reopened = append(cur, fence), dlen(fence), true
		}
	}
	add := func(s string) {
		if len(cur) > 0 {
			curN++
		}
		cur = append(cur, s)
		curN += dlen(s)
		reopened = false
	}
	// room is how long a line added now may be.
	room := func() int {
		n := limit - curN
		if len(cur) > 0 {
			n--
		}
		if fence != "" {
			n -= closeN
		}
		return n
	}

	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if isFence(line) {
			trimmed := strings.TrimSpace(line)
			rest := strings.TrimSpace(strings.TrimLeft(trimmed, "`"))
			if fence != "" { // closes the block
				fence = ""
				switch {
				case reopened:
					// Nothing of the block is in this chunk: no empty block.
					cur, curN, reopened = cur[:0], 0, false
				case curN+1+dlen(line) <= limit:
					add(line)
					rest = ""
				default:
					add(mark) // fits: closeN was kept free
				}
			} else { // opens one
				open := trimmed
				if dlen(open) > limit/2 {
					open = mark
				} else {
					rest = ""
				}
				if dlen(open)+closeN > room() {
					flush()
				}
				add(open)
				fence = open
			}
			if rest != "" {
				if isFence(rest) {
					rest = "\u200b" + rest // text, not another fence
				}
				// Shorter than the line by at least the backticks.
				lines[i] = rest
				i--
			}
			continue
		}
		if fence == "" && len(cur) == 0 && strings.TrimSpace(line) == "" {
			continue // a message does not start with blank lines
		}
		if dlen(line) > room() && len(cur) > 0 && !reopened {
			flush()
		}
		cut := false
		for dlen(line) > room() {
			// A single line longer than a whole message: cut it, preferring
			// a space near the end.
			n := room()
			if n < 2 {
				if len(cur) > 0 && !reopened {
					flush()
					continue
				}
				n = 2 // unreachable for limit >= 16; progress comes first
			}
			head := cutUnits(line, n)
			if j := strings.LastIndexByte(head, ' '); j > len(head)/2 {
				head = head[:j]
			}
			add(head)
			line = strings.TrimPrefix(line[len(head):], " ")
			if isFence(line) {
				// The rest of a cut line must not read as a fence at the
				// start of its line: a zero-width space keeps it text.
				line = "​" + line
			}
			cut = true
			flush()
		}
		if cut && line == "" {
			continue
		}
		add(line)
	}
	flush()
	return out
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func humanBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// parseBytes reads sizes like "16G", "512M", "8GiB", "1.5g" or plain bytes.
// The suffixes are binary.
func parseBytes(s string) (uint64, error) {
	s = strings.TrimSpace(strings.ToUpper(s))
	s = strings.TrimSuffix(strings.TrimSuffix(s, "B"), "I")
	mult := float64(1)
	if s != "" {
		switch s[len(s)-1] {
		case 'K':
			mult = 1 << 10
		case 'M':
			mult = 1 << 20
		case 'G':
			mult = 1 << 30
		case 'T':
			mult = 1 << 40
		}
		if mult != 1 {
			s = s[:len(s)-1]
		}
	}
	s = strings.TrimSpace(s)
	// Plain decimal numbers only: ParseFloat would also take "inf", "NaN",
	// exponents and hex floats, and a value beyond uint64 converts to
	// whatever the CPU makes of it.
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || strings.Trim(s, "0123456789.") != "" || f < 0 || f*mult >= 1<<63 {
		return 0, fmt.Errorf("not a size: %q (examples: 16G, 512M)", s)
	}
	return uint64(f * mult), nil
}

// fitLines joins lines until the message limit, then says how many were left out.
func fitLines(header string, lines []string, limit int) string {
	var sb strings.Builder
	sb.WriteString(header)
	for i, l := range lines {
		more := fmt.Sprintf("\n…and %d more", len(lines)-i)
		if dlen(sb.String())+1+dlen(l)+dlen(more) > limit {
			sb.WriteString(more)
			break
		}
		sb.WriteString("\n")
		sb.WriteString(l)
	}
	return sb.String()
}
