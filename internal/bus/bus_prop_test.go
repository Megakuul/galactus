package bus

import (
	"fmt"
	"math/rand"
	"sync"
	"testing"
	"time"
)

// Publishers never block on slow or absent readers, cancelling while
// publishing never panics (no send on a closed channel), and each subscriber
// sees every publisher's messages in publish order (possibly with gaps).
func TestBusConcurrencyProp(t *testing.T) {
	for seed := int64(1); seed <= 5; seed++ {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			b := New()
			r := rand.New(rand.NewSource(seed))
			topics := []string{"a", "b", "c"}
			const publishers, perPublisher = 4, 2000
			var wg sync.WaitGroup
			type msg struct{ pub, n int }
			for s := 0; s < 12; s++ {
				var want []string
				for _, tp := range topics {
					if r.Intn(2) == 0 {
						want = append(want, tp)
					}
				}
				ch, cancel := b.Subscribe(want...)
				slow := r.Intn(3) == 0
				cancelAfter := -1
				if r.Intn(2) == 0 {
					cancelAfter = r.Intn(500)
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					last := map[int]int{}
					got := 0
					for m := range ch {
						p := m.Payload.(msg)
						if len(want) > 0 {
							ok := false
							for _, tp := range want {
								ok = ok || tp == m.Topic
							}
							if !ok {
								t.Errorf("subscriber of %v got %q", want, m.Topic)
							}
						}
						if n, seen := last[p.pub]; seen && p.n <= n {
							t.Errorf("publisher %d: %d after %d", p.pub, p.n, n)
						}
						last[p.pub] = p.n
						got++
						if slow {
							time.Sleep(50 * time.Microsecond)
						}
						if got == cancelAfter {
							cancel()
							cancel() // twice is fine
						}
					}
				}()
				if cancelAfter < 0 {
					defer cancel()
				}
				// Some subscribers never read at all.
				if r.Intn(4) == 0 {
					_, c2 := b.Subscribe()
					defer c2()
				}
			}
			start := time.Now()
			var pw sync.WaitGroup
			for p := 0; p < publishers; p++ {
				pw.Add(1)
				go func(p int) {
					defer pw.Done()
					for n := 0; n < perPublisher; n++ {
						b.Publish(topics[n%len(topics)], msg{p, n})
					}
				}(p)
			}
			pw.Wait()
			if d := time.Since(start); d > 5*time.Second {
				t.Fatalf("publishing %d messages took %v: publishers block on readers", publishers*perPublisher, d)
			}
		})
	}
}

// Subscribing and cancelling concurrently with publishing, under -race.
func TestBusChurnProp(t *testing.T) {
	b := New()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for p := 0; p < 4; p++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					b.Publish("t", 1)
				}
			}
		}()
	}
	for i := 0; i < 2000; i++ {
		ch, cancel := b.Subscribe("t")
		if i%2 == 0 {
			<-ch
		}
		cancel()
		if _, ok := <-drain(ch); ok {
			t.Fatal("channel open after cancel")
		}
	}
	close(stop)
	wg.Wait()
	if len(b.subs) != 0 {
		t.Fatalf("%d subscriptions leaked", len(b.subs))
	}
}

// drain returns ch after consuming what is buffered, so the next receive
// tells whether it is closed.
func drain[T any](ch <-chan T) <-chan T {
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				c := make(chan T)
				close(c)
				return c
			}
		default:
			return ch
		}
	}
}
