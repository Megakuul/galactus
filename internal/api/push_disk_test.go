package api

import (
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func TestPushFullDiskOfANode(t *testing.T) {
	clk := &clock{t: time.Now()}
	p := newEnv(t, func(s *envSetup) { s.now = clk.now }).srv.push
	look := func(low bool, later time.Duration) (*pushPayload, []string) {
		clk.advance(later)
		m := core.Message{Topic: core.TopicNode, Payload: core.Node{ID: "n1", Name: "mini", Online: true, Load: proto.Load{DiskLow: low}}}
		tags := p.settled(m)
		return p.notification(m), tags
	}
	quiet := func(when string, low bool, later time.Duration) {
		t.Helper()
		if n, tags := look(low, later); n != nil || tags != nil {
			t.Fatalf("%s: %+v %v", when, n, tags)
		}
	}
	quiet("room", false, 0)
	quiet("the helper is still cleaning up", true, 0)
	quiet("that was enough", false, 5*time.Minute)
	quiet("low again", true, time.Minute)
	n, _ := look(true, 21*time.Minute)
	if n == nil || n.URL != "/nodes/n1" || !strings.Contains(n.Title, "mini") {
		t.Fatalf("%+v", n)
	}
	quiet("told already", true, 48*time.Hour)
	p.fullDisks = map[string]*diskNotice{} // a restart
	quiet("told before the restart", true, 0)
	quiet("told before the restart", true, time.Hour)
	if n, tags := look(false, time.Minute); n != nil || len(tags) != 1 || tags[0] != "disk-n1" {
		t.Fatalf("%+v %v", n, tags)
	}
	quiet("low once more", true, time.Minute)
	if n, _ := look(true, time.Hour); n == nil {
		t.Fatal("a new shortage days later was not told")
	}
	look(false, time.Minute)
	quiet("hovering", true, time.Minute)
	quiet("hovering", true, time.Hour)
}
