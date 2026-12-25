package inbox

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Random concurrent asks, answers, waits, moves and assigns. Afterwards:
// every question was answered at most once and keeps its first answer,
// every waiter on an answered question woke with that answer, every waiter
// whose context ended came back, the bus saw exactly one answered event per
// answered question, and every idea has at most one session, never changed
// once set.
func TestConcurrentInboxProp(t *testing.T) {
	for seed := int64(1); seed <= 20; seed++ {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			b, st, bus := newInbox()
			st.sessions = append(st.sessions, core.Session{ID: "sA", State: core.SessionRunning}, core.Session{ID: "sB", State: core.SessionRunning})
			st.projects = []core.Project{{ID: "p1"}, {ID: "p2"}, {ID: "old", Archived: true}}
			ctx := context.Background()
			r := rand.New(rand.NewSource(seed))

			var qids, iids []string
			for i := range 4 {
				q, err := b.Ask(ctx, core.Question{ProjectID: "p1", SessionID: "s", Text: fmt.Sprint("q", i)})
				if err != nil {
					t.Fatal(err)
				}
				qids = append(qids, q.ID)
				idea, err := b.AddIdea(ctx, core.Idea{Text: fmt.Sprint("idea", i)})
				if err != nil {
					t.Fatal(err)
				}
				iids = append(iids, idea.ID)
			}

			var (
				mu         sync.Mutex
				accepted   = map[string][]string{} // question -> answers that returned nil
				assigned   = map[string][]string{} // idea -> sessions whose AssignIdea returned nil
				waitsOK    atomic.Int64
				wg         sync.WaitGroup
				waitResult = make(chan [2]string, 1000)
			)
			for g := 0; g < 12; g++ {
				seed := r.Int63()
				wg.Add(1)
				go func() {
					defer wg.Done()
					r := rand.New(rand.NewSource(seed))
					for n := 0; n < 25; n++ {
						qid := qids[r.Intn(len(qids))]
						iid := iids[r.Intn(len(iids))]
						switch r.Intn(6) {
						case 0, 1:
							a := fmt.Sprintf("answer-%d", r.Intn(1000))
							if err := b.Answer(ctx, qid, " "+a+" "); err == nil {
								mu.Lock()
								accepted[qid] = append(accepted[qid], a)
								mu.Unlock()
							} else if !errors.Is(err, core.ErrConflict) {
								t.Error(err)
							}
						case 2:
							wctx, cancel := context.WithTimeout(ctx, time.Duration(r.Intn(3))*time.Millisecond)
							q, err := b.Wait(wctx, qid)
							cancel()
							if err == nil {
								if !q.Answered {
									t.Errorf("Wait returned an unanswered question without error")
								}
								waitsOK.Add(1)
								waitResult <- [2]string{qid, q.Answer}
							} else if !errors.Is(err, context.DeadlineExceeded) {
								t.Error(err)
							}
						case 3:
							s := []string{"sA", "sB", ""}[r.Intn(3)]
							if err := b.AssignIdea(ctx, iid, s); err == nil {
								mu.Lock()
								assigned[iid] = append(assigned[iid], s)
								mu.Unlock()
							}
						case 4:
							b.MoveIdea(ctx, iid, []string{"p1", "p2", "", "old", "missing"}[r.Intn(5)])
						case 5:
							if _, err := b.Ask(ctx, core.Question{ID: qid, Text: "overwrite?"}); !errors.Is(err, core.ErrConflict) {
								t.Errorf("re-asking an existing ID: %v", err)
							}
						}
					}
				}()
			}
			// Long waiters that must all wake once each question is answered.
			for _, qid := range qids {
				for range 3 {
					wg.Add(1)
					go func() {
						defer wg.Done()
						wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
						defer cancel()
						q, err := b.Wait(wctx, qid)
						if err != nil {
							t.Errorf("long waiter on %s: %v", qid, err)
							return
						}
						waitResult <- [2]string{qid, q.Answer}
					}()
				}
			}
			// Make sure everything gets answered eventually.
			time.Sleep(5 * time.Millisecond)
			for _, qid := range qids {
				if err := b.Answer(ctx, qid, "final"); err == nil {
					mu.Lock()
					accepted[qid] = append(accepted[qid], "final")
					mu.Unlock()
				}
			}
			wg.Wait()
			close(waitResult)

			for _, qid := range qids {
				if n := len(accepted[qid]); n != 1 {
					t.Fatalf("question %s accepted %d answers: %v", qid, n, accepted[qid])
				}
				q, _ := b.Get(ctx, qid)
				if !q.Answered || q.Answer != accepted[qid][0] || q.Text == "overwrite?" {
					t.Fatalf("question %s: %+v, accepted %v", qid, q, accepted[qid])
				}
			}
			for res := range waitResult {
				if res[1] != accepted[res[0]][0] {
					t.Fatalf("waiter on %s got %q, answer is %q", res[0], res[1], accepted[res[0]][0])
				}
			}
			b.mu.Lock()
			if len(b.waiters) != 0 {
				t.Errorf("%d waiter entries leaked", len(b.waiters))
			}
			b.mu.Unlock()
			answeredEvents := map[string]int{}
			bus.mu.Lock()
			for _, m := range bus.msgs {
				if q, ok := m.Payload.(core.Question); ok && q.Answered {
					answeredEvents[q.ID]++
				}
			}
			bus.mu.Unlock()
			for _, qid := range qids {
				if answeredEvents[qid] != 1 {
					t.Fatalf("question %s published as answered %d times", qid, answeredEvents[qid])
				}
			}
			for _, iid := range iids {
				idea, _ := b.GetIdea(ctx, iid)
				var sessions []string
				for _, s := range assigned[iid] {
					if s != "" && (len(sessions) == 0 || sessions[len(sessions)-1] != s) {
						sessions = append(sessions, s)
					}
				}
				if len(sessions) > 1 {
					t.Fatalf("idea %s assigned to %v", iid, sessions)
				}
				if len(sessions) == 1 && idea.SessionID != sessions[0] {
					t.Fatalf("idea %s has session %q, assigned %v", iid, idea.SessionID, sessions)
				}
				if idea.ProjectID == "old" || idea.ProjectID == "missing" {
					t.Fatalf("idea %s filed under %q", iid, idea.ProjectID)
				}
			}
		})
	}
}

func FuzzAskAnswerText(f *testing.F) {
	for _, s := range []string{"", " ", "\t\n", "a", " a ", " ", "​", "\x00", "\xff"} {
		f.Add(s, s)
	}
	f.Fuzz(func(t *testing.T, text, answer string) {
		b, _, _ := newInbox()
		ctx := context.Background()
		q, err := b.Ask(ctx, core.Question{Text: text})
		if strings.TrimSpace(text) == "" {
			if err == nil {
				t.Fatalf("blank question %q accepted", text)
			}
			return
		}
		if err != nil || q.Text != strings.TrimSpace(text) {
			t.Fatalf("Ask(%q) = %+v, %v", text, q, err)
		}
		err = b.Answer(ctx, q.ID, answer)
		if (strings.TrimSpace(answer) == "") != (err != nil) {
			t.Fatalf("Answer(%q): %v", answer, err)
		}
	})
}
