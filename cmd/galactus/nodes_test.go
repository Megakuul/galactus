package main

import (
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func TestNodesTableShowsRefusal(t *testing.T) {
	n := wire.NodeView{Node: core.Node{Name: "laptop", Online: true, Capabilities: proto.Capabilities{
		Isolation: "none", Owner: &proto.OwnerSettings{RequireIsolation: true},
	}}, EffectiveLimits: proto.Limits{Cores: 8}}
	var b strings.Builder
	writeNodesTable(&b, []wire.NodeView{n}, time.Now())
	if s := b.String(); !strings.Contains(s, "refuses jobs") || !strings.Contains(s, "-/8") {
		t.Errorf("table does not say that the node takes no jobs:\n%s", s)
	}
}

func TestNodesTableShowsWhatTakesNoJobs(t *testing.T) {
	for want, load := range map[string]proto.Load{"short of disk space": {DiskLow: true}, "updating": {Updating: true}} {
		n := wire.NodeView{Node: core.Node{Name: "mini", Online: true, Load: load}, EffectiveLimits: proto.Limits{Cores: 9}}
		var b strings.Builder
		writeNodesTable(&b, []wire.NodeView{n}, time.Now())
		if s := b.String(); !strings.Contains(s, want) || !strings.Contains(s, "-/9") || strings.Contains(s, "online") {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
}
