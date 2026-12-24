package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// ProjectIcon is the image a project is shown with, as Deps.ProjectIcon
// returns it. ETag is a quoted entity tag that changes with the content.
type ProjectIcon struct {
	Data        []byte
	ContentType string
	ETag        string
}

// iconTypes are the content types an icon may be served as. None of them is
// ever executed by a browser that is told not to sniff.
var iconTypes = map[string]bool{
	"image/svg+xml": true, "image/png": true, "image/x-icon": true,
	"image/jpeg": true, "image/webp": true, "image/gif": true,
}

// iconCSP makes the response inert even when it is opened as a document,
// which checkAPIRequest already refuses: nothing loads, nothing runs. Inline
// styles are what an SVG is drawn with.
const iconCSP = "default-src 'none'; style-src 'unsafe-inline'; sandbox"

// iconListBudget bounds how long a response waits for the icons of its
// projects. One that is not known by then is sent as "none"; the search goes
// on, and the live stream carries the project again when it is done.
const iconListBudget = 2 * time.Second

// projectView is a project as the API sends it: the stored project and what
// is derived from its repository.
type projectView struct {
	core.Project
	// Icon is the version of the project's icon (GET /projects/{id}/icon),
	// empty when it has none.
	Icon string `json:"icon"`
}

func (s *Server) iconVersion(ctx context.Context, p core.Project) string {
	if s.deps.ProjectIcon == nil || p.Archived {
		return ""
	}
	ic, err := s.deps.ProjectIcon(ctx, p.ID)
	if err != nil || !iconTypes[ic.ContentType] {
		return ""
	}
	return strings.Trim(ic.ETag, `"`)
}

func (s *Server) withIcon(ctx context.Context, p core.Project) projectView {
	ctx, cancel := context.WithTimeout(ctx, iconListBudget)
	defer cancel()
	return projectView{Project: p, Icon: s.iconVersion(ctx, p)}
}

// iconEventBudget is how long the live stream waits for an icon. The search
// goes on after that, and the projects service publishes the project again
// when it has found one.
const iconEventBudget = 250 * time.Millisecond

// iconEvent adds the icon to a project on its way to the live stream. When
// it is not known in time the event goes without the field, and the client
// keeps the value it has.
func (s *Server) iconEvent(ctx context.Context, payload any) any {
	p, ok := payload.(core.Project)
	if !ok || s.deps.ProjectIcon == nil {
		return payload
	}
	ctx, cancel := context.WithTimeout(ctx, iconEventBudget)
	defer cancel()
	icon := s.iconVersion(ctx, p)
	if icon == "" && ctx.Err() != nil {
		return payload
	}
	return projectView{Project: p, Icon: icon}
}

// withIcons decorates a list. Icons are cached by the projects service, so
// this is a map lookup per project except right after a start or a fetch;
// then a few are looked up at a time.
func (s *Server) withIcons(ctx context.Context, ps []core.Project) []projectView {
	ctx, cancel := context.WithTimeout(ctx, iconListBudget)
	defer cancel()
	out := make([]projectView, len(ps))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, p := range ps {
		out[i].Project = p
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			out[i].Icon = s.iconVersion(ctx, p)
		}()
	}
	wg.Wait()
	return out
}

// projectIcon serves the image found in the project's repository. The
// repository is written by agents and by whoever contributes to it, and the
// response comes from the console's own origin, so it is treated like the
// node's screenshot and more: the type is one of iconTypes and was decided
// from the content by the projects service (which also refuses SVG that
// carries script or refers to anything outside itself), browsers are told
// not to second-guess it, and the response has a policy of its own under
// which it could do nothing even as a document. The UI must fetch() it and
// show it from a blob: URL; an <img> pointing here is refused by
// checkAPIRequest like every other API path.
//
// Unlike the rest of the API the response may be cached, privately: it is
// asked for on every screen that names a project.
func (s *Server) projectIcon(w http.ResponseWriter, r *http.Request) {
	if s.deps.ProjectIcon == nil {
		missing(w, "project icons")
		return
	}
	ic, err := s.deps.ProjectIcon(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if !iconTypes[ic.ContentType] || len(ic.Data) == 0 {
		httpError(w, http.StatusNotFound, "the project has no icon")
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", iconCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, max-age=300")
	if ic.ETag != "" {
		h.Set("ETag", ic.ETag)
		if etagMatches(r.Header.Get("If-None-Match"), ic.ETag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	h.Set("Content-Type", ic.ContentType)
	h.Set("Content-Disposition", "inline")
	h.Set("Content-Length", strconv.Itoa(len(ic.Data)))
	_, _ = w.Write(ic.Data)
}

// etagMatches implements If-None-Match for a GET: a list of entity tags
// compared weakly, or "*".
func etagMatches(header, etag string) bool {
	for _, t := range strings.Split(header, ",") {
		t = strings.TrimSpace(t)
		if t == "*" || (t != "" && strings.TrimPrefix(t, "W/") == etag) {
			return true
		}
	}
	return false
}
