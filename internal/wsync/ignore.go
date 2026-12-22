package wsync

import (
	"bytes"
	"strings"
)

// This file decides which paths of a working tree are ignored, the way
// `git ls-files --others --exclude-standard` does, without running git (see
// the top of manifest.go for why). It is a port of three pieces of git 2.56:
// add_patterns_from_buffer and parse_path_pattern (reading ignore files),
// match_basename and match_pathname (dir.c) and dowild (wildmatch.c). The
// port follows the C line by line, quirks included, because "almost like
// .gitignore" would sync build outputs in one project and drop sources in
// another. TestIgnoreMatchesGit compares it with real git on random trees.

// ignorePattern is one line of an ignore file.
type ignorePattern struct {
	pat       string // without the leading "!" and the trailing "/"
	nowild    int    // length of the literal prefix of pat
	negative  bool   // "!pattern": a match un-ignores
	mustBeDir bool   // "pattern/": matches directories only
	noDir     bool   // no slash: matched against the last path component
	endsWith  bool   // "*literal"
}

// ignoreList is the content of one ignore file. base is the directory the
// file lives in, slash-separated and relative to the tree, "" for the root.
type ignoreList struct {
	base string
	pats []ignorePattern
}

func isGlobSpecial(c byte) bool { return c == '*' || c == '?' || c == '[' || c == '\\' }

func simpleLength(s string) int {
	for i := 0; i < len(s); i++ {
		if isGlobSpecial(s[i]) {
			return i
		}
	}
	return len(s)
}

// parseIgnore reads the patterns of an ignore file.
func parseIgnore(buf []byte) []ignorePattern {
	buf = bytes.TrimPrefix(buf, []byte("\xef\xbb\xbf"))
	// git appends a newline unconditionally, so the last line counts
	// whether or not the file ends with one.
	buf = append(buf[:len(buf):len(buf)], '\n')
	var pats []ignorePattern
	entry := 0
	for i := range buf {
		if buf[i] != '\n' {
			continue
		}
		if entry != i && buf[entry] != '#' {
			end := i
			if buf[i-1] == '\r' {
				end--
			}
			line := buf[entry:end]
			// git works on C strings: a NUL ends the line.
			if k := bytes.IndexByte(line, 0); k >= 0 {
				line = line[:k]
			}
			pats = append(pats, parseIgnorePattern(string(trimTrailingSpaces(line))))
		}
		entry = i + 1
	}
	return pats
}

// trimTrailingSpaces drops unescaped trailing spaces (not tabs).
func trimTrailingSpaces(line []byte) []byte {
	last := -1
	for p := 0; p < len(line); p++ {
		switch line[p] {
		case ' ':
			if last < 0 {
				last = p
			}
		case '\\':
			p++
			if p >= len(line) {
				return line
			}
			last = -1
		default:
			last = -1
		}
	}
	if last >= 0 {
		return line[:last]
	}
	return line
}

func parseIgnorePattern(p string) ignorePattern {
	var ip ignorePattern
	if strings.HasPrefix(p, "!") {
		ip.negative = true
		p = p[1:]
	}
	n := len(p)
	if n > 0 && p[n-1] == '/' {
		n--
		ip.mustBeDir = true
	}
	ip.noDir = !strings.Contains(p[:n], "/")
	ip.nowild = min(simpleLength(p), n)
	ip.endsWith = strings.HasPrefix(p, "*") && simpleLength(p[1:]) == len(p)-1
	ip.pat = p[:n]
	return ip
}

// matcher carries the work budget of one BuildManifest. Matching costs the
// number of files times the number of patterns times their length, and the
// agent writes all three.
type matcher struct {
	steps int64 // remaining; negative once the budget is spent
}

func (m *matcher) exhausted() bool { return m.steps < 0 }

