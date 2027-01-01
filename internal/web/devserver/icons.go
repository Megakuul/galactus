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
	"galactus":   {contentType: "image/svg+xml", version: "5eed0001", data: []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="7" fill="#5fb4e0"/><path fill="#24395f" d="M3 32Q5 27 16 26Q27 27 29 32Z"/><path fill="#b17a50" d="M3.4 14.5a2.9 3.9 0 1 1 5.8 0a2.9 3.9 0 1 1-5.8 0ZM22.8 14.5a2.9 3.9 0 1 1 5.8 0a2.9 3.9 0 1 1-5.8 0Z"/><path fill="#bd865a" d="M6.6 12Q6.6 3.5 16 3.5T25.4 12Q25.6 28.6 16 28.6T6.6 12Z"/><path fill="#3a3536" d="M6.3 13Q4.9 2 16 2T25.7 13Q24.9 8.2 22.6 7.6Q16 6.2 9.4 7.6Q7.1 8.2 6.3 13Z"/><path fill="#3a3536" d="M9.2 12.1Q11.6 9.9 14.3 11.5V12.9Q11.6 11.8 9.2 13.4ZM22.8 12.1Q20.4 9.9 17.7 11.5V12.9Q20.4 11.8 22.8 13.4Z"/><circle cx="12" cy="14.9" r="1.5" fill="#2b1810"/><circle cx="20" cy="14.9" r="1.5" fill="#2b1810"/><path fill="#fff" stroke="#7b2f2c" stroke-width=".8" stroke-linejoin="round" d="M11.2 20.4Q16 21.6 20.8 20.4Q20 24.8 16 24.8T11.2 20.4Z"/></svg>`)},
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
