package model3d

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

type memKV struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (k *memKV) KVGet(_ context.Context, _, key string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if b, ok := k.m[key]; ok {
		return b, nil
	}
	return nil, core.ErrNotFound
}
func (k *memKV) KVPut(_ context.Context, _, key string, v []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.m == nil {
		k.m = map[string][]byte{}
	}
	k.m[key] = v
	return nil
}
func (k *memKV) KVDelete(_ context.Context, _, key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.m, key)
	return nil
}
func (k *memKV) KVList(context.Context, string) (map[string][]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return maps.Clone(k.m), nil
}

type memSettings struct {
	key   string
	limit int
}

func (s *memSettings) Model3DKey() (string, error)      { return s.key, nil }
func (s *memSettings) SetModel3DKey(k string) error     { s.key = k; return nil }
func (s *memSettings) Model3DLimitCents() int           { return s.limit }
func (s *memSettings) SetModel3DLimitCents(n int) error { s.limit = n; return nil }

// tripo is a stand-in for the service, after its documentation.
type tripo struct {
	*httptest.Server
	mu     sync.Mutex
	orders []string // path and body
	down   int      // answers 503 this many times
	cut    bool     // takes the next order without answering
	refuse string   // answers orders with this body and 400
	status string
}

func newTripo(t *testing.T) *tripo {
	f := &tripo{status: "success"}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/out/") {
			if r.Header.Get("Authorization") != "" {
				t.Error("the key went along with a download")
			}
			io.WriteString(w, "file "+r.URL.Path)
			return
		}
		if r.Header.Get("Authorization") != "Bearer good" {
			w.WriteHeader(401)
			io.WriteString(w, `{"code":1002,"message":"Authentication failed"}`)
			return
		}
		if f.down > 0 {
			f.down--
			w.WriteHeader(503)
			return
		}
		switch {
		case r.URL.Path == "/account/balance":
			io.WriteString(w, `{"code":0,"data":{"balance":460.5,"frozen":0}}`)
		case r.URL.Path == "/files":
			_, fh, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				return
			}
			io.WriteString(w, `{"code":0,"data":{"file_token":"tok-`+fh.Filename+`"}}`)
		case strings.HasPrefix(r.URL.Path, "/generation/"):
			b, _ := io.ReadAll(r.Body)
			if f.refuse != "" {
				w.WriteHeader(400)
				io.WriteString(w, f.refuse)
				return
			}
			f.orders = append(f.orders, r.URL.Path+" "+string(b))
			if f.cut {
				f.cut = false
				panic(http.ErrAbortHandler)
			}
			io.WriteString(w, `{"code":0,"data":{"task_id":"t1","status":"queued"}}`)
		case r.URL.Path == "/tasks/t1":
			io.WriteString(w, `{"code":0,"data":{"status":"`+f.status+`","progress":50,"credits_consumed":38.5,"output":{"model_url":"`+f.URL+`/out/m.glb","rendered_image_url":"`+f.URL+`/out/m.webp"}}}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func newService(t *testing.T) (*Service, *tripo, *memSettings) {
	f := newTripo(t)
	set := &memSettings{key: "good"}
	return &Service{Maker: Tripo{Base: f.URL, Retry: time.Millisecond}, Settings: set, KV: &memKV{}, Poll: time.Millisecond}, f, set
}

func order(sides ...string) Order {
	o := Order{Quality: "standard", Faces: 50000}
	for _, s := range sides {
		o.Pictures = append(o.Pictures, Picture{Side: s, Data: []byte("picture " + s), Ext: ".jpg"})
	}
	return o
}

func TestModel(t *testing.T) {
	ctx := t.Context()
	s, f, _ := newService(t)
	f.down = 2 // got over without anybody noticing
	m, err := s.Start(ctx, "p", "s", order("front", "left", "back"), false)
	if err != nil || m.State != Running || m.Cents != 40 {
		t.Fatalf("%+v %v", m, err)
	}
	path, body, _ := strings.Cut(f.orders[0], " ")
	var got map[string]any
	if json.Unmarshal([]byte(body), &got); path != "/generation/multiview-to-model" || got["face_limit"] != 50000.0 || got["pbr"] != true ||
		!strings.Contains(body, `"inputs":[{"front":"tok-front.jpg"},{"left":"tok-left.jpg"},{"back":"tok-back.jpg"}]`) {
		t.Errorf("order: %s %s", path, body)
	}
	f.down = 1
	if m, err = s.Wait(ctx, "p", m.ID, time.Second); err != nil || m.State != Done || m.Cents != 39 {
		t.Fatalf("%+v %v", m, err)
	}
	for preview, want := range map[bool]string{false: "file /out/m.glb", true: "file /out/m.webp"} {
		rc, err := s.Open(ctx, "p", m.ID, preview)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := io.ReadAll(rc); string(b) != want {
			t.Errorf("file: %s", b)
		}
		rc.Close()
	}
	if _, err := s.Wait(ctx, "other", m.ID, 0); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("another project sees the model: %v", err)
	}

	// The same order, also after a restart, is not paid for again.
	s = &Service{Maker: s.Maker, Settings: s.Settings, KV: s.KV, Poll: s.Poll}
	if again, err := s.Start(ctx, "p", "s2", order("front", "left", "back"), false); err != nil || !again.Reused || again.ID != m.ID || len(f.orders) != 1 {
		t.Errorf("%+v %v, %d orders", again, err, len(f.orders))
	}
	if again, err := s.Start(ctx, "p", "s2", order("front", "left", "back"), true); err != nil || again.Reused || len(f.orders) != 2 {
		t.Errorf("again: %+v %v", again, err)
	}
	// One picture goes the other way.
	if _, err := s.Start(ctx, "p", "s", order("front"), false); err != nil || !strings.HasPrefix(f.orders[2], `/generation/image-to-model `) || !strings.Contains(f.orders[2], `"input":"tok-front.jpg"`) {
		t.Errorf("one picture: %v %s", err, f.orders)
	}
	st, err := s.Status(ctx)
	if err != nil || st.SpentCents != 39+40+40 || *st.BalanceCents != 460 || st.LimitCents != DefaultLimitCents {
		t.Errorf("%+v %v", st, err)
	}
}

func TestModelLimit(t *testing.T) {
	ctx := t.Context()
	s, f, set := newService(t)
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	set.limit = 80
	for _, side := range []string{"a", "b", "c"} {
		o := order("front")
		o.Pictures[0].Data = []byte(side)
		_, err := s.Start(ctx, "p", "s", o, false)
		if side == "c" != errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", side, err)
		}
	}
	if len(f.orders) != 2 {
		t.Errorf("%d orders", len(f.orders))
	}
	now = now.AddDate(0, 0, 3)
	if _, err := s.Start(ctx, "p", "s", order("front"), false); err != nil {
		t.Errorf("in the next month: %v", err)
	}
	set.key = ""
	if _, err := s.Start(ctx, "p", "s", order("front", "back"), false); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "no key") {
		t.Errorf("without a key: %v", err)
	}
}

func TestModelFailures(t *testing.T) {
	ctx := t.Context()
	s, f, _ := newService(t)
	f.refuse = `{"code":2010,"status":"error","message":"Insufficient balance"}`
	if _, err := s.Start(ctx, "p", "s", order("front"), false); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "credit is used up") {
		t.Errorf("no credit: %v", err)
	}
	f.refuse = ""
	if st, _ := s.Status(ctx); st.SpentCents != 0 {
		t.Errorf("a refused order counts %d", st.SpentCents)
	}
	// An order whose answer is lost may have cost something, and is not sent twice.
	f.cut = true
	if _, err := s.Start(ctx, "p", "s", order("front"), false); !errors.Is(err, ErrUnsure) || len(f.orders) != 1 {
		t.Errorf("cut off: %v, %d orders", err, len(f.orders))
	}
	if st, _ := s.Status(ctx); st.SpentCents != 40 {
		t.Errorf("a lost order counts %d", st.SpentCents)
	}
	// Nor does the same order pay again, until somebody says so.
	if _, err := s.Start(ctx, "p", "s", order("front"), false); !errors.Is(err, ErrMaybePaid) || !strings.Contains(err.Error(), "0.40 USD more") || len(f.orders) != 1 {
		t.Errorf("after a lost answer: %v, %d orders", err, len(f.orders))
	}
	if m, err := s.Start(ctx, "p", "s", order("front"), true); err != nil || m.State != Running || len(f.orders) != 2 {
		t.Errorf("again: %+v %v", m, err)
	}
	b, _ := json.Marshal(Model{ID: "w", ProjectID: "p", Order: order("front", "back").fingerprint("p"), State: Starting, Cents: 40, CreatedAt: time.Now()})
	s.KV.KVPut(ctx, "", "w", b)
	if _, err := s.Start(ctx, "p", "s", order("front", "back"), false); !errors.Is(err, ErrMaybePaid) || len(f.orders) != 2 {
		t.Errorf("after a restart while ordering: %v", err)
	}
	// Galactus went down while it was ordering.
	b, _ = json.Marshal(Model{ID: "x", ProjectID: "p", State: Starting, Cents: 40, CreatedAt: time.Now()})
	s.KV.KVPut(ctx, "", "x", b)
	if m, err := s.Wait(ctx, "p", "x", time.Second); err != nil || m.State != Lost {
		t.Errorf("%+v %v", m, err)
	}
	f.status = "failed"
	m, err := s.Start(ctx, "p", "s", order("front", "right"), false)
	if err != nil {
		t.Fatal(err)
	}
	if m, err = s.Wait(ctx, "p", m.ID, time.Second); err != nil || m.State != Failed {
		t.Errorf("%+v %v", m, err)
	}
}

func TestModelKey(t *testing.T) {
	ctx := t.Context()
	s, f, set := newService(t)
	if err := s.SetKey(ctx, "wrong"); !errors.Is(err, core.ErrInvalid) || strings.Contains(err.Error(), "wrong") || set.key != "good" {
		t.Errorf("a wrong key: %v, stored %q", err, set.key)
	}
	f.down = 99
	if err := s.SetKey(ctx, "good"); err == nil || errors.Is(err, core.ErrInvalid) {
		t.Errorf("service down: %v", err)
	}
	f.down = 0
	if err := s.SetKey(ctx, " good\n"); err != nil || set.key != "good" {
		t.Errorf("%v", err)
	}
	if err := s.SetKey(ctx, ""); err != nil || set.key != "" {
		t.Errorf("%v", err)
	}
	if _, err := (Tripo{}).Fetch(ctx, "http://127.0.0.1/x"); err == nil {
		t.Error("fetched from an address without https")
	}
}
