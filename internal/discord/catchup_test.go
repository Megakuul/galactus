package discord

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func (h *harness) posts(sid string) string {
	var all []string
	for _, m := range h.api.msgsIn(h.kv(nsSessionThread, sid)) {
		all = append(all, m.Content)
	}
	return strings.Join(all, "\n")
}

// What happened while the bot was away, or Discord was, is posted once.
func TestCatchUp(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ctx := context.Background()
	h.bot.catchUp(ctx)
	h.bot.handleBus(ctx, ev("s1", 1, core.EventState, map[string]string{"state": "running"}))

	// The turn, a deployment and a pull request end during a restart.
	raw, _ := json.Marshal(map[string]string{"text": "The rocket flies"})
	h.sessions.events["s1"] = []core.Event{{SessionID: "s1", Seq: 4, Kind: core.EventAssistant, Data: raw}}
	s := h.sessions.sessions["s1"]
	s.State, s.UpdatedAt = core.SessionIdle, h.now().Add(1)
	h.sessions.sessions["s1"] = s
	h.deploys.deps = []core.Deployment{
		{ID: "d2", ProjectID: "proj1", ClusterID: "c1", SessionID: "s1", State: core.DeployFailed, Error: "no space", EndedAt: h.now().Add(1)},
		{ID: "d1", ProjectID: "proj1", ClusterID: "c1", SessionID: "s1", State: core.DeployFailed, Error: "long ago", EndedAt: h.now().Add(-1)},
	}
	h.bot = h.newBot()
	h.sync()
	for range 2 {
		h.bot.catchUp(ctx)
		all := h.posts("s1")
		if strings.Count(all, "The rocket flies") != 1 || strings.Count(all, "waiting for you") != 1 || strings.Count(all, "no space") != 1 || strings.Contains(all, "long ago") {
			t.Fatalf("posts: %q", all)
		}
	}

	// Discord does not take anything for a while.
	h.api.down.Store(true)
	h.bot.handleBus(ctx, ev("s1", 5, core.EventState, map[string]string{"state": "running"}))
	h.bot.handleBus(ctx, core.Message{Topic: core.TopicPullRequest, Payload: core.PullRequestOpened{SessionID: "s1", PR: core.PullRequest{Number: 3, URL: "https://github.com/o/r/pull/3"}}})
	h.bot.handleBus(ctx, core.Message{Topic: core.TopicAccountLogin, Payload: core.Account{ID: "acc1", Label: "personal", NeedsLogin: true}})
	h.bot.handleBus(ctx, ev("s1", 6, core.EventState, map[string]string{"state": "failed", "detail": "boom"}))
	s.State, s.UpdatedAt = core.SessionFailed, h.now().Add(2)
	h.sessions.sessions["s1"] = s
	h.api.down.Store(false)
	h.bot = h.newBot()
	h.sync()
	for range 2 {
		h.bot.catchUp(ctx)
		all := h.posts("s1")
		if strings.Count(all, "/pull/3") != 1 || strings.Count(all, "Session failed") != 1 || strings.Count(all, "The rocket flies") != 1 {
			t.Fatalf("posts: %q", all)
		}
		inbox := 0
		for _, m := range h.api.msgsIn(h.kv(nsMeta, "inbox")) {
			inbox += strings.Count(m.Content, "lost its login")
		}
		if inbox != 1 {
			t.Fatalf("%d notices about the login", inbox)
		}
	}
}