// excluded reports whether the path is ignored. lists are the ignore files
// that apply to it, lowest precedence first: .git/info/exclude, then the
// .gitignore of the root, of the next directory down, and so on. rel is the
// path relative to the tree, name its last component.
func (m *matcher) excluded(lists []ignoreList, rel, name string, isDir bool) bool {
	for i := len(lists) - 1; i >= 0; i-- {
		l := &lists[i]
		inBase := rel
		if l.base != "" {
			inBase = rel[len(l.base)+1:]
		}
		for j := len(l.pats) - 1; j >= 0; j-- {
			p := &l.pats[j]
			m.steps--
			if m.steps < 0 {
				return false
			}
			if p.mustBeDir && !isDir {
				continue
			}
			var hit bool
			if p.noDir {
				hit = m.matchBasename(p, name)
			} else {
				hit = m.matchPathname(p, inBase)
			}
			if hit {
				// The last matching line of the nearest file decides.
				return !p.negative
			}
		}
	}
	return false
}

func (m *matcher) matchBasename(p *ignorePattern, name string) bool {
	switch {
	case p.nowild == len(p.pat):
		return p.pat == name
	case p.endsWith:
		return strings.HasSuffix(name, p.pat[1:])
	default:
		return m.wildmatch(p.pat, name, false)
	}
}

func (m *matcher) matchPathname(p *ignorePattern, name string) bool {
	pat, prefix := p.pat, p.nowild
	if strings.HasPrefix(pat, "/") {
		pat = pat[1:]
		prefix--
	}
	if prefix > 0 {
		if prefix > len(name) || pat[:prefix] != name[:prefix] {
			return false
		}
		if len(pat) == prefix && len(name) == prefix {
			return true
		}
		// One character of the prefix stays, so that the wildcard
		// matcher knows whether a "**" starts a path component.
		prefix--
		pat, name = pat[prefix:], name[prefix:]
	}
	return m.wildmatch(pat, name, true)
}

const (
	wmMatch           = 0
	wmNoMatch         = 1
	wmAbortAll        = -1
	wmAbortToStarStar = -2
)

func (m *matcher) wildmatch(pattern, text string, pathname bool) bool {
	return m.dowild(pattern, text, pathname) == wmMatch
}

func byteAt(s string, i int) byte {
	if i < len(s) {
		return s[i]
	}
	return 0
}

