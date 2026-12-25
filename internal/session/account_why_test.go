package session

import (
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestAccountWhy(t *testing.T) {
	most := core.Picked{Account: core.Account{ID: "a"}, Why: "most left"}
	asked := core.Picked{Account: core.Account{ID: "a"}}
	for _, c := range []struct {
		in     core.StartSession
		prefer string
		got    core.Picked
		want   string
	}{
		{core.StartSession{}, "", most, "most left"},
		{core.StartSession{}, "a", asked, "set for this project"},
		{core.StartSession{}, "b", most, "most left; the project's account cannot work now"},
		{core.StartSession{AccountID: "a"}, "a", asked, "chosen for this session"},
		{core.StartSession{AccountID: "b"}, "b", most, "most left; the account chosen first cannot work now"},
		// Ideas that start by themselves have chosen by the same rule.
		{core.StartSession{AccountID: "a", AccountWhy: "most left"}, "a", asked, "most left"},
	} {
		if got := accountWhy(c.in, c.prefer, c.got); got != c.want {
			t.Errorf("%+v, prefer %q: %q, want %q", c.in, c.prefer, got, c.want)
		}
	}
}
