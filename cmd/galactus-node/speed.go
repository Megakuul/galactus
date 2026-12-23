package main

import (
	"encoding/json"
	"math"
	"os"
	"sync"

	"github.com/megakuul/galactus/internal/node/probe"
	"github.com/megakuul/galactus/internal/proto"
)

// speedFile remembers in the state directory how fast this machine was at best.
const speedFile = "speed.json"

type speedRecord struct {
	Version int    `json:"version"`
	Model   string `json:"model"`
	Threads int    `json:"threads"`
	probe.Speed
}

// speedometer measures the processor once per start of the helper, before the
// first report and so before any job. A machine busy with something else at
// that moment looks slower than it is, so the best result of all starts
// counts.
type speedometer struct {
	file    string             // "": remember nothing
	measure func() probe.Speed // nil: probe.MeasureSpeed

	once sync.Once
	best probe.Speed
}

func (s *speedometer) fill(c *proto.Capabilities) {
	s.once.Do(func() {
		measure := s.measure
		if measure == nil {
			measure = probe.MeasureSpeed
		}
		s.best = measure()
		if s.file == "" {
			return
		}
		rec := speedRecord{Version: probe.SpeedVersion, Model: c.CPU.Model, Threads: c.CPU.Threads}
		var old speedRecord
		if b, err := os.ReadFile(s.file); err == nil && json.Unmarshal(b, &old) == nil &&
			old.Version == rec.Version && old.Model == rec.Model && old.Threads == rec.Threads {
			s.best.Single = max(s.best.Single, old.Single)
			s.best.All = max(s.best.All, old.All)
		}
		rec.Speed = s.best
		// Not being able to remember it costs accuracy, nothing else.
		if b, err := json.Marshal(rec); err == nil {
			tmp := s.file + ".tmp"
			if os.WriteFile(tmp, b, 0o600) == nil {
				os.Rename(tmp, s.file)
			}
		}
	})
	c.CPU.Speed, c.CPU.SpeedAll = round2(s.best.Single), round2(s.best.All)
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }
