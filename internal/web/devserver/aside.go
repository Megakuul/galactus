package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// asideRoutes play a side conversation: a streamed, canned answer that
// counts its follow-ups, so the window can be tried without an agent.
func (s *server) asideRoutes(raw rawFunc) {
	raw("POST /sessions/{id}/asides", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Text  string   `json:"text"`
			Aside string   `json:"aside"`
			Files []string `json:"files"`
		}
		if err := decode(r, &in); err != nil || strings.TrimSpace(in.Text) == "" {
			fail(w, http.StatusBadRequest, "text is required")
			return
		}
		s.mu.Lock()
		if in.Aside == "" {
			s.asideSeq++
			in.Aside = fmt.Sprintf("aside-%d", s.asideSeq)
			if s.asides == nil {
				s.asides = map[string]int{}
			}
		} else if _, ok := s.asides[in.Aside]; !ok {
			s.mu.Unlock()
			fail(w, http.StatusNotFound, "side question: not found (its window was closed)")
			return
		}
		files, err := s.takeFilesL("aside:"+in.Aside+"/", in.Files)
		if err != nil {
			s.mu.Unlock()
			writeErr(w, err)
			return
		}
		s.asides[in.Aside]++
		n := s.asides[in.Aside]
		s.mu.Unlock()

		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store, no-transform")
		enc := json.NewEncoder(w)
		rc := http.NewResponseController(w)
		send := func(e core.AsideEvent) bool {
			if enc.Encode(e) != nil || rc.Flush() != nil {
				return false
			}
			select {
			case <-r.Context().Done():
				return false
			case <-time.After(60 * time.Millisecond):
				return true
			}
		}
		answer := fmt.Sprintf("**Answer %d in this window.** You asked: *%s*\n\nRight now the agent is running the tests on a node. The last change was in `internal/api/auth.go`, where the session cookie is set. Nothing here was sent to the session.", n, in.Text)
		if len(files) > 0 {
			answer += fmt.Sprintf(" You attached %s.", files[0].Name)
		}
		if !send(core.AsideEvent{Aside: in.Aside}) || !send(core.AsideEvent{Step: "Read internal/api/auth.go"}) {
			return
		}
		for _, word := range strings.SplitAfter(answer, " ") {
			if !send(core.AsideEvent{Delta: word}) {
				return
			}
		}
		send(core.AsideEvent{Text: answer})
		send(core.AsideEvent{Done: true})
	})
	raw("DELETE /sessions/{id}/asides/{aside}", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		id := r.PathValue("aside")
		delete(s.asides, id)
		for ref := range s.files {
			if strings.HasPrefix(ref, "aside:"+id+"/") {
				delete(s.files, ref)
			}
		}
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, empty{})
	})
}
