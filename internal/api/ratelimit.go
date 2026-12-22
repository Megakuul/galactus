package api

import (
	"sync"
	"time"
)

// limiter is a token bucket per key with a shared bucket on top. The shared
// bucket bounds the work an attacker with many addresses can cause; the
// per-key bucket keeps one address from using the shared one up.
type limiter struct {
	mu      sync.Mutex
	now     func() time.Time
	burst   float64
	perSec  float64
	buckets map[string]*bucket
	global  bucket
	gBurst  float64
	gPerSec float64
}

type bucket struct {
	tokens float64
	last   time.Time
}

// maxBuckets bounds the memory an address-rotating client can make us hold.
const maxBuckets = 16384

func newLimiter(now func() time.Time, burst int, every time.Duration, globalBurst int, globalEvery time.Duration) *limiter {
	return &limiter{
		now:     now,
		burst:   float64(burst),
		perSec:  1 / every.Seconds(),
		buckets: map[string]*bucket{},
		global:  bucket{tokens: float64(globalBurst)},
		gBurst:  float64(globalBurst),
		gPerSec: 1 / globalEvery.Seconds(),
	}
}

func refill(b *bucket, now time.Time, burst, perSec float64) {
	if !b.last.IsZero() {
		b.tokens += now.Sub(b.last).Seconds() * perSec
		if b.tokens > burst {
			b.tokens = burst
		}
	}
	b.last = now
}

// allow takes one token for key. When it refuses it returns how long to wait.
func (l *limiter) allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()

	b := l.buckets[key]
	if b == nil {
		if len(l.buckets) >= maxBuckets {
			l.prune(now)
		}
		if len(l.buckets) >= maxBuckets {
			// Still full of active keys: fail closed for new ones.
			return false, time.Second
		}
		b = &bucket{tokens: l.burst}
		l.buckets[key] = b
	}
	refill(b, now, l.burst, l.perSec)
	if b.tokens < 1 {
		return false, time.Duration((1 - b.tokens) / l.perSec * float64(time.Second))
	}
	refill(&l.global, now, l.gBurst, l.gPerSec)
	if l.global.tokens < 1 {
		return false, time.Duration((1 - l.global.tokens) / l.gPerSec * float64(time.Second))
	}
	b.tokens--
	l.global.tokens--
	return true, 0
}

// prune drops buckets that have refilled completely; they carry no state.
func (l *limiter) prune(now time.Time) {
	for k, b := range l.buckets {
		if b.tokens+now.Sub(b.last).Seconds()*l.perSec >= l.burst {
			delete(l.buckets, k)
		}
	}
}
