package api

import (
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestPushTrouble(t *testing.T) {
	p := newEnv(t).srv.push
	hear := func(open ...core.Trouble) (told, over []string) {
		m := core.Message{Topic: core.TopicTrouble, Payload: append([]core.Trouble{}, open...)}
		over = p.settled(m)
		p.forget(over)
		for _, n := range p.forTrouble(open) {
			told = append(told, n.Title)
			rec := p.record(m)
			rec.State = n.state
			p.mu.Lock()
			p.news[n.Tag] = rec
			p.mu.Unlock()
			p.keep(n.Tag, rec)
		}
		return told, over
	}
	low := core.Trouble{ID: "disk/main", Title: "nearly full", URL: "/nodes/@server#disks"}
	full := core.Trouble{ID: "disk/main", Title: "full", Severe: true}
	backup := core.Trouble{ID: "backup/p-1/c/db", Title: "backup failed"}
	step := func(when string, wantTold, wantOver int, open ...core.Trouble) {
		t.Helper()
		if told, over := hear(open...); len(told) != wantTold || len(over) != wantOver {
			t.Fatalf("%s: told %v, over %v", when, told, over)
		}
	}
	step("low", 1, 0, low)
	step("still low", 0, 0, low)
	step("a backup too", 1, 0, low, backup)
	step("worse", 1, 0, full, backup)
	step("still full", 0, 0, full, backup)
	step("a little better", 0, 0, low, backup)
	p.news = map[string]toldRecord{} // a restart
	if err := p.loadTold(t.Context()); err != nil {
		t.Fatal(err)
	}
	step("told before the restart", 0, 0, full, backup)
	step("room again", 0, 1, backup)
	step("over", 0, 1)
	step("again within a day", 0, 0, core.Trouble{ID: backup.ID, Title: "backup failed", Quiet: true})
	step("again", 1, 0, backup)
}
