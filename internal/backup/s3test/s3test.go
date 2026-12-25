// Package s3test is a stand-in for S3 with as much of it as restic uses, for
// tests of what happens when the access keys may not do everything.
package s3test

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type object struct {
	data []byte
	at   time.Time
}

// Server holds one bucket, "bucket". Any key opens it.
type Server struct {
	URL string // for restic: s3:http://127.0.0.1:1234/bucket

	mu       sync.Mutex
	objects  map[string]object
	noDelete bool
}

func New(t testing.TB) *Server {
	s := &Server{objects: map[string]object{}}
	h := httptest.NewServer(s)
	t.Cleanup(h.Close)
	s.URL = "s3:" + h.URL + "/bucket"
	return s
}

// Env are the variables restic needs with it.
var Env = [][2]string{{"AWS_ACCESS_KEY_ID", "test-access-key"}, {"AWS_SECRET_ACCESS_KEY", "test-secret-key"}, {"AWS_DEFAULT_REGION", "us-east-1"}}

// ForbidDelete takes the right to delete from the keys, or gives it back.
func (s *Server) ForbidDelete(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noDelete = on
}

// Keys lists the objects whose key begins with prefix.
func (s *Server) Keys(prefix string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for k := range s.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func fail(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", code, message)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key, ok := strings.CutPrefix(r.URL.Path, "/bucket")
	key = strings.TrimPrefix(key, "/")
	if !ok {
		fail(w, http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err == nil && strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		body, err = unchunk(body)
	}
	if err != nil {
		fail(w, http.StatusBadRequest, "IncompleteBody", err.Error())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	o, found := s.objects[key]
	switch {
	case key == "" && r.Method == http.MethodHead:
	case key == "" && r.Method == http.MethodGet && r.URL.Query().Has("location"):
		io.WriteString(w, `<LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></LocationConstraint>`)
	case key == "" && r.Method == http.MethodGet:
		s.list(w, r.URL.Query().Get("prefix"), r.URL.Query().Get("delimiter"))
	case r.Method == http.MethodPut:
		s.objects[key] = object{body, time.Now()}
		w.Header().Set("ETag", `"0"`)
	case r.Method == http.MethodDelete && s.noDelete:
		fail(w, http.StatusForbidden, "AccessDenied", "User: arn:aws:iam::1:user/test is not authorized to perform: s3:DeleteObject")
	case r.Method == http.MethodDelete:
		delete(s.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case !found:
		fail(w, http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
	case r.Method == http.MethodGet, r.Method == http.MethodHead:
		w.Header().Set("ETag", `"0"`)
		http.ServeContent(w, r, "", o.at, bytes.NewReader(o.data))
	default:
		fail(w, http.StatusNotImplemented, "NotImplemented", r.Method)
	}
}

func (s *Server) list(w http.ResponseWriter, prefix, delimiter string) {
	type content struct {
		Key          string
		LastModified string
		ETag         string
		Size         int
	}
	type common struct{ Prefix string }
	out := struct {
		XMLName        xml.Name `xml:"ListBucketResult"`
		Name           string
		Prefix         string
		IsTruncated    bool
		Contents       []content
		CommonPrefixes []common
	}{Name: "bucket", Prefix: prefix}
	seen := map[string]bool{}
	for k, o := range s.objects {
		rest, ok := strings.CutPrefix(k, prefix)
		if !ok {
			continue
		}
		if dir, _, deeper := strings.Cut(rest, delimiter); delimiter != "" && deeper {
			if p := prefix + dir + delimiter; !seen[p] {
				seen[p] = true
				out.CommonPrefixes = append(out.CommonPrefixes, common{p})
			}
			continue
		}
		out.Contents = append(out.Contents, content{k, o.at.UTC().Format("2006-01-02T15:04:05.000Z"), `"0"`, len(o.data)})
	}
	slices.SortFunc(out.Contents, func(a, b content) int { return strings.Compare(a.Key, b.Key) })
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(out)
}

// unchunk undoes the signed chunks S3 clients send a body in without TLS:
// "<size in hex>;chunk-signature=...\r\n<data>\r\n", the last one empty.
func unchunk(b []byte) ([]byte, error) {
	r := bufio.NewReader(bytes.NewReader(b))
	var out []byte
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		size, _, _ := strings.Cut(strings.TrimSpace(line), ";")
		n, err := strconv.ParseInt(size, 16, 32)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return out, nil
		}
		part := make([]byte, n)
		if _, err := io.ReadFull(r, part); err != nil {
			return nil, err
		}
		out = append(out, part...)
		if _, err := r.Discard(2); err != nil {
			return nil, err
		}
	}
}
