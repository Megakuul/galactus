package core

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxProjectName is how long a project's name may be, in characters.
const MaxProjectName = 80

// ProjectName returns a project's name as it is kept: one short line. Agents
// read it in their instructions, where a longer one could pass for more than
// a name.
func ProjectName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	switch {
	case name == "":
		return "", fmt.Errorf("%w: project name is required", ErrInvalid)
	case utf8.RuneCountInString(name) > MaxProjectName:
		return "", fmt.Errorf("%w: a project's name has at most %d characters", ErrInvalid, MaxProjectName)
	case strings.ContainsFunc(name, unicode.IsControl):
		return "", fmt.Errorf("%w: a project's name must not contain control characters", ErrInvalid)
	}
	return name, nil
}
