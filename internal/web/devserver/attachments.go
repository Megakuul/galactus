package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// demoFile is an attached file, kept in memory. server.files has them by
// what a request names them with: the ID of an upload, "idea:<idea>/<name>",
// or "chat:<user>/<project>/<name>".
type demoFile struct {
	name string
	data []byte
}

func (s *server) attachmentRoutes(api func(string, func(*http.Request) (any, error)), raw rawFunc) {
	raw("POST /attachments", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(s.opt.latency)
		name := r.URL.Query().Get("name")
		if err := validFileName(name); err != nil {
			writeErr(w, err)
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, uploadMax))
		if err != nil {
			fail(w, http.StatusRequestEntityTooLarge, "the file is too large")
			return
		}
		s.respond(w, r, func(*http.Request) (any, error) {
			id := core.NewID()
			s.files[id] = demoFile{name, data}
			return obj{"id": id, "name": name, "size": len(data)}, nil
		})
	})
	api("DELETE /attachments/{id}", func(r *http.Request) (any, error) {
		if id := r.PathValue("id"); !strings.Contains(id, ":") {
			delete(s.files, id)
		}
		return empty{}, nil
	})
	send := func(w http.ResponseWriter, key string) {
		s.mu.Lock()
		f, ok := s.files[key]
		s.mu.Unlock()
		if !ok {
			writeErr(w, notFound("attached file"))
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment")
		_, _ = w.Write(f.data)
	}
	raw("GET /ideas/{id}/files/{name}", func(w http.ResponseWriter, r *http.Request) {
		send(w, "idea:"+r.PathValue("id")+"/"+r.PathValue("name"))
	})
	raw("GET /questions/{id}/images/{name}", func(w http.ResponseWriter, r *http.Request) {
		send(w, "question:"+r.PathValue("id")+"/"+r.PathValue("name"))
	})
	raw("GET /projects/{id}/chat/files/{name}", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		user := s.userL(r).ID
		s.mu.Unlock()
		send(w, "chat:"+user+"/"+r.PathValue("id")+"/"+r.PathValue("name"))
	})
}

// demoPictures gives a demo question three pictures to choose from.
func (s *server) demoPictures(q *core.Question) {
	for i, c := range []color.RGBA{{0xc9, 0x8b, 0x4a, 0xff}, {0x8f, 0xa9, 0xc4, 0xff}, {0x5b, 0x6b, 0x4a, 0xff}} {
		img := image.NewRGBA(image.Rect(0, 0, 640, 360))
		for y := range 360 {
			for x := range 640 {
				p := c // a sky that gets lighter towards a hilly horizon
				if hill := 220 + (x*(i+1)/5)%60; y < hill {
					p = color.RGBA{c.R/2 + uint8(y/3), c.G/2 + uint8(y/3), c.B/2 + uint8(y/3), 0xff}
				}
				img.SetRGBA(x, y, p)
			}
		}
		var b bytes.Buffer
		_ = png.Encode(&b, img) // a buffer takes everything
		name := fmt.Sprintf("%d.png", i+1)
		s.files["question:"+q.ID+"/"+name] = demoFile{name, b.Bytes()}
		q.Images = append(q.Images, core.Attachment{Name: name, Size: int64(b.Len())})
	}
}

// takeFilesL copies the files a request names to below prefix: locked.
func (s *server) takeFilesL(prefix string, refs []string) ([]core.Attachment, error) {
	var out []core.Attachment
	for _, ref := range refs {
		f, ok := s.files[ref]
		if !ok || strings.HasPrefix(ref, "chat:") || strings.HasPrefix(ref, "aside:") {
			return nil, invalid("an attached file is no longer there; attach it again")
		}
		name := f.name
		for {
			if _, taken := s.files[prefix+name]; !taken {
				break
			}
			name = "1-" + name
		}
		s.files[prefix+name] = demoFile{name, f.data}
		out = append(out, core.Attachment{Name: name, Size: int64(len(f.data))})
	}
	return out, nil
}

// mentionL is the first message of a session with files: locked.
func (s *server) mentionL(prompt string, refs []string) (string, error) {
	var paths []string
	for _, ref := range refs {
		f, ok := s.files[ref]
		if !ok {
			return "", invalid("an attached file is no longer there; attach it again")
		}
		paths = append(paths, uploadPath("new", f.name))
	}
	if len(paths) > 0 {
		prompt = strings.TrimSpace(prompt + "\n\nAttached files: " + strings.Join(paths, ", "))
	}
	return prompt, nil
}
