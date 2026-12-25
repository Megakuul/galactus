package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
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
}

func (s *sculptor) Name() string            { return "Sculptor" }
func (s *sculptor) Cents(model3d.Order) int { return 40 }
func (s *sculptor) Start(_ context.Context, _ string, o model3d.Order) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orders = append(s.orders, o)
	return "t", nil
}
func (s *sculptor) Task(context.Context, string, string) (model3d.Progress, error) {
	return model3d.Progress{State: model3d.Done, Cents: 40, URL: "model", PreviewURL: "preview"}, nil
}
func (s *sculptor) Balance(context.Context, string) (int, error) { return 0, nil }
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

type key3D struct{ key string }

func (k *key3D) Model3DKey() (string, error)    { return k.key, nil }
func (k *key3D) SetModel3DKey(string) error     { return errors.New("no") }
func (k *key3D) Model3DLimitCents() int         { return 0 }
func (k *key3D) SetModel3DLimitCents(int) error { return errors.New("no") }

func TestMake3D(t *testing.T) {
	s, key := &sculptor{file: glb(tankDoc)}, &key3D{}
	h := newHarnessWith(t, func(_ *harness, d *agentapi.Deps) {
		d.Models3D = &model3d.Service{Maker: s, Settings: key, KV: memKV{}, Poll: time.Millisecond}
	})
	views := filepath.Join(h.dir, ".visuals", "a", "views")
	os.MkdirAll(views, 0o755)
	for _, name := range []string{"front", "side", "back", "top"} {
		os.WriteFile(filepath.Join(views, name+".jpg"), []byte(jpgData+name), 0o644)
	}
	make3d := func(args ...string) (int, string, string) { return h.run(t, append([]string{"make3d"}, args...)...) }

	if code, out, errOut := make3d("--views", ".visuals/a", "--out", "assets/tank.glb"); code != wire.ExitUnavailable || out != "" || !strings.Contains(errOut, "no key") || !strings.Contains(errOut, "in code") {
		t.Errorf("without a key: %d %s %s", code, out, errOut)
	}
	key.key = "k"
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
	if code != 0 || out != "assets/tank.glb\n" || !strings.Contains(errOut, "0.40 USD: 12 triangles, 1 materials, 2 textures") || !strings.Contains(errOut, ".visuals/make3d/tank.jpg") {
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
	for _, args := range [][]string{{"--out", "x.obj", "a.jpg"}, {"--out", "x.glb"}, {"--out", "x.glb", "--faces", "1", "a.jpg"}, {"--out", "x.glb", "--quality", "best", "a.jpg"}} {
		if code, _, _ := make3d(args...); code != wire.ExitUsage {
			t.Errorf("%v: %d", args, code)
		}
	}
}
