package main

import (
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// The demo's session at a limit can be moved to the account that is free.
func TestMoveAtLimit(t *testing.T) {
	h := demo(t)
	var free struct{ Account *core.FreeAccount }
	h.want(200, "GET", "/sessions/limited/free-account", nil, &free)
	if free.Account == nil || free.Account.ID != "acc-claude-max" {
		t.Fatalf("%+v", free.Account)
	}
	h.want(409, "POST", "/sessions/limited/move", obj{"account_id": "acc-codex"}, nil)
	h.want(200, "POST", "/sessions/limited/move", obj{"account_id": free.Account.ID}, nil)
	if s := h.session("limited"); s.AccountID != "acc-claude-max" || s.State != core.SessionRunning {
		t.Errorf("%+v", s)
	}
	h.want(409, "POST", "/sessions/limited/move", obj{}, nil)
}
