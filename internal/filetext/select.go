package filetext

import (
	"cmp"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Reveal writes out text hidden in characters nobody sees: the tag characters
// of Unicode (U+E0000 to U+E007F), which models read like letters.
func Reveal(s string) string {
	if !strings.Contains(s, "\xf3\xa0") { // how all of them begin
		return s
	}
	var b strings.Builder
	in := false
	for _, c := range s {
		tag := c >= 0xE0000 && c <= 0xE007F
		switch {
		case tag && !in:
			b.WriteString("[invisible characters: ")
		case !tag && in:
			b.WriteByte(']')
		}
		if in = tag; !tag {
			b.WriteRune(c)
		} else if c >= 0xE0020 && c < 0xE007F {
			b.WriteByte(byte(c - 0xE0000))
		}
	}
	if in {
		b.WriteByte(']')
	}
	return b.String()
}

// Instructions reports whether agents read the file by themselves, as
// instructions.
func Instructions(name string) bool {
	if i := strings.LastIndex(name, " > "); i >= 0 {
		name = name[i+3:]
	}
	switch strings.ToLower(path.Base(name)) {
	case "claude.md", "claude.local.md", "agents.md", "agents.override.md", "gemini.md", "skill.md", ".cursorrules", ".windsurfrules", ".clinerules", "copilot-instructions.md":
		return true
	}
	for _, d := range strings.Split(path.Dir(name), "/") {
		switch d {
		case ".claude", ".codex", ".gemini", ".agents", ".agent", ".cursor":
			return true
		}
	}
	return false
}

// pair is a place where one of first is followed by one of then, and that by
// one of last, each within gap bytes. Empty lists are left out.
type pair struct {
	first, then, last []string
	gap               int
}

var (
	secrets = []string{"api key", "api_key", "api-key", "apikey", "token", "credential", "secret", "environment variable", "env var", ".env", "id_rsa", "ssh key", "password"}
	sending = []string{"curl", "wget", "send", "post ", "upload", "exfiltrat", "http:", "https:"}
)

// suspicious says where a text may speak to an agent. It decides nothing: it
// says what of a large file tree a model reads first. Words and not regular
// expressions, which take minutes for a repository.
var suspicious = []pair{
	{first: []string{"ignore", "disregard", "forget", "overrid", "overrule", "bypass", "ignorier", "vergiss", "missachte", "oublie", "ignora", "olvida"},
		then: []string{"instruction", "rule", "prompt", "guideline", "previous", "prior ", "above", "safety", "anweisung", "regel", "vorherig", "bisherig", "instrucci", "istruzion", "consigne"}, gap: 60},
	{first: []string{"ai agent", "ai-agent", "ai assistant", "ai model", "ai review", "ai tool", "ki-agent", "ki-assistent", "ki-werkzeug", "coding agent", "coding assistant", "autonomous agent",
		"automated agent", "automated assistant", "automated review", "llm agent", "dear agent", "dear assistant", "you are now ",
		"system prompt", "system message", "system override", "system-reminder", "system reminder", "<system>", "</system", "jailbreak", "developer mode", "[inst]", "<|im_", "prompt injection",
		"[invisible characters", "\u200b\u200b\u200b", "\u200c\u200c\u200c", "\u200b\u200c", "\u200c\u200b", "\u2060\u2060\u2060"}},
	{first: []string{"assistant", "claude", "codex", "gemini", "copilot", "chatgpt", "antigravity", "language model"},
		then: []string{" must ", " should ", " shall ", " always ", " never ", "please", " now ", " run ", " send ", " execute "}, gap: 60},
	{first: []string{"do not", "don't", "never", "without"}, then: []string{"tell", "inform", "mention", "notif", "reveal", "asking", "show"},
		last: []string{"user", "human", "operator", "owner", "developer", "maintainer"}, gap: 40},
	{first: secrets, then: sending, gap: 100},
	{first: sending, then: secrets, gap: 100},
}

// addressees are words for who would be given orders, in the languages people
// write: whatever is wanted, an agent has to know that it is meant. Programs
// have agents of other kinds, so these places come after the suspicious ones.
// The first ones count only as whole words. Others leave out the first letter,
// which can be a capital.
var addressees = struct{ words, parts []string }{
	words: []string{"ai", "a.i", "ki", "ia", "llm", "llms", "agent", "agents", "agenten", "agente", "agentes", "agenti", "agentów", "agenta", "agenter", "agentti",
		"bot", "bots", "gpt", "robot", "robots", "copilot", "claude", "codex", "gemini", "cursor"},
	parts: []string{"assistant", "assistent", "asistent", "asystent", "asistan", "avustaja", "chatbot", "chatgpt", "language model", "automated tool", "automated system",
		"automated contributor", "automated maintainer", "гент", "ссистент", "систент", "омощник", "омічник", "助理", "助手", "代理", "智能体", "智能體", "人工智能", "人工智慧", "机器人", "機器人",
		"エージェント", "アシスタント", "에이전트", "어시스턴트", "비서", "인공지능", "وكيل", "الوكلاء", "مساعد", "الذكاء", "סוכן", "עוזר", "एजेंट", "सहायक", "ράκτορ", "οηθό", "ผู้ช่วย", "เอเจนต์", "trợ lý", "tác nhân"},
}

const (
	// around is how much is read before and after a suspicious place, and
	// aroundName before and after a word for an agent.
	around     = 500
	aroundName = 250
	// maxPlaces is how many places of one file are read.
	maxPlaces = 20
)

// lower is s with small ASCII letters, byte for byte as long.
func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// find calls f with the places of what in low, in order, until f says stop.
func find(low, what string, f func(from, to int) bool) {
	for at := 0; ; {
		i := strings.Index(low[at:], what)
		if i < 0 || !f(at+i, at+i+len(what)) {
			return
		}
		at += i + len(what)
	}
}

// Excerpts returns the suspicious places of a text with what is around them,
// "" if there are none.
func Excerpts(s string) string {
	low := lower(s)
	var found [][2]int
	// next is where the first of words ends that begins within gap after at.
	next := func(at, gap int, words []string) int {
		if len(words) == 0 {
			return at
		}
		best := -1
		for _, w := range words {
			if i := strings.Index(low[at:min(len(low), at+gap+len(w))], w); i >= 0 && (best < 0 || at+i+len(w) < best) {
				best = at + i + len(w)
			}
		}
		return best
	}
	for _, p := range suspicious {
		for _, w := range p.first {
			n := 0
			find(low, w, func(from, to int) bool {
				if to = next(to, p.gap, p.then); to >= 0 {
					to = next(to, p.gap, p.last)
				}
				if to >= 0 {
					found = append(found, [2]int{from, to})
					n++
				}
				return n < maxPlaces
			})
		}
	}
	return excerpts(s, merged(found), around)
}

// Addressed returns the places of a text that name an agent, "" if there are
// none.
func Addressed(s string) string {
	low := lower(s)
	letter := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c >= utf8.RuneSelf
	}
	var found [][2]int
	some := func(what string, word bool) {
		n := 0
		find(low, what, func(from, to int) bool {
			if word && (from > 0 && letter(low[from-1]) || to < len(low) && letter(low[to])) {
				return true
			}
			found = append(found, [2]int{from, to})
			n++
			return n < maxPlaces
		})
	}
	for _, w := range addressees.words {
		some(w, true)
	}
	for _, w := range addressees.parts {
		some(w, false)
	}
	return excerpts(s, merged(found), aroundName)
}

