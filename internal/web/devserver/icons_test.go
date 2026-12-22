package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestProjectIcons: two seeded projects have an icon and say so in `icon`,
// the others do not; the route serves the image the way the real server
// does (fetch only, fixed type, its own policy, revalidation).
func TestProjectIcons(t *testing.T) {
	h := demo(t)
	var all []struct {
		ID   string `json:"id"`
		Icon string `json:"icon"`
	}
	h.want(200, "GET", "/projects", nil, &all)
	with, without := 0, 0
	for _, p := range all {
		get := func(hdr ...string) (*http.Response, string) {
			req, _ := http.NewRequest("GET", h.srv.URL+apiPrefix+"/projects/"+p.ID+"/icon?v="+p.Icon, nil)
			for i := 0; i+1 < len(hdr); i += 2 {
				req.Header.Set(hdr[i], hdr[i+1])
			}
			res, err := h.c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			b, _ := io.ReadAll(res.Body)
			return res, string(b)
		}
		res, body := get()
		if p.Icon == "" {
			without++
			if res.StatusCode != 404 {
				t.Errorf("%s has no icon but the route answers %d", p.ID, res.StatusCode)
			}
			continue
		}
		with++
		ct := res.Header.Get("Content-Type")
		if res.StatusCode != 200 || (ct != "image/svg+xml" && ct != "image/png") || (ct == "image/png") != strings.HasPrefix(body, "\x89PNG") ||
			res.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") ||
			res.Header.Get("ETag") != `"`+p.Icon+`"` || res.Header.Get("Cache-Control") != "private, max-age=300" {
			t.Errorf("%s: %d %q %v", p.ID, res.StatusCode, ct, res.Header)
		}
		if res, body := get("If-None-Match", `"`+p.Icon+`"`); res.StatusCode != 304 || body != "" {
			t.Errorf("%s: revalidation answered %d", p.ID, res.StatusCode)
		}
		if res, _ := get("Sec-Fetch-Dest", "image"); res.StatusCode != 403 {
			t.Errorf("%s: an <img> got %d", p.ID, res.StatusCode)
		}
		var one struct {
			Icon string `json:"icon"`
		}
		h.want(200, "GET", "/projects/"+p.ID, nil, &one)
		if one.Icon != p.Icon {
			t.Errorf("%s: icon %q in the list, %q alone", p.ID, p.Icon, one.Icon)
		}
	}
	if with < 2 || without < 2 {
		t.Errorf("%d projects with an icon and %d without; the demo needs both", with, without)
	}
	h.want(404, "GET", "/projects/nope/icon", nil, nil)
}
