package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/model3d"
)

func glb(doc string) []byte {
	for len(doc)%4 != 0 {
		doc += " "
	}
	b := []byte("glTF")
	b = binary.LittleEndian.AppendUint32(b, 2)
	b = binary.LittleEndian.AppendUint32(b, uint32(20+len(doc)))
	b = binary.LittleEndian.AppendUint32(b, uint32(len(doc)))
	return append(append(b, "JSON"...), doc...)
}

const tankDoc = `{"meshes":[{"primitives":[{"attributes":{"POSITION":0},"indices":1}]}],"accessors":[{"count":9},{"count":36}],"materials":[{}],"images":[{},{}]}`

// sculptor is an image-to-3D service.
type sculptor struct {
	mu     sync.Mutex
	orders []model3d.Order
	file   []byte
	edits  []string
}

func (s *sculptor) Name() string              { return "Sculptor" }
func (s *sculptor) Credits(model3d.Order) int { return 45 }
func (s *sculptor) OAuth() model3d.OAuth      { return model3d.OAuth{} }
func (s *sculptor) Tools(context.Context, string) (json.RawMessage, error) {
	return json.RawMessage(`[{"name":"chisel"}]`), nil
}
func (s *sculptor) Start(_ context.Context, _, _ string, o model3d.Order) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orders = append(s.orders, o)
	return "t", "made from the front alone", nil
}
func (s *sculptor) Task(context.Context, string, string) (model3d.Progress, error) {
	return model3d.Progress{State: model3d.Done, Credits: 45, URL: "model", PreviewURL: "preview"}, nil
}
func (s *sculptor) StepCredits(string) int { return 20 }
func (s *sculptor) StartEdit(_ context.Context, _ string, file io.ReadSeeker, _ int64, steps []model3d.Step) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := io.ReadAll(file)
	s.edits = append(s.edits, fmt.Sprint(len(b), " ", len(steps)))
	return "t", err
}
func (s *sculptor) Motions(context.Context, string, string) ([]model3d.Motion, error) {
	return []model3d.Motion{{ID: "preset:biped:walk", Title: "Walk"}, {ID: "preset:biped:idle"}}, nil
}
func (s *sculptor) Fetch(_ context.Context, url string) (io.ReadCloser, error) {
	if url == "preview" {
		return io.NopCloser(strings.NewReader(jpgData)), nil
	}
	return io.NopCloser(bytes.NewReader(s.file)), nil
}

type memKV map[string][]byte

func (k memKV) KVGet(_ context.Context, _, key string) ([]byte, error) {
	if b, ok := k[key]; ok {
		return b, nil
	}
	return nil, core.ErrNotFound
}
func (k memKV) KVPut(_ context.Context, _, key string, v []byte) error { k[key] = v; return nil }
func (k memKV) KVDelete(_ context.Context, _, key string) error        { delete(k, key); return nil }
func (k memKV) KVList(context.Context, string) (map[string][]byte, error) {
	return k, nil
}

// account3D is logged in for good or not at all.
type account3D struct{ in bool }

func (k *account3D) Model3DLogin() ([]byte, error) {
	if !k.in {
		return nil, nil
	}
	return []byte(`{"access":"a","refresh":"r","expires":"2999-01-01T00:00:00Z"}`), nil
}
func (k *account3D) SetModel3DLogin([]byte) error { return errors.New("no") }
func (k *account3D) Model3DLimit() int            { return 0 }
func (k *account3D) SetModel3DLimit(int) error    { return errors.New("no") }

