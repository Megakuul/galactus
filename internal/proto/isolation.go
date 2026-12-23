package proto

import (
	"fmt"
	"strings"
)

// Isolation is how strongly a node keeps jobs away from the rest of the
// machine. It is set in two places, on the machine by its owner and in the
// console per node (Limits.Isolation), and the stricter one counts: the
// control plane can ask for more than the owner did, never for less.
type Isolation string

const (
	// IsolationNone: jobs run directly as the helper's user, also where
	// containers would work.
	IsolationNone Isolation = "none"
	// IsolationAuto, the default: containers where they work, otherwise the
	// same as none. The empty string means the same.
	IsolationAuto Isolation = "auto"
	// IsolationStandard: a container on Linux, the system's sandbox on
	// macOS. Where neither works the node runs no jobs.
	IsolationStandard Isolation = "standard"
	// IsolationStrong: standard plus further layers, at the price of what
	// jobs can reach. Linux only; elsewhere the node runs no jobs.
	IsolationStrong Isolation = "strong"
)

// IsolationLevels lists every level from the weakest to the strongest.
var IsolationLevels = []Isolation{IsolationNone, IsolationAuto, IsolationStandard, IsolationStrong}

func (i Isolation) rank() int {
	for n, l := range IsolationLevels {
		if i.Norm() == l {
			return n
		}
	}
	// A level this version does not know is taken for the strongest one: a
	// newer control plane must not end up with less than it asked for.
	return len(IsolationLevels) - 1
}

// Norm spells out the default.
func (i Isolation) Norm() Isolation {
	if i == "" {
		return IsolationAuto
	}
	return i
}

// AtLeast reports whether i is as strict as o or stricter.
func (i Isolation) AtLeast(o Isolation) bool { return i.rank() >= o.rank() }

// StricterIsolation returns the stricter of two levels, always one of
// IsolationLevels.
func StricterIsolation(a, b Isolation) Isolation {
	return IsolationLevels[max(a.rank(), b.rank())]
}

// ParseIsolation checks a level given by a person.
func ParseIsolation(s string) (Isolation, error) {
	i := Isolation(strings.ToLower(strings.TrimSpace(s))).Norm()
	for _, l := range IsolationLevels {
		if i == l {
			return l, nil
		}
	}
	return "", fmt.Errorf("unknown isolation level %q: use none, auto, standard or strong", s)
}
