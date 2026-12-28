package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// demoChat is one user's chat about a project. The answer being written
// goes on when nobody listens, as with the real server. Guarded by
// server.mu.
type demoChat struct {
	messages []core.ChatMessage
	answer   *demoAnswer
}

type demoAnswer struct {
	events []core.AsideEvent
	stop   chan struct{}
}

func (s *server) chatRoutes(api func(string, func(*http.Request) (any, error)), raw rawFunc) {
	chats := map[string]*demoChat{} // user and project; guarded by s.mu
	of := func(r *http.Request) *demoChat {
		key := s.userL(r).ID + "/" + r.PathValue("id")
		if chats[key] == nil {
			chats[key] = &demoChat{}
		}
		return chats[key]
	}
	// follow streams an answer from its start.
	follow := func(w http.ResponseWriter, r *http.Request, a *demoAnswer) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store, no-transform")
		enc := json.NewEncoder(w)
		rc := http.NewResponseController(w)
		for i := 0; r.Context().Err() == nil; {
			s.mu.Lock()
			news := a.events[i:len(a.events):len(a.events)]
			s.mu.Unlock()
			for _, e := range news {
				if enc.Encode(e) != nil || rc.Flush() != nil || e.Done || e.Error != "" {
					return
				}
			}
			i += len(news)
			time.Sleep(20 * time.Millisecond)
		}
	}

	api("GET /projects/{id}/chat", func(r *http.Request) (any, error) {
		if s.projects[r.PathValue("id")] == nil {
			return nil, notFound("project")
		}
		c := of(r)
		return core.Chat{Messages: append([]core.ChatMessage{}, c.messages...), Busy: c.answer != nil}, nil
	})
	api("DELETE /projects/{id}/chat", func(r *http.Request) (any, error) {
		c := of(r)
		if c.answer != nil {
			return nil, conflict("a question is being answered")
		}
		c.messages = nil
		for key := range s.files {
			if strings.HasPrefix(key, "chat:"+s.userL(r).ID+"/"+r.PathValue("id")+"/") {
				delete(s.files, key)
			}
		}
		return empty{}, nil
	})
	api("DELETE /projects/{id}/chat/answer", func(r *http.Request) (any, error) {
		if a := of(r).answer; a != nil {
			select {
			case a.stop <- struct{}{}:
			default:
			}
		}
		return empty{}, nil
	})
	raw("GET /projects/{id}/chat/answer", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		a := of(r).answer
		s.mu.Unlock()
		if a == nil {
			a = &demoAnswer{events: []core.AsideEvent{{Done: true}}}
		}
		follow(w, r, a)
	})
	raw("POST /projects/{id}/chat", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Text  string   `json:"text"`
			Files []string `json:"files"`
		}
		if err := decode(r, &in); err != nil || strings.TrimSpace(in.Text) == "" {
			fail(w, http.StatusBadRequest, "text is required")
			return
		}
		s.mu.Lock()
		p, c := s.projects[r.PathValue("id")], of(r)
		if p == nil || c.answer != nil {
			s.mu.Unlock()
			if p == nil {
				writeErr(w, notFound("project"))
			} else {
				fail(w, http.StatusConflict, "the previous question is still being answered")
			}
			return
		}
		files, err := s.takeFilesL("chat:"+s.userL(r).ID+"/"+p.ID+"/", in.Files)
		if err != nil {
			s.mu.Unlock()
			writeErr(w, err)
			return
		}
		c.messages = append(c.messages, core.ChatMessage{Role: "user", Text: in.Text, Files: files, Time: time.Now()})
		a := &demoAnswer{stop: make(chan struct{}, 1)}
		c.answer = a
		text := s.chatAnswerL(p, len(c.messages)/2+1)
		// Told to write an idea down, the demo writes down always the same, and
		// told that one waits, it puts one of that project behind another.
		idea := strings.Contains(strings.ToLower(in.Text), "idea")
		wait := idea && strings.Contains(strings.ToLower(in.Text), "wait")
		if wait {
			text = "I put it behind the other one."
		} else if idea {
			text = "I wrote it down. It waits with the other ideas until a session is started from it."
		}
		s.mu.Unlock()

		go func() {
			said, problem := "", ""
			emit := func(e core.AsideEvent, wait time.Duration) bool {
				s.mu.Lock()
				a.events = append(a.events, e)
				s.mu.Unlock()
				select {
				case <-a.stop:
					problem = "Stopped."
					return false
				case <-time.After(wait):
					return true
				}
			}
			if emit(core.AsideEvent{Step: "Reading the project"}, 700*time.Millisecond) && emit(core.AsideEvent{Step: "Read docs/STATUS.md"}, 700*time.Millisecond) {
				for _, word := range strings.SplitAfter(text, " ") {
					said += word
					if !emit(core.AsideEvent{Delta: word}, 40*time.Millisecond) {
						break
					}
				}
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			var ideas []core.ChatIdea
			if problem == "" && wait {
				for _, i := range sorted(s.ideas, func(a, b *core.Idea) bool { return a.ID < b.ID }) {
					if i.ProjectID != p.ID || i.SessionID != "" {
						continue
					}
					note := "waits for no other"
					if first := sorted(s.ideas, func(a, b *core.Idea) bool { return a.ID < b.ID }); len(first) > 0 {
						for _, f := range first {
							if f.ProjectID == p.ID && f.Done == "" && s.checkAfterL(i, []string{f.ID}) == nil {
								i.After, note = []string{f.ID}, "waits for “"+f.Title()+"”"
								break
							}
						}
					}
					s.publish(core.TopicIdea, i)
					ideas = append(ideas, core.ChatIdea{ID: i.ID, Text: i.Text, Priority: i.Priority, Change: true, Note: note})
					a.events = append(a.events, core.AsideEvent{Text: said}, core.AsideEvent{Idea: &ideas[0]})
					break
				}
			} else if problem == "" && idea {
				i := &core.Idea{ID: core.NewID(), ProjectID: p.ID, Text: "Export the notes as Markdown files, one per note, from the menu of a notebook.", Source: "chat", CreatedAt: time.Now().UTC()}
				s.ideas[i.ID] = i
				s.publish(core.TopicIdea, i)
				ideas = append(ideas, core.ChatIdea{ID: i.ID, Text: i.Text})
				a.events = append(a.events, core.AsideEvent{Text: said}, core.AsideEvent{Idea: &ideas[0]})
			}
			c.messages = append(c.messages, core.ChatMessage{Role: "assistant", Text: said, Ideas: ideas, Time: time.Now(), Error: problem, Agent: p.DefaultAgent, Commit: "4be1f0c2a97d"})
			c.answer = nil
			if problem != "" {
				a.events = append(a.events, core.AsideEvent{Error: problem})
			} else if ideas != nil {
				a.events = append(a.events, core.AsideEvent{Done: true})
			} else {
				a.events = append(a.events, core.AsideEvent{Text: said}, core.AsideEvent{Done: true})
			}
		}()
		follow(w, r, a)
	})
}

// chatAnswerL makes an answer out of the canned world: locked.
func (s *server) chatAnswerL(p *core.Project, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**%s**, answer %d in this chat.\n\n", p.Name, n)
	open := 0
	for _, x := range s.sess {
		if x.ProjectID == p.ID && x.State != core.SessionClosed {
			open++
			if open <= 4 {
				fmt.Fprintf(&b, "- %s: %s\n", x.Title, x.State)
			}
		}
	}
	questions := 0
	for _, q := range s.questions {
		if q.ProjectID == p.ID && !q.Answered {
			questions++
		}
	}
	fmt.Fprintf(&b, "\n%d sessions are open and %d questions wait for you. According to `docs/STATUS.md` the import works; what is missing is the export.", open, questions)
	return b.String()
}