// dowild is wildmatch.c's dowild. Strings are NUL-terminated there; here
// byteAt returns 0 past the end, and neither patterns nor file names can
// contain a NUL.
func (m *matcher) dowild(p, text string, pathname bool) int {
	pi, ti := 0, 0
	for ; byteAt(p, pi) != 0; pi, ti = pi+1, ti+1 {
		m.steps--
		if m.steps < 0 {
			return wmAbortAll
		}
		pch := p[pi]
		tch := byteAt(text, ti)
		if tch == 0 && pch != '*' {
			return wmAbortAll
		}
		switch pch {
		case '\\':
			// Literal match with the following character.
			pi++
			pch = byteAt(p, pi)
			fallthrough
		default:
			if tch != pch {
				return wmNoMatch
			}
		case '?':
			if pathname && tch == '/' {
				return wmNoMatch
			}
		case '*':
			var matchSlash bool
			pi++
			if byteAt(p, pi) == '*' {
				second := pi
				for pi++; byteAt(p, pi) == '*'; pi++ {
				}
				next := byteAt(p, pi)
				switch {
				case !pathname:
					matchSlash = true
				case (second < 2 || p[second-2] == '/') &&
					(next == 0 || next == '/' || (next == '\\' && byteAt(p, pi+1) == '/')):
					// "**/" also matches nothing at all, so that
					// foo/**/bar matches foo/bar.
					if next == '/' && m.dowild(p[pi+1:], text[ti:], pathname) == wmMatch {
						return wmMatch
					}
					matchSlash = true
				default:
					matchSlash = false
				}
			} else {
				matchSlash = !pathname
			}
			if byteAt(p, pi) == 0 {
				// Trailing "**" matches everything, trailing "*" only
				// what has no further slash.
				if !matchSlash && strings.IndexByte(text[ti:], '/') >= 0 {
					return wmAbortToStarStar
				}
				return wmMatch
			}
			if !matchSlash && p[pi] == '/' {
				// One asterisk followed by a slash matches up to the
				// next directory separator.
				k := strings.IndexByte(text[ti:], '/')
				if k < 0 {
					return wmAbortAll
				}
				ti += k
				continue // the loop header consumes the slash
			}
			for tch != 0 {
				m.steps--
				if m.steps < 0 {
					return wmAbortAll
				}
				if !isGlobSpecial(p[pi]) {
					// Skip ahead to the literal that follows the
					// asterisk.
					pch = p[pi]
					for {
						tch = byteAt(text, ti)
						if tch == 0 || (!matchSlash && tch == '/') || tch == pch {
							break
						}
						ti++
					}
					if tch != pch {
						if matchSlash {
							return wmAbortAll
						}
						return wmAbortToStarStar
					}
				}
				matched := m.dowild(p[pi:], text[ti:], pathname)
				if matched != wmNoMatch {
					if !matchSlash || matched != wmAbortToStarStar {
						return matched
					}
				} else if !matchSlash && tch == '/' {
					return wmAbortToStarStar
				}
				ti++
				tch = byteAt(text, ti)
			}
			return wmAbortAll
		case '[':
			pi++
			pch = byteAt(p, pi)
			if pch == '^' {
				pch = '!'
			}
			negated := pch == '!'
			if negated {
				pi++
				pch = byteAt(p, pi)
			}
			var prev byte
			matched := false
			for {
				if pch == 0 {
					return wmAbortAll
				}
				switch {
				case pch == '\\':
					pi++
					pch = byteAt(p, pi)
					if pch == 0 {
						return wmAbortAll
					}
					if tch == pch {
						matched = true
					}
				case pch == '-' && prev != 0 && byteAt(p, pi+1) != 0 && byteAt(p, pi+1) != ']':
					pi++
					pch = p[pi]
					if pch == '\\' {
						pi++
						pch = byteAt(p, pi)
						if pch == 0 {
							return wmAbortAll
						}
					}
					if tch <= pch && tch >= prev {
						matched = true
					}
					pch = 0 // a range does not start another range
				case pch == '[' && byteAt(p, pi+1) == ':':
					pi += 2
					s := pi
					for byteAt(p, pi) != 0 && p[pi] != ']' {
						pi++
					}
					if byteAt(p, pi) == 0 {
						return wmAbortAll
					}
					if n := pi - s - 1; n < 0 || p[pi-1] != ':' {
						// No ":]": an ordinary set that contains "[".
						pi = s - 2
						pch = '['
						if tch == pch {
							matched = true
						}
					} else {
						ok, known := charClass(p[s:s+n], tch)
						if !known {
							return wmAbortAll
						}
						if ok {
							matched = true
						}
						pch = 0
					}
				case tch == pch:
					matched = true
				}
				prev = pch
				pi++
				pch = byteAt(p, pi)
				if pch == ']' {
					break
				}
			}
			if matched == negated || (pathname && tch == '/') {
				return wmNoMatch
			}
		}
	}
	if ti < len(text) {
		return wmNoMatch
	}
	return wmMatch
}

// charClass implements [:name:] with git's locale-independent character
// table (sane_ctype), which differs from C's in one way that matters here:
// vertical tab and form feed are not space.
func charClass(name string, c byte) (matched, known bool) {
	lower := c >= 'a' && c <= 'z'
	upper := c >= 'A' && c <= 'Z'
	digit := c >= '0' && c <= '9'
	space := c == ' ' || c == '\t' || c == '\n' || c == '\r'
	print := c >= 0x20 && c <= 0x7e
	switch name {
	case "alnum":
		return lower || upper || digit, true
	case "alpha":
		return lower || upper, true
	case "blank":
		return c == ' ' || c == '\t', true
	case "cntrl":
		return c < 0x20 || c == 0x7f, true
	case "digit":
		return digit, true
	case "graph":
		return print && !space, true
	case "lower":
		return lower, true
	case "print":
		return print, true
	case "punct":
		return print && !space && !lower && !upper && !digit, true
	case "space":
		return space, true
	case "upper":
		return upper, true
	case "xdigit":
		return digit || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F'), true
	}
	return false, false
}
