package proto

import "testing"

func TestStricterIsolation(t *testing.T) {
	for _, c := range []struct{ owner, console, want Isolation }{
		{"", "", IsolationAuto},
		{IsolationNone, "", IsolationAuto},
		{IsolationNone, IsolationNone, IsolationNone},
		{IsolationNone, IsolationStrong, IsolationStrong},
		// The console cannot go below what the owner decided.
		{IsolationStandard, IsolationNone, IsolationStandard},
		{IsolationStrong, IsolationAuto, IsolationStrong},
		// From a newer control plane.
		{IsolationAuto, "fortress", IsolationStrong},
	} {
		if got := StricterIsolation(c.owner, c.console); got != c.want {
			t.Errorf("owner %q, console %q: %q, want %q", c.owner, c.console, got, c.want)
		}
	}
	if _, err := ParseIsolation("maximum"); err == nil {
		t.Error("an unknown level was accepted")
	}
	if l, err := ParseIsolation(" Strong "); err != nil || l != IsolationStrong {
		t.Errorf("%q %v", l, err)
	}
}
