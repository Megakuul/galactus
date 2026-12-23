package main

import (
	"path/filepath"
	"testing"

	"github.com/megakuul/galactus/internal/node/probe"
	"github.com/megakuul/galactus/internal/proto"
)

func TestSpeedometerKeepsTheBest(t *testing.T) {
	file := filepath.Join(t.TempDir(), speedFile)
	start := func(model string, single, all float64) proto.CPU {
		t.Helper()
		calls := 0
		s := &speedometer{file: file, measure: func() probe.Speed { calls++; return probe.Speed{Single: single, All: all} }}
		c := proto.Capabilities{CPU: proto.CPU{Model: model, Threads: 10}}
		s.fill(&c)
		s.fill(&c)
		if calls != 1 {
			t.Fatalf("measured %d times in one run of the helper", calls)
		}
		return c.CPU
	}
	if c := start("Apple M4", 2.204, 11); c.Speed != 2.2 || c.SpeedAll != 11 {
		t.Fatalf("first start: %+v", c)
	}
	if c := start("Apple M4", 1.1, 12); c.Speed != 2.2 || c.SpeedAll != 12 {
		t.Fatalf("a busy start must not make the machine slower: %+v", c)
	}
	if c := start("Apple M9", 1.5, 5); c.Speed != 1.5 || c.SpeedAll != 5 {
		t.Fatalf("another processor starts anew: %+v", c)
	}
}