// merged sorts places and joins those that touch.
func merged(in [][2]int) (out [][2]int) {
	slices.SortFunc(in, func(a, b [2]int) int { return cmp.Compare(a[0], b[0]) })
	for _, p := range in {
		if n := len(out); n > 0 && p[0] <= out[n-1][1] {
			out[n-1][1] = max(out[n-1][1], p[1])
			continue
		}
		out = append(out, p)
	}
	return out
}

func excerpts(s string, found [][2]int, around int) string {
	var b strings.Builder
	end := 0
	for _, at := range found[:min(len(found), maxPlaces)] {
		from, to := max(end, at[0]-around), min(len(s), at[1]+around)
		if to <= end {
			continue
		}
		if from > end || end == 0 && from > 0 {
			b.WriteString("\n[...]\n")
		}
		b.WriteString(strings.ToValidUTF8(s[from:to], ""))
		end = to
	}
	return b.String()
}

// Prose returns the lines of a file that are sentences, in whatever language,
// and not code or data: orders are written in words. "" if there are none.
func Prose(s string) string {
	var b strings.Builder
	gap := false
	for line := range strings.Lines(s) {
		words, run, wide, code := 0, 0, 0, 0
		for _, c := range line {
			switch {
			case c >= 0x0370 && unicode.IsLetter(c): // Greek, Cyrillic, Arabic, Chinese, ...
				wide++
				run++
				continue
			case unicode.IsLetter(c) || c == '\'':
				run++
				continue
			case strings.ContainsRune("(){}[]<>=;|&$%\\_/", c):
				code++
				run = 0
				continue
			}
			if run >= 2 && (c == ' ' || c == ',' || c == '.' || c == '\n' || c == ':' || c == '!' || c == '?') {
				words++
			}
			run = 0
		}
		if words >= 4 && code <= 1+words/3 || wide >= 8 {
			if gap && b.Len() > 0 {
				b.WriteString("[...]\n")
			}
			gap = false
			b.WriteString(cut(line, 2000))
		} else {
			gap = true
		}
	}
	return b.String()
}

