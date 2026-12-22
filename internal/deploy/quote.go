package deploy

import (
	"errors"
	"fmt"
	"strings"
)

// shellQuote returns s as one POSIX shell word. Everything is wrapped in
// single quotes, inside which the shell interprets nothing; a single quote
// itself is written by closing the quotes, adding an escaped quote, and
// opening them again.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shellJoin quotes an argument vector into one command line that a POSIX
// shell splits back into exactly argv.
func shellJoin(argv []string) (string, error) {
	if len(argv) == 0 {
		return "", errors.New("empty command")
	}
	if argv[0] == "" {
		return "", errors.New("empty command name")
	}
	words := make([]string, len(argv))
	for i, a := range argv {
		// A C string cannot carry NUL, so the remote exec could never
		// receive it; refusing is better than silently truncating.
		if strings.IndexByte(a, 0) >= 0 {
			return "", fmt.Errorf("argument %d contains a NUL byte", i)
		}
		words[i] = shellQuote(a)
	}
	return strings.Join(words, " "), nil
}
