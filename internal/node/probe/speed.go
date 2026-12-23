package probe

import (
	"compress/flate"
	"io"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Core counts and clock rates do not compare across architectures: a current
// Apple core does about twice the work of a desktop core from 2019, and a
// hyperthread is no core at all. So the helper measures. The work is what
// builds and tests mostly do on a CPU (sorting, hashing, branching over text,
// compressing), in plain Go, so that no instruction set extension decides.

const (
	// SpeedVersion changes with the work below: results of different
	// versions do not compare.
	SpeedVersion = 1
	// speedUnit is how many rounds a second one core of the reference, an
	// AMD Ryzen 7 3800X, does: speed 1.0.
	speedUnit = 620.0

	speedSingleFor = 200 * time.Millisecond
	speedAllFor    = 400 * time.Millisecond
)

// Speed is what MeasureSpeed found, 1.0 being one core of a Ryzen 7 3800X.
type Speed struct {
	Single float64 `json:"single"` // one busy core
	All    float64 `json:"all"`    // all threads busy, together
}

// speedWork is the state of one worker, allocated once so that the garbage
// collector is not what gets measured.
type speedWork struct {
	words []string
	order []string
	count map[string]int
	text  []byte
	fl    *flate.Writer
}

func newSpeedWork() *speedWork {
	const n = 6000
	w := &speedWork{words: make([]string, n), order: make([]string, n), count: make(map[string]int, n)}
	x := uint32(2463534242)
	for i := range w.words {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		w.words[i] = "ident" + strconv.Itoa(int(x%4096)) + "_" + strconv.Itoa(int(x>>20))
		w.text = append(append(w.text, w.words[i]...), ' ')
	}
	w.fl, _ = flate.NewWriter(io.Discard, flate.DefaultCompression) // the level is valid
	return w
}

func (w *speedWork) round() {
	copy(w.order, w.words)
	slices.Sort(w.order)
	clear(w.count)
	for _, s := range w.words {
		w.count[s]++
	}
	w.fl.Reset(io.Discard)
	w.fl.Write(w.text)
	w.fl.Close()
}

// MeasureSpeed keeps the machine busy for a little over half a second. Other
// programs running meanwhile lower the result, never raise it.
func MeasureSpeed() Speed { return measureSpeed(speedSingleFor, speedAllFor) }

func measureSpeed(single, all time.Duration) Speed {
	n := runtime.GOMAXPROCS(0)
	works := make([]*speedWork, n)
	for i := range works {
		works[i] = newSpeedWork()
	}
	var s Speed
	// The best round: the ones before it may have run on a core that was
	// still clocking up, or shared it with something else.
	best := time.Duration(0)
	for start := time.Now(); best == 0 || time.Since(start) < single; {
		t := time.Now()
		works[0].round()
		if d := time.Since(t); d > 0 && (best == 0 || d < best) {
			best = d
		}
	}
	s.Single = float64(time.Second) / float64(best) / speedUnit

	var rounds atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for _, w := range works {
		wg.Go(func() {
			for time.Since(start) < all {
				w.round()
				rounds.Add(1)
			}
		})
	}
	wg.Wait()
	s.All = float64(rounds.Load()) / time.Since(start).Seconds() / speedUnit
	return s
}
