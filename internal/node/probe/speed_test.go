package probe

import (
	"runtime"
	"testing"
	"time"
)

func TestMeasureSpeed(t *testing.T) {
	s := measureSpeed(30*time.Millisecond, 60*time.Millisecond)
	t.Logf("%s/%s, %d threads: %+v", runtime.GOOS, runtime.GOARCH, runtime.GOMAXPROCS(0), s)
	if s.Single <= 0 || s.All <= 0 {
		t.Fatalf("no speed measured: %+v", s)
	}
}

func BenchmarkSpeed(b *testing.B) {
	for b.Loop() {
		s := MeasureSpeed()
		b.ReportMetric(s.Single, "single")
		b.ReportMetric(s.All, "all")
	}
}
