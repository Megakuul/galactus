package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"strconv"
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
	size int64 // of an upload that is still on its way
}

func (f demoFile) upload(id string) obj {
	return obj{"id": id, "name": f.name, "size": max(f.size, int64(len(f.data))), "offset": len(f.data)}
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
			s.files[id] = demoFile{name: name, data: data}
			return obj{"id": id, "name": name, "size": len(data)}, nil
		})
	})
	api("DELETE /attachments/{id}", func(r *http.Request) (any, error) {
		if id := r.PathValue("id"); !strings.Contains(id, ":") {
			delete(s.files, id)
		}
		return empty{}, nil
	})
	api("POST /attachments/uploads", func(r *http.Request) (any, error) {
		var in struct {
			Name string
			Size int64
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			return nil, invalid("%v", err)
		}
		if err := validFileName(in.Name); err != nil {
			return nil, err
		}
		if in.Size > attachMax {
			return nil, invalid("%s is too large: an attached file can have at most %d MiB", in.Name, attachMax>>20)
		}
		id := core.NewID()
		s.files[id] = demoFile{name: in.Name, size: in.Size}
		return s.files[id].upload(id), nil
	})
	api("GET /attachments/uploads/{id}", func(r *http.Request) (any, error) {
		f, ok := s.files[r.PathValue("id")]
		if !ok {
			return nil, notFound("upload")
		}
		return f.upload(r.PathValue("id")), nil
	})
	raw("PUT /attachments/uploads/{id}", func(w http.ResponseWriter, r *http.Request) {
		// What arrived before the connection broke counts, as in the real server.
		data, rerr := io.ReadAll(http.MaxBytesReader(w, r.Body, uploadMax))
		id := r.PathValue("id")
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		s.mu.Lock()
		f, ok := s.files[id]
		right := ok && offset == len(f.data)
		if right {
			f.data = append(f.data, data...)
			s.files[id] = f
		}
		s.mu.Unlock()
		switch {
		case !ok:
			writeErr(w, notFound("upload"))
		case !right:
			at := f.upload(id)
			at["error"] = "the upload goes on somewhere else"
			writeJSON(w, http.StatusConflict, at)
		case rerr != nil:
			fail(w, http.StatusRequestTimeout, "the connection was interrupted")
		default:
			writeJSON(w, http.StatusOK, f.upload(id))
		}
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
	raw("GET /approvals/{id}/images/{name}", func(w http.ResponseWriter, r *http.Request) {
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
		s.files["question:"+q.ID+"/"+name] = demoFile{name: name, data: b.Bytes()}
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
		s.files[prefix+name] = demoFile{name: name, data: f.data}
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