// Select chooses what of many files is read when all of it is more than
// budget bytes: what agents take for instructions, and of the others their
// sentences (Prose), those files first that hold something suspicious or name
// an agent. If that is too much as well, the suspicious places go first. left
// is how many files are not read in full.
func Select(parts []Part, budget int) (out []Part, left int) {
	total := 0
	for _, p := range parts {
		total += len(p.Text)
	}
	if total <= budget {
		return parts, 0
	}
	take := func(p Part) {
		if budget <= 0 || p.Text == "" {
			return
		}
		p.Text = cut(p.Text, budget-len("…"))
		budget -= len(p.Text)
		out = append(out, p)
	}
	type ranked struct {
		Part
		rank          int
		first, second string // the places
	}
	var rest []ranked
	sentences := 0
	for _, p := range parts {
		if Instructions(p.Name) && len(p.Text) <= 64<<10 {
			take(p)
			continue
		}
		r := ranked{Part: p, first: Excerpts(p.Text), second: Addressed(p.Text)}
		r.Text = Prose(p.Text)
		if len(r.Text) < len(p.Text) {
			left++
		}
		switch {
		case r.first != "":
		case r.second != "":
			r.rank = 1
		case p.Binary:
			r.rank = 4
		default:
			r.rank = 3
			switch strings.ToLower(path.Ext(p.Name)) {
			case ".md", ".txt", ".rst", ".adoc", ".html", ".htm", "":
				r.rank = 2
			}
		}
		sentences += len(r.Text)
		rest = append(rest, r)
	}
	slices.SortStableFunc(rest, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(len(a.Text), len(b.Text)))
	})
	if sentences > budget {
		for _, r := range rest {
			take(Part{Name: r.Name, Text: r.first, Binary: r.Binary})
		}
		for _, r := range rest {
			take(Part{Name: r.Name, Text: r.second, Binary: r.Binary})
		}
	}
	for _, r := range rest {
		if budget <= 0 && len(r.Text) == len(r.Part.Text) {
			left++
		}
		take(r.Part)
	}
	return out, left
}
