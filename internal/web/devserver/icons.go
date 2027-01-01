package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Project icons (docs/API.md, Revision 5). The real server finds them in the
// project's repository; here two of the seeded projects have one, an SVG and
// a PNG, and the others have none, so the UI shows both the image and its
// fallback.

type fakeIcon struct {
	data        []byte
	contentType string
	version     string
}

var seededIcons = map[string]fakeIcon{
	"galactus": {contentType: "image/svg+xml", version: "5eed0001", data: []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64">` +
		`<defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#7c6bff"/><stop offset="1" stop-color="#ff5fa2"/></linearGradient></defs>` +
		`<rect width="64" height="64" rx="14" fill="#0b0a1c"/>` +
		`<circle cx="32" cy="32" r="18" fill="none" stroke="url(#g)" stroke-width="5"/>` +
		`<rect x="29.5" y="20" width="5" height="24" rx="2.5" fill="url(#g)"/>` +
		`<circle cx="47.5" cy="22.5" r="4.5" fill="#fff"/></svg>`)},
	"pathtracer": {contentType: "image/png", version: "5eed0002", data: fakeSphereIcon()},
}

// fakeSphereIcon renders a lit sphere over a dark tile, as a ray tracer's
// repository might have for a favicon.
func fakeSphereIcon() []byte {
	const n = 96
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			c := color.RGBA{16, 20, 30, 255}
			dx, dy := float64(x)-n/2, float64(y)-n/2
			if d2 := dx*dx + dy*dy; d2 < 36*36 {
				// Lambert shading with the light up and to the left.
				z2 := 36*36 - d2
				lit := (-0.5*dx - 0.6*dy) / 36
				if z2 > 0 {
					lit += 0.62 * (z2 / (36 * 36))
				}
				lit = max(0.08, min(1, lit))
				c = color.RGBA{uint8(40 + 200*lit), uint8(90 + 150*lit), uint8(60 + 60*lit), 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	return buf.Bytes()
}

// projectView is a project with the version of its icon ("" for none).
type projectView struct {
	*core.Project
	Icon string `json:"icon"`
}

func withIcon(p *core.Project) projectView {
	return projectView{Project: p, Icon: seededIcons[p.ID].version}
}

func (s *server) iconRoutes(raw rawFunc) {
	raw("GET /projects/{id}/icon", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(s.opt.latency)
		// As on the real server an <img src> to this URL must not work.
		if d := r.Header.Get("Sec-Fetch-Dest"); d != "" && d != "empty" {
			fail(w, http.StatusForbidden, "load the icon with fetch()")
			return
		}
		id := r.PathValue("id")
		s.mu.Lock()
		known := s.projects[id] != nil
		s.mu.Unlock()
		ic, ok := seededIcons[id]
		if !known || !ok {
			writeErr(w, notFound("project icon"))
			return
		}
		h := w.Header()
		etag := `"` + ic.version + `"`
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "private, max-age=300")
		h.Set("ETag", etag)
		if strings.Contains(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		h.Set("Content-Type", ic.contentType)
		h.Set("Content-Disposition", "inline")
		w.Write(ic.data)
	})
}
