package api

import (
	"net/http"
	"slices"
	"strings"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/megakuul/galactus/internal/core"
)

const (
	troubleTag = "trouble-"
	// troubleSevere is the toldRecord.State of a core.Trouble told as Severe.
	troubleSevere = "severe"
)

func (s *Server) listTrouble(w http.ResponseWriter, _ *http.Request) {
	if s.deps.Trouble == nil {
		missing(w, "watching for trouble")
		return
	}
	writeJSON(w, http.StatusOK, s.deps.Trouble.Open())
}

// forTrouble tells once of each trouble, and again when it became worse. What
// was told is in p.news, which outlives a restart.
func (p *pusher) forTrouble(open []core.Trouble) []*pushPayload {
	var out []*pushPayload
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, t := range open {
		if rec, told := p.news[troubleTag+t.ID]; t.Quiet || told && (!t.Severe || rec.State == troubleSevere) {
			continue
		}
		n := &pushPayload{Title: t.Title, Body: truncate(t.Text, maxPushBody), URL: t.URL, Tag: troubleTag + t.ID, Kind: "deployment", urgency: webpush.UrgencyNormal}
		if t.Severe {
			n.state, n.urgency = troubleSevere, webpush.UrgencyHigh
		}
		out = append(out, n)
	}
	return out
}

// troubleSettled returns the tags of the notices about what is over.
func (p *pusher) troubleSettled(open []core.Trouble) []string {
	var tags []string
	p.mu.Lock()
	defer p.mu.Unlock()
	for tag := range p.news {
		id, ok := strings.CutPrefix(tag, troubleTag)
		if ok && !slices.ContainsFunc(open, func(t core.Trouble) bool { return t.ID == id }) {
			tags = append(tags, tag)
		}
	}
	return tags
}
