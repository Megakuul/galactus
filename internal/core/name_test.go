package core

import (
	"errors"
	"strings"
	"testing"
)

func TestProjectName(t *testing.T) {
	for in, want := range map[string]string{
		"Orbit Notes":           "Orbit Notes",
		" two\n\nlines\u2028x ": "two lines x",
		strings.Repeat("ü", 80): strings.Repeat("ü", 80),
		strings.Repeat("ü", 81): "",
		" \n ":                  "",
		"bell\a":                "",
		"👩‍🚀 crew":              "👩‍🚀 crew",
	} {
		got, err := ProjectName(in)
		if got != want || (want == "") != errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
}