func TestMake3D(t *testing.T) {
	make3dPause = time.Millisecond
	s, key := &sculptor{file: glb(tankDoc)}, &account3D{}
	h := newHarnessWith(t, func(_ *harness, d *agentapi.Deps) {
		d.Models3D = &model3d.Service{Maker: s, Settings: key, KV: memKV{}, Poll: time.Millisecond}
	})
	views := filepath.Join(h.dir, ".visuals", "a", "views")
	os.MkdirAll(views, 0o755)
	for _, name := range []string{"front", "side", "back", "top"} {
		os.WriteFile(filepath.Join(views, name+".jpg"), []byte(jpgData+name), 0o644)
	}
	make3d := func(args ...string) (int, string, string) { return h.run(t, append([]string{"make3d"}, args...)...) }

	if code, out, errOut := make3d("--views", ".visuals/a", "--out", "assets/tank.glb"); code != wire.ExitUnavailable || out != "" || !strings.Contains(errOut, "nobody is logged in") || !strings.Contains(errOut, "in code") {
		t.Errorf("without a login: %d %s %s", code, out, errOut)
	}
	key.in = true
	// What arrives broken is not kept, and fetching it again is not a new order.
	good := s.file
	s.file = good[:len(good)-4]
	if code, _, errOut := make3d("--views", ".visuals/a", "--out", "assets/tank.glb"); code != wire.ExitUnavailable || !strings.Contains(errOut, "costs nothing more") {
		t.Errorf("cut off: %d %s", code, errOut)
	}
	if left, _ := os.ReadDir(filepath.Join(h.dir, "assets")); len(left) != 0 {
		t.Errorf("a broken model was kept: %v", left)
	}
	s.file = good
	code, out, errOut := make3d("--views", ".visuals/a", "--out", "assets/tank.glb")
	if code != 0 || out != "assets/tank.glb\n" || !strings.Contains(errOut, "45 credits: 12 triangles, 1 materials, 2 textures") || !strings.Contains(errOut, ".visuals/make3d/tank.jpg") || !strings.Contains(errOut, "front alone") {
		t.Fatalf("%d %q %s", code, out, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(h.dir, "assets/tank.glb")); !bytes.Equal(b, good) {
		t.Error("another file arrived")
	}
	if len(s.orders) != 1 {
		t.Fatalf("%d orders", len(s.orders))
	}
	var sides []string
	for _, p := range s.orders[0].Pictures {
		sides = append(sides, p.Side+string(p.Data[len(jpgData):]))
	}
	if got := strings.Join(sides, " "); got != "frontfront leftside backback" {
		t.Errorf("pictures: %s", got)
	}
	if code, _, _ := make3d("--views", ".visuals/a", "--out", "assets/tank.glb"); code != wire.ExitConflict {
		t.Errorf("over a file that is there: %d", code)
	}
	if code, _, errOut := make3d("--out", "b.glb", ".visuals/a/views/front.jpg"); code != 0 || len(s.orders) != 2 {
		t.Errorf("one picture: %d %s", code, errOut)
	}
	if code, out, _ := make3d("--tools"); code != 0 || !strings.Contains(out, "chisel") {
		t.Errorf("tools: %d %s", code, out)
	}
	for _, args := range [][]string{{"--out", "x.obj", "a.jpg"}, {"--out", "x.glb"}, {"--out", "x.glb", "--faces", "1", "a.jpg"}, {"--out", "x.glb", "--quality", "best", "a.jpg"}} {
		if code, _, _ := make3d(args...); code != wire.ExitUsage {
			t.Errorf("%v: %d", args, code)
		}
	}
}

// Galactus restarts while the model is ordered, made and fetched.
func TestMake3DThroughRestart(t *testing.T) {
	make3dPause = time.Millisecond
	calls, orders := map[string]int{}, 0
	var mu sync.Mutex
	l, err := net.Listen("unix", filepath.Join(shortDir(t), "s"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		what := r.Method + r.URL.Path + r.URL.RawQuery
		if r.Method == "POST" {
			io.Copy(io.Discard, r.Body)
			orders++
		}
		if calls[what]++; calls[what] <= 2 {
			panic(http.ErrAbortHandler)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/file") && r.URL.RawQuery == "":
			w.Write(glb(tankDoc))
		case r.Method == "POST":
			io.WriteString(w, `{"id":"m1","service":"Sculptor","state":"running","cents":40,"reused":true}`)
		default:
			io.WriteString(w, `{"id":"m1","service":"Sculptor","state":"done","cents":40}`)
		}
	})}
	go srv.Serve(l)
	defer srv.Close()
	h := newHarness(t)
	h.sock = l.Addr().String()
	os.WriteFile(filepath.Join(h.dir, "a.jpg"), []byte(jpgData), 0o644)
	code, _, errOut := h.run(t, "make3d", "--out", "a.glb", "a.jpg")
	if code != 0 || orders != 3 || !strings.Contains(errOut, "nothing is paid twice") {
		t.Errorf("%d, %d orders: %s", code, orders, errOut)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "a.glb")); err != nil {
		t.Error(err)
	}
	// With --again an order whose answer is lost is not repeated.
	mu.Lock()
	clear(calls)
	orders = 0
	mu.Unlock()
	if code, _, errOut := h.run(t, "make3d", "--again", "--out", "b.glb", "a.jpg"); code == 0 || orders != 1 || !strings.Contains(errOut, "WITHOUT --again") {
		t.Errorf("again: %d, %d orders: %s", code, orders, errOut)
	}
}

// shortDir is a directory whose path leaves room for a socket.
func shortDir(t *testing.T) string {
	d, err := os.MkdirTemp("", "g3")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}
