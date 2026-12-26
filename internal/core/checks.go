package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// DeliveryCheck is a command that has to pass on a machine before work is
// delivered. It is written under "checks" in a galactus.json, by name.
type DeliveryCheck struct {
	Name string `json:"name"`
	Run  string `json:"run"`
	// If is a file: the check is for projects that have it. Empty: for all.
	If string `json:"if,omitempty"`
	// OS is the system it has to run on. Empty: Linux, or macOS where no
	// Linux machine is on.
	OS string `json:"os,omitempty"`
}

// Where a check of a project comes from.
const (
	CheckShared  = "shared"  // written once for all projects
	CheckProject = "project" // the project's galactus.json has it, or changes it
)

// ProjectCheck is a check as it is for one project.
type ProjectCheck struct {
	DeliveryCheck
	From string `json:"from"`
	// Off: the project switched a shared one off.
	Off bool `json:"off,omitempty"`
	// Applies: it runs before a delivery of this project.
	Applies bool `json:"applies"`
}

// DeliveryPlan is what a delivery of a session's work has to pass first.
type DeliveryPlan struct {
	Commit string
	// Nothing: the default branch has the commit already.
	Nothing bool
	// Elsewhere: the working tree is on another commit.
	Elsewhere bool
	// Uncommitted counts the paths of the working tree that are not in it.
	Uncommitted int
	Checks      []ProjectCheck
	// Changed says which checks of the project this work changes.
	Changed []string
}

const (
	maxChecks   = 40
	maxCheckRun = 4000
)

var checkNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$`)

func (c DeliveryCheck) problem() string {
	switch {
	case !checkNameRE.MatchString(c.Name):
		return fmt.Sprintf("the name %.60q has to be 1 to 40 letters, digits, dots, - or _", c.Name)
	case strings.TrimSpace(c.Run) == "":
		return fmt.Sprintf("%s: \"run\" is missing, the command", c.Name)
	case len(c.Run) > maxCheckRun || !utf8.ValidString(c.Run) || strings.ContainsRune(c.Run, 0):
		return fmt.Sprintf("%s: the command is longer than %d characters or no text", c.Name, maxCheckRun)
	case c.If != "" && (len(c.If) > 300 || strings.ContainsAny(c.If, "\x00\n\r\\") || path.IsAbs(c.If) || path.Clean(c.If) != c.If || c.If == "." || c.If == ".." || strings.HasPrefix(c.If, "../")):
		return fmt.Sprintf("%s: \"if\" names one file of the project, for example go.mod or web/package.json", c.Name)
	case !slices.Contains([]string{"", "linux", "darwin", "windows"}, c.OS):
		return fmt.Sprintf("%s: \"os\" is linux, darwin or windows", c.Name)
	}
	return ""
}

// ValidChecks checks the list and sorts it by name.
func ValidChecks(list []DeliveryCheck) ([]DeliveryCheck, error) {
	if len(list) > maxChecks {
		return nil, fmt.Errorf("%w: at most %d checks", ErrInvalid, maxChecks)
	}
	out := slices.Clone(list)
	slices.SortFunc(out, func(a, b DeliveryCheck) int { return strings.Compare(a.Name, b.Name) })
	for i, c := range out {
		if p := c.problem(); p != "" {
			return nil, fmt.Errorf("%w: checks: %s", ErrInvalid, p)
		}
		if i > 0 && out[i-1].Name == c.Name {
			return nil, fmt.Errorf("%w: checks: %s is there twice", ErrInvalid, c.Name)
		}
	}
	return out, nil
}

// checkEntry is one entry under "checks": false, true or an object.
type checkEntry struct {
	off      bool
	run      *string
	when, os *string
}

func readChecks(raw json.RawMessage) (map[string]checkEntry, error) {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: checks: %s", ErrInvalid, fmt.Sprintf(format, args...))
	}
	var m map[string]json.RawMessage
	if len(raw) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, bad("an object with a check under each name is needed")
	}
	if len(m) > maxChecks {
		return nil, bad("at most %d", maxChecks)
	}
	out := map[string]checkEntry{}
	for name, v := range m {
		switch s := string(bytes.TrimSpace(v)); s {
		case "true", "false":
			out[name] = checkEntry{off: s == "false"}
			continue
		case "null":
			return nil, bad("%.60s: an object with \"run\", or false to switch it off", name)
		}
		var o struct {
			Run *string `json:"run"`
			If  *string `json:"if"`
			OS  *string `json:"os"`
		}
		dec := json.NewDecoder(bytes.NewReader(v))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&o); err != nil {
			return nil, bad("%.60s: an object with \"run\", \"if\" and \"os\", or false to switch it off (%v)", name, err)
		}
		out[name] = checkEntry{run: o.Run, when: o.If, os: o.OS}
	}
	return out, nil
}

// MergeChecks returns the checks of a project from its own entries under
// "checks" (raw, nil for none) and the shared ones. An entry with a command
// takes the place of the shared check of its name; one without changes only
// what it names; false switches it off. has tells which files the project has.
func MergeChecks(shared []DeliveryCheck, raw json.RawMessage, has func(file string) (bool, error)) ([]ProjectCheck, error) {
	own, err := readChecks(raw)
	if err != nil {
		return nil, err
	}
	all := map[string]ProjectCheck{}
	for _, c := range shared {
		all[c.Name] = ProjectCheck{DeliveryCheck: c, From: CheckShared}
	}
	for _, name := range slices.Sorted(maps.Keys(own)) {
		e := own[name]
		c, known := all[name]
		if e.off {
			if known { // switching off what is not there means nothing
				c.Off, c.From = true, CheckProject
				all[name] = c
			}
			continue
		}
		if e.run != nil {
			c.DeliveryCheck = DeliveryCheck{Run: *e.run}
		}
		if e.when != nil {
			c.If = *e.when
		}
		if e.os != nil {
			c.OS = *e.os
		}
		if e.run == nil && e.when == nil && e.os == nil {
			if !known {
				return nil, fmt.Errorf("%w: checks: %.60s: \"run\" is missing, and there is no shared check of this name", ErrInvalid, name)
			}
			continue // true: as shared
		}
		c.Name, c.From = name, CheckProject
		all[name] = c
	}
	out := []ProjectCheck{}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		c := all[name]
		if p := c.problem(); p != "" {
			return nil, fmt.Errorf("%w: checks: %s", ErrInvalid, p)
		}
		if c.Applies = !c.Off; c.Applies && c.If != "" {
			if c.Applies, err = has(c.If); err != nil {
				return nil, err
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// SharedChecks reads what is under "checks" in the galactus.json of the global
// configuration, over the ones written in the console: a name that both have
// is the repository's.
func SharedChecks(console []DeliveryCheck, raw json.RawMessage) ([]DeliveryCheck, error) {
	all, err := MergeChecks(console, raw, func(string) (bool, error) { return true, nil })
	if err != nil {
		return nil, err
	}
	var out []DeliveryCheck
	for _, c := range all {
		if !c.Off {
			out = append(out, c.DeliveryCheck)
		}
	}
	return out, nil
}

// ChangedChecks names the checks that before and now differ in, for people.
func ChangedChecks(before, now []ProjectCheck) []string {
	old := map[string]ProjectCheck{}
	for _, c := range before {
		old[c.Name] = c
	}
	out := []string{}
	for _, c := range now {
		b, ok := old[c.Name]
		delete(old, c.Name)
		switch {
		case !ok:
			out = append(out, c.Name+" is new")
		case c.Off && !b.Off:
			out = append(out, c.Name+" is switched off")
		case !c.Off && b.Off:
			out = append(out, c.Name+" is switched on again")
		case c.Run != b.Run:
			out = append(out, fmt.Sprintf("%s runs %q instead of %q", c.Name, c.Run, b.Run))
		case c.If != b.If || c.OS != b.OS:
			out = append(out, c.Name+" applies in other cases")
		case b.Applies && !c.Applies:
			out = append(out, fmt.Sprintf("%s does not run any more, because %s is gone", c.Name, c.If))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(old)) {
		out = append(out, name+" is gone")
	}
	return out
}
