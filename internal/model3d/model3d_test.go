package model3d

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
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
	mu    sync.Mutex
	login []byte
	limit int
	full  bool // nothing can be stored
}

func (s *memSettings) Model3DLogin() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.login, nil
}
func (s *memSettings) SetModel3DLogin(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.full {
		return errors.New("no space left")
	}
	s.login = b
	return nil
}
func (s *memSettings) Model3DLimit() int           { return s.limit }
func (s *memSettings) SetModel3DLimit(n int) error { s.limit = n; return nil }

// studio stands in for Tripo's login and MCP server, after what its skill and
// its metadata say of them.
type studio struct {
	*httptest.Server
	t        *testing.T
	mu       sync.Mutex
	schemas  map[string]string
	refresh  string // the one that is valid
	access   string
	n        int // tokens given out
	orders   []string
	byKey    map[string]string // idempotency key -> task
	exports  int
	wraps    int
	down     int    // answers 503 this many times
	cut      int    // takes orders without answering this many times
	refuse   string // answers orders with this tool error
	noExport string // and exports with this
	onlyOne  string // refuses orders with several pictures
	edits    []string
	exported string
	breaks   string // the kind of task that fails
	badWrap  bool   // exports begin and then fail
	status   string
	revoked  string
	verifier string // challenge of the login under way
}

const wantsID = `"idempotency_key":{"type":"string"}`

func newStudio(t *testing.T) *studio {
	f := &studio{t: t, status: "success", byKey: map[string]string{}, schemas: map[string]string{
		"tripo_create_image_upload_grant": `{"properties":{"content_type":{"enum":["image/jpeg","image/png"]},"size_bytes":{"type":"integer","maximum":20971520}},"required":["content_type","size_bytes"]}`,
		"tripo_image_to_model": `{"properties":{"image":{"$ref":"#/$defs/Image"},"model_version":{"anyOf":[{"enum":["v2.5-20250123","v3.5-20261108"]},{"type":"null"}]},
			"options":{"type":"object","properties":{"texture":{"type":"boolean"},"pbr":{"type":"boolean"},"texture_quality":{"enum":["standard","detailed"]},"geometry_quality":{"enum":["standard","detailed"]}}},
			"face_limit":{"type":["integer","null"]},` + wantsID + `},"required":["image","idempotency_key"],"$defs":{"Image":{"type":"object","properties":{"object_key":{"type":"string"}}}}}`,
		"tripo_multiview_to_model":        `{"properties":{"front":{"type":"string"},"left":{"type":"string"},"back":{"type":"string"},"right":{"type":"string"},"texture":{"type":"boolean"},"pbr":{"type":"boolean"},"face_limit":{"type":"integer"},` + wantsID + `},"required":["front","idempotency_key"]}`,
		"tripo_get_model_task":            `{"properties":{"task_id":{"type":"string"}},"required":["task_id"]}`,
		"tripo_export_model":              `{"properties":{"source_model_id":{"type":"string"},"format":{"enum":["glb","fbx"]},"texture_packaging":{"enum":["zip","embedded"]},"animations":{"type":"array"},` + wantsID + `},"required":["source_model_id","format","idempotency_key"]}`,
		"tripo_get_model_export":          `{"properties":{"export_id":{"type":"string"}},"required":["export_id"]}`,
		"tripo_create_model_upload_grant": `{"properties":{"format":{"enum":["glb","fbx"]},"size_bytes":{"type":"integer","maximum":104857600}},"required":["format","size_bytes"]}`,
		"tripo_import_model":              `{"properties":{"resource_key":{"type":"string"},` + wantsID + `},"required":["idempotency_key","resource_key"]}`,
		"tripo_segment_model":             `{"properties":{"source_model_id":{"type":"string"},"segmentation_granularity":{"enum":["simple","balanced","detailed"]},` + wantsID + `},"required":["idempotency_key","source_model_id","segmentation_granularity"]}`,
		"tripo_complete_model":            `{"properties":{"source_model_id":{"type":"string"},"part_names":{"type":"array"},` + wantsID + `},"required":["idempotency_key","source_model_id"]}`,
		"tripo_smart_low_poly_model":      `{"properties":{"source_model_id":{"type":"string"},"quad":{"type":"boolean"},"do_bake":{"type":"boolean"},"face_limit":{"type":"integer","minimum":500,"maximum":25000},` + wantsID + `},"required":["idempotency_key","source_model_id","quad","do_bake"]}`,
		"tripo_rig_model":                 `{"properties":{"source_model_id":{"type":"string"},"topology":{"enum":["biped","quadruped"]},"spec":{"enum":["tripo"]},` + wantsID + `},"required":["idempotency_key","source_model_id","topology"]}`,
		"tripo_text_to_motion":            `{"properties":{"segments":{"type":"array"},` + wantsID + `},"required":["idempotency_key","segments"]}`,
		"tripo_retarget_model":            `{"properties":{"source_model_id":{"type":"string"},"motion_id":{"type":"string"},"motion_source":{"enum":["preset","user_generated"]},` + wantsID + `},"required":["idempotency_key","source_model_id","motion_id","motion_source"]}`,
		"tripo_list_motion_presets":       `{"properties":{"topology":{"type":"string"},"page_size":{"type":"integer","maximum":50},"page_token":{"type":"string"}}}`,
		"tripo_get_model_asset":           `{"properties":{"model_id":{"type":"string"}},"required":["model_id"]}`,
	}}
	f.Server = httptest.NewServer(f)
	t.Cleanup(f.Close)
	return f
}

func (f *studio) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	say := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	type obj = map[string]any
	switch p := r.URL.Path; {
	case strings.HasPrefix(p, "/files/"):
		if r.Header.Get("Authorization") != "" {
			f.t.Error("the login went along with a file")
		}
		if r.Method == "PUT" && (r.Header.Get("X-Signed") != "yes" || r.Header.Get("Content-Type") != "image/jpeg" && !strings.Contains(p, "glb")) {
			f.t.Errorf("upload without its headers: %v", r.Header)
		}
		io.WriteString(w, "file "+p)
	case p == "/register":
		say(201, obj{"client_id": "client"})
	case p == "/revoke":
		f.revoked = r.FormValue("token")
	case p == "/token":
		bad := r.FormValue("client_id") != "client" || r.FormValue("resource") == ""
		switch r.FormValue("grant_type") {
		case "authorization_code":
			sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
			bad = bad || r.FormValue("code") != "code" || base64.RawURLEncoding.EncodeToString(sum[:]) != f.verifier
		case "refresh_token":
			bad = bad || r.FormValue("refresh_token") != f.refresh
		}
		if bad {
			say(400, obj{"error": "invalid_grant", "error_description": "The refresh token is not valid."})
			return
		}
		f.n++
		f.access, f.refresh = fmt.Sprint("access", f.n), fmt.Sprint("refresh", f.n)
		say(200, obj{"access_token": f.access, "refresh_token": f.refresh, "expires_in": 3600})
	case p == "/mcp":
		if r.Header.Get("Authorization") != "Bearer "+f.access {
			say(401, obj{"error": "authorization_required"})
			return
		}
		if f.down > 0 {
			f.down--
			w.WriteHeader(503)
			return
		}
		var m struct {
			ID     any
			Method string
			Params struct {
				Name      string
				Arguments obj
			}
		}
		json.NewDecoder(r.Body).Decode(&m)
		if m.Method != "initialize" && r.Header.Get("Mcp-Session-Id") != "s-"+f.access {
			w.WriteHeader(404)
			return
		}
		switch m.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "s-"+f.access)
			say(200, obj{"jsonrpc": "2.0", "id": m.ID, "result": obj{"protocolVersion": mcpVersion}})
		case "tools/list":
			var tools []obj
			for n, s := range f.schemas {
				tools = append(tools, obj{"name": n, "inputSchema": json.RawMessage(s)})
			}
			say(200, obj{"jsonrpc": "2.0", "id": m.ID, "result": obj{"tools": tools}})
		case "tools/call":
			b, _ := json.Marshal(f.tool(m.Params.Name, m.Params.Arguments))
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":%s}\n\n", m.ID, b)
		default:
			w.WriteHeader(202)
		}
	default:
		f.t.Errorf("unexpected request %s", p)
	}
}

func (f *studio) tool(name string, args map[string]any) any {
	type obj = map[string]any
	is := func(v any) any { return obj{"structuredContent": v} }
	fail := func(s string) any {
		return obj{"isError": true, "content": []obj{{"type": "text", "text": s}}}
	}
	switch name {
	case "tripo_list_motion_presets":
		if args["page_token"] == nil {
			return is(obj{"presets": []obj{{"motion_id": "preset:biped:walk", "title": "Walk"}}, "next_page_token": "2"})
		}
		return is(obj{"presets": []obj{{"motion_id": "preset:biped:idle", "title": "Idle"}}})
	case "tripo_import_model", "tripo_segment_model", "tripo_complete_model", "tripo_smart_low_poly_model", "tripo_rig_model", "tripo_text_to_motion", "tripo_retarget_model":
		what := strings.TrimSuffix(strings.TrimPrefix(name, "tripo_"), "_model")
		if f.refuse == what {
			return fail(`{"code":"no","message":"not this one","retryable":false}`)
		}
		id := args["idempotency_key"].(string)
		if f.byKey[id] == "" {
			f.byKey[id] = fmt.Sprint(what, "-", len(f.byKey)+1)
			delete(args, "idempotency_key")
			b, _ := json.Marshal(args)
			f.edits = append(f.edits, what+" "+string(b))
		}
		if f.cut > 0 {
			f.cut--
			panic(http.ErrAbortHandler)
		}
		return is(obj{"task": obj{"task_id": f.byKey[id], "status": "submit"}})
	case "tripo_create_image_upload_grant", "tripo_create_model_upload_grant":
		key := fmt.Sprint("obj-", args["size_bytes"])
		if args["format"] != nil {
			key, args["content_type"] = "glb-"+key, "application/octet-stream"
		}
		return is(obj{"upload_grant": obj{"upload_url": f.URL + "/files/" + key, "required_headers": obj{"X-Signed": "yes", "Content-Type": args["content_type"]}, "object_key": key}})
	case "tripo_image_to_model", "tripo_multiview_to_model":
		if f.refuse != "" {
			return fail(f.refuse)
		}
		if f.onlyOne != "" && name == "tripo_multiview_to_model" {
			return fail(f.onlyOne)
		}
		id := args["idempotency_key"].(string)
		if f.byKey[id] == "" {
			f.byKey[id] = fmt.Sprint("t", len(f.byKey)+1)
			delete(args, "idempotency_key")
			b, _ := json.Marshal(args)
			f.orders = append(f.orders, name+" "+string(b))
		}
		if f.cut > 0 {
			f.cut--
			panic(http.ErrAbortHandler)
		}
		return obj{"content": []obj{{"type": "text", "text": `{"task":{"task_id":"` + f.byKey[id] + `","status":"submit"}}`}}}
	case "tripo_get_model_task":
		if task := args["task_id"].(string); strings.Contains(task, "-") {
			if f.breaks != "" && strings.HasPrefix(task, f.breaks) {
				return is(obj{"task": obj{"status": "fail"}})
			}
			if strings.HasPrefix(task, "text") {
				return is(obj{"task": obj{"status": "success", "motion_id": "motion of " + task}})
			}
			return is(obj{"task": obj{"status": "success", "model_ids": []string{"m of " + task}}})
		}
		if args["task_id"] == "wrap" && f.badWrap {
			f.wraps++
			if f.wraps%2 == 1 {
				return is(obj{"task": obj{"status": "running"}})
			}
			return is(obj{"task": obj{"status": "fail", "message": "not in your plan"}})
		}
		if args["task_id"] == "wrap" {
			return is(obj{"task": obj{"status": "success", "export_id": "e1"}})
		}
		return is(obj{"task": obj{"status": f.status, "progress": 50, "model_ids": []string{"m1"}, "credits_consumed": 44}})
	case "tripo_export_model":
		if f.noExport != "" {
			return fail(f.noExport)
		}
		if args["texture_packaging"] != nil {
			return fail(`{"code":"invalid_arguments","message":"Omit texture_packaging unless format is fbx or obj.","retryable":false,"category":"input"}`)
		}
		f.exports++
		if args["animations"] != nil || strings.HasPrefix(args["source_model_id"].(string), "m of") {
			f.exported = fmt.Sprint(args["source_model_id"], " ", args["animations"])
		}
		return is(obj{"task": obj{"task_id": "wrap"}})
	case "tripo_get_model_export":
		return is(obj{"export": obj{"download_url": f.URL + "/files/m.glb"}})
	case "tripo_get_model_asset":
		return is(obj{"model": obj{"image_url": f.URL + "/files/m.webp"}})
	}
	return fail("unknown tool " + name)
}

func newService(t *testing.T) (*Service, *studio, *memSettings) {
	f := newStudio(t)
	set := &memSettings{}
	s := &Service{Settings: set, KV: &memKV{}, Poll: time.Millisecond, Maker: &Studio{plain: true, mcp: &mcp{url: f.URL + "/mcp", pause: time.Millisecond},
		auth: OAuth{Authorize: f.URL + "/auth", Token: f.URL + "/token", Register: f.URL + "/register", Revoke: f.URL + "/revoke", Resource: "r", Scope: "a b"}}}
	enter(t, s, f)
	return s, f, set
}

// enter logs in as the user u.
func enter(t *testing.T, s *Service, f *studio) {
	t.Helper()
	to, err := s.BeginLogin(t.Context(), "u", "https://g.example/back")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(to)
	q := u.Query()
	if q.Get("redirect_uri") != "https://g.example/back" || q.Get("code_challenge_method") != "S256" || q.Get("client_id") != "client" {
		t.Errorf("login page: %s", to)
	}
	f.verifier = q.Get("code_challenge")
	if err := s.FinishLogin(t.Context(), "u", q.Get("state"), "code", ""); err != nil {
		t.Fatal(err)
	}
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
	s, f, set := newService(t)
	f.down, f.cut = 2, 1 // got over without anybody noticing, and paid for once
	m, err := s.Start(ctx, "p", "s", order("front", "left", "back"), false)
	if err != nil || m.State != Running || m.Credits != 45 {
		t.Fatalf("%+v %v", m, err)
	}
	if want := `tripo_multiview_to_model {"back":"obj-12","face_limit":50000,"front":"obj-13","left":"obj-12","pbr":true,"texture":true}`; len(f.orders) != 1 || f.orders[0] != want {
		t.Errorf("order: %s", f.orders)
	}
	if m, err = s.Wait(ctx, "p", m.ID, 5*time.Second); err != nil || m.State != Done || m.Credits != 44 {
		t.Fatalf("%+v %v", m, err)
	}
	for preview, want := range map[bool]string{false: "file /files/m.glb", true: "file /files/m.webp"} {
		rc, err := s.Open(ctx, "p", m.ID, preview)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := io.ReadAll(rc); string(b) != want {
			t.Errorf("file: %s", b)
		}
		rc.Close()
	}
	if f.exports != 1 {
		t.Errorf("exported %d times", f.exports)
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
	// One picture goes the other way, into a schema of another build.
	if _, err := s.Start(ctx, "p", "s", order("front"), false); err != nil || len(f.orders) != 3 ||
		f.orders[2] != `tripo_image_to_model {"face_limit":50000,"image":{"object_key":"obj-13"},"model_version":"v3.5-20261108","options":{"geometry_quality":"standard","pbr":true,"texture":true,"texture_quality":"standard"}}` {
		t.Errorf("one picture: %v %s", err, f.orders)
	}
	st, err := s.Status(ctx)
	if err != nil || !st.LoggedIn || st.Spent != 44+45+45 || st.Limit != DefaultLimit || st.Error != nil {
		t.Errorf("%+v %v", st, err)
	}
	if b, err := s.Tools(ctx); err != nil || !strings.Contains(string(b), "tripo_export_model") {
		t.Errorf("tools: %s %v", b, err)
	}
	if strings.Contains(string(set.login), "code_verifier") || f.n != 1 {
		t.Errorf("%d tokens for one login", f.n)
	}
}

func TestModelLimit(t *testing.T) {
	ctx := t.Context()
	s, f, set := newService(t)
	now := time.Now().UTC()
	now = time.Date(now.Year(), now.Month(), 27, 0, 0, 0, 0, time.UTC)
	var tick atomic.Int64 // no two orders at the same time
	s.Now = func() time.Time { return now.Add(time.Duration(tick.Add(1)) * time.Millisecond) }
	set.limit = 90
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
	now = now.AddDate(0, 0, 6)
	if _, err := s.Start(ctx, "p", "s", order("front"), false); err != nil {
		t.Errorf("in the next month: %v", err)
	}
	// Several pictures are too many for the plan: the front has to do.
	several := f.schemas["tripo_multiview_to_model"]
	delete(f.schemas, "tripo_multiview_to_model")
	s.Tools(ctx)
	set.limit = 900
	if m, err := s.Start(ctx, "p", "s", order("front", "left"), false); err != nil || !strings.Contains(m.Note, "front picture alone") || !strings.HasPrefix(f.orders[len(f.orders)-1], "tripo_image_to_model") {
		t.Errorf("on the free plan: %+v %v", m, err)
	}
	// But nothing is paid for when it is Galactus that does not know the tool.
	// A better plan brings the tool, which the next order uses at once.
	good := several
	f.schemas["tripo_multiview_to_model"] = good
	if m, err := s.Start(ctx, "p", "s", order("front", "left"), false); err != nil || !m.Reused {
		t.Errorf("%+v %v", m, err)
	} else if m, err = s.Wait(ctx, "p", m.ID, time.Second); err != nil || m.State != Done {
		t.Errorf("%+v %v", m, err)
	}
	if m, err := s.Start(ctx, "p", "s", order("front", "left"), true); err != nil || m.Note != "" || !strings.HasPrefix(f.orders[len(f.orders)-1], "tripo_multiview") {
		t.Errorf("with a better plan: %+v %v", m, err)
	}
	made := len(f.orders)
	for _, schema := range []string{
		`{"properties":{"images":{"type":"array"},` + wantsID + `}}`,
		strings.Replace(good, `"required":[`, `"required":["consent",`, 1),
	} {
		f.schemas["tripo_multiview_to_model"] = schema
		s.Tools(ctx)
		if _, err := s.Start(ctx, "p", "s", order("front", "right"), false); err == nil || len(f.orders) != made || strings.Contains(err.Error(), "plan") {
			t.Errorf("an unknown tool: %v, %d orders", err, len(f.orders)-made)
		}
	}
	f.schemas["tripo_multiview_to_model"] = good
	s.Tools(ctx)
	for _, f.onlyOne = range []string{"Invalid arguments: front expected a file token", "The left picture shows another object", "Insufficient credits", "Membership required", "Too many tasks for your plan"} {
		if _, err := s.Start(ctx, "p", "s", order("front", "right"), false); err == nil || !strings.Contains(err.Error(), f.onlyOne) || len(f.orders) != made {
			t.Errorf("%s: %v, %d orders", f.onlyOne, err, len(f.orders)-made)
		}
	}
	fine := order("front", "right")
	fine.Quality = "high" // there is no place for it
	if _, err := s.Start(ctx, "p", "s", fine, false); err == nil || len(f.orders) != made {
		t.Errorf("high quality without a place: %v", err)
	}
	// A file refused only after a while stops orders as well, and each new try
	// to get it does not count as success.
	f.onlyOne, f.badWrap = "", true
	m, err := s.Start(ctx, "p", "s", order("front", "back"), false)
	if err != nil {
		t.Fatal(err)
	}
	if m, err = s.Wait(ctx, "p", m.ID, time.Second); err != nil || m.State != Done || m.NoFile == "" {
		t.Errorf("%+v %v", m, err)
	}
	made = len(f.orders)
	for i := range 6 {
		if _, err := s.Start(ctx, "p", "s", order("front", "left", "right"), i%2 == 1); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "not in your plan") || len(f.orders) != made {
			t.Errorf("order %d after a refused file: %v", i, err)
		}
		if st, _ := s.Status(ctx); st.Error == nil {
			t.Error("the card does not say so")
		}
		if rc, err := s.Open(ctx, "p", m.ID, false); err == nil {
			rc.Close()
			t.Error("a file nobody handed out")
		}
	}
	// The plan is another one: the next order goes through at once.
	f.badWrap = false
	if m, err := s.Start(ctx, "p", "s", order("front", "left", "right"), false); err != nil || m.Reused || len(f.orders) != made+1 {
		t.Errorf("with another plan: %v", err)
	}
	if st, _ := s.Status(ctx); st.Error != nil {
		t.Errorf("with another plan: %s", *st.Error)
	}
	// Of several refused ones a single file is enough, and one that is gone or
	// old holds up nothing.
	at := func(d time.Duration) time.Time { return now.Add(d) }
	for name, c := range map[string]struct {
		all  []Model
		want bool
	}{
		"refused": {[]Model{{CreatedAt: at(1), NoFile: "x", NoFileAt: at(2)}, {CreatedAt: at(1), FileAt: at(1)}}, true},
		"handed":  {[]Model{{CreatedAt: at(1), NoFile: "x", NoFileAt: at(2)}, {CreatedAt: at(1), NoFile: "x", NoFileAt: at(3)}, {CreatedAt: at(1), FileAt: at(4)}}, false},
		"old":     {[]Model{{CreatedAt: at(-7 * 24 * time.Hour), NoFile: "x", NoFileAt: at(2)}}, false},
	} {
		if got := withoutFile(c.all, now.AddDate(0, -1, 0), now); (got != nil) != c.want {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// A plan that has run out: whatever words refuse the file, and although an
	// earlier model can be fetched again, nothing more is ordered.
	first, err := s.Start(ctx, "p", "s", order("front", "left", "right"), false)
	if err != nil {
		t.Fatal(err)
	}
	if first, err = s.Wait(ctx, "p", first.ID, time.Second); err != nil || first.State != Done || first.NoFile != "" {
		t.Errorf("%+v %v", first, err)
	}
	f.noExport = "Active subscription not found, your plan no longer includes exports"
	bad, err := s.Start(ctx, "p", "s", order("front", "back", "right"), false)
	if err != nil {
		t.Fatal(err)
	}
	if bad, err = s.Wait(ctx, "p", bad.ID, time.Second); err != nil || bad.State != Done || bad.NoFile == "" {
		t.Errorf("%+v %v", bad, err)
	}
	if rc, err := s.Open(ctx, "p", first.ID, false); err != nil {
		t.Error(err)
	} else {
		rc.Close()
	}
	if _, err := s.Start(ctx, "p", "s", order("front", "left", "back", "right"), false); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "subscription") {
		t.Errorf("after an old file: %v", err)
	}
	// Once the reason is gone, the card forgets it without an order, and the
	// same order waits for the file and pays nothing.
	made = len(f.orders)
	s.retryFile(ctx)
	if st, _ := s.Status(ctx); st.Error == nil {
		t.Error("still refused, and the card does not say so")
	}
	again, err := s.Start(ctx, "p", "s", order("front", "back", "right"), false)
	if err != nil || !again.Reused || again.State != Running {
		t.Errorf("a file asked for again: %+v %v", again, err)
	}
	f.noExport = ""
	s.retryFile(ctx)
	if st, _ := s.Status(ctx); st.Error != nil {
		t.Errorf("handed out: %s", *st.Error)
	}
	if again, err = s.Wait(ctx, "p", bad.ID, time.Second); err != nil || again.State != Done || again.NoFile != "" || len(f.orders) != made {
		t.Errorf("%+v %v, %d orders", again, err, len(f.orders)-made)
	}
	if err := s.SetLimit(0); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("no limit: %v", err)
	}
	if err := s.Logout(ctx); err != nil || set.login != nil || f.revoked == "" {
		t.Errorf("logout: %v, left %s, revoked %q", err, set.login, f.revoked)
	}
	if _, err := s.Start(ctx, "p", "s", order("front", "back"), false); !errors.Is(err, ErrNoLogin) {
		t.Errorf("without a login: %v", err)
	}
}

func TestModelFailures(t *testing.T) {
	ctx := t.Context()
	s, f, _ := newService(t)
	f.refuse = "Insufficient credits"
	defer func(s *Service) {
		// What an account was refused says nothing about the next one.
		f.refuse, f.status = "Insufficient credits", "success"
		s.Start(ctx, "q", "s", order("front"), false)
		f.refuse = ""
		if st, _ := s.Status(ctx); st.Error == nil {
			t.Error("the refusal is not shown")
		}
		enter(t, s, f)
		if st, _ := s.Status(ctx); st.Error != nil {
			t.Errorf("after a new login: %s", *st.Error)
		}
	}(s)
	if _, err := s.Start(ctx, "p", "s", order("front"), false); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "Insufficient credits") {
		t.Errorf("no credits: %v", err)
	}
	if st, _ := s.Status(ctx); st.Spent != 0 || st.Error == nil || !strings.Contains(*st.Error, "Insufficient credits") {
		t.Errorf("a refused order: %+v", st)
	}
	f.refuse = ""
	// An order that is never answered may have cost something.
	f.cut = 99
	_, err := s.Start(ctx, "p", "s", order("front"), false)
	f.mu.Lock() // the server may still be at it when the client has given up
	f.mu.Unlock()
	if !errors.Is(err, ErrUnsure) || len(f.orders) != 1 {
		t.Errorf("cut off: %v, %d orders", err, len(f.orders))
	}
	f.cut = 0
	if st, _ := s.Status(ctx); st.Spent != 45 {
		t.Errorf("a lost order counts %d", st.Spent)
	}
	// The same order does not pay again until somebody says so.
	if _, err := s.Start(ctx, "p", "s", order("front"), false); !errors.Is(err, ErrMaybePaid) || !strings.Contains(err.Error(), "45 credits more") || len(f.orders) != 1 {
		t.Errorf("after a lost answer: %v, %d orders", err, len(f.orders))
	}
	if m, err := s.Start(ctx, "p", "s", order("front"), true); err != nil || m.State != Running || len(f.orders) != 2 {
		t.Errorf("again: %+v %v", m, err)
	}
	// Galactus went down while it was ordering.
	b, _ := json.Marshal(Model{ID: "w", ProjectID: "p", Order: order("front", "back").fingerprint("p"), State: Starting, Credits: 45, CreatedAt: time.Now()})
	s.KV.KVPut(ctx, "", "w", b)
	if _, err := s.Start(ctx, "p", "s", order("front", "back"), false); !errors.Is(err, ErrMaybePaid) || len(f.orders) != 2 {
		t.Errorf("after a restart while ordering: %v", err)
	}
	b, _ = json.Marshal(Model{ID: "x", ProjectID: "p", State: Starting, Credits: 45, CreatedAt: time.Now()})
	s.KV.KVPut(ctx, "", "x", b)
	if m, err := s.Wait(ctx, "p", "x", time.Second); err != nil || m.State != Lost {
		t.Errorf("%+v %v", m, err)
	}
	f.status = "fail"
	m, err := s.Start(ctx, "p", "s", order("front", "right"), false)
	if err != nil {
		t.Fatal(err)
	}
	if m, err = s.Wait(ctx, "p", m.ID, time.Second); err != nil || m.State != Failed {
		t.Errorf("%+v %v", m, err)
	}
	// What is made and paid for can be fetched later when it cannot be now.
	f.status, f.noExport = "success", "Export quota used up"
	if m, err = s.Start(ctx, "p", "s", order("front", "right"), false); err != nil {
		t.Fatal(err)
	}
	if m, err = s.Wait(ctx, "p", m.ID, time.Second); err != nil || m.State != Done {
		t.Errorf("%+v %v", m, err)
	}
	if _, err := s.Open(ctx, "p", m.ID, false); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "quota") {
		t.Errorf("without an export: %v", err)
	}
	// Until then nothing else is paid for, and the card says why.
	made := len(f.orders)
	if _, err := s.Start(ctx, "p", "s", order("front", "left", "right"), false); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "quota") || len(f.orders) != made {
		t.Errorf("after a refused file: %v", err)
	}
	if st, _ := s.Status(ctx); st.Error == nil || !strings.Contains(*st.Error, "quota") {
		t.Errorf("%+v", st)
	}
	f.noExport = ""
	for range 3 { // the export takes a moment
		if _, err = s.Start(ctx, "p", "s", order("front", "left", "right"), false); err == nil {
			break
		}
	}
	if err != nil || len(f.orders) != made+1 {
		t.Errorf("once it hands out files: %v", err)
	}
	f.noExport = ""
	n := len(f.orders)
	if again, err := s.Start(ctx, "p", "s", order("front", "right"), false); err != nil || again.ID != m.ID || len(f.orders) != n {
		t.Errorf("%+v %v", again, err)
	}
	var rc io.ReadCloser
	for range 3 { // the export takes a moment
		if rc, err = s.Open(ctx, "p", m.ID, false); err == nil {
			rc.Close()
			break
		}
	}
	if err != nil {
		t.Error(err)
	}
	// A tool that wants something unknown is not called, and nothing uploaded.
	n = len(f.orders)
	f.schemas["tripo_image_to_model"] = `{"properties":{"image_key":{"type":"string"},"consent":{"type":"boolean"},` + wantsID + `},"required":["image_key","consent"]}`
	s.Tools(ctx)
	if _, err := s.Start(ctx, "p", "s2", Order{Quality: "standard", Faces: 2000, Pictures: order("front").Pictures}, false); err == nil || !strings.Contains(err.Error(), "consent") || len(f.orders) != n {
		t.Errorf("an unknown argument: %v", err)
	}
	if _, err := NewStudio().Fetch(ctx, "http://127.0.0.1/x"); err == nil {
		t.Error("fetched from an address without https")
	}
}

func TestLogin(t *testing.T) {
	ctx := t.Context()
	s, f, set := newService(t)
	now := time.Now()
	s.Now = func() time.Time { return now }
	lost := make(chan string, 9)
	s.LoginLost = func(service string) { lost <- service }

	// Many at once after an hour renew it once.
	now = now.Add(time.Hour)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := s.token(ctx, ""); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if f.n != 2 {
		t.Errorf("%d tokens", f.n)
	}
	// Tripo refuses a token before its time: another one is fetched.
	f.access = "elsewhere"
	if _, err := s.Tools(ctx); err != nil || f.n != 3 {
		t.Errorf("%v, %d tokens", err, f.n)
	}
	// A full disk loses nothing while Galactus runs.
	set.full = true
	now = now.Add(time.Hour)
	if _, err := s.token(ctx, ""); err != nil {
		t.Error(err)
	}
	set.full = false
	now = now.Add(time.Hour)
	if _, err := s.token(ctx, ""); err != nil || !strings.Contains(string(set.login), f.refresh) {
		t.Errorf("after a full disk: %v", err)
	}

	// Only who began a login ends it, with its own state, once and in time.
	begin := func() string {
		to, err := s.BeginLogin(ctx, "u", "https://g.example/back")
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(to)
		f.verifier = u.Query().Get("code_challenge")
		return u.Query().Get("state")
	}
	state := begin()
	for _, try := range [][2]string{{"other", state}, {"u", "wrong"}, {"u", ""}} {
		if err := s.FinishLogin(ctx, try[0], try[1], "code", ""); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%v: %v", try, err)
		}
	}
	if err := s.FinishLogin(ctx, "u", state, "", "access_denied"); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "access_denied") {
		t.Errorf("refused: %v", err)
	}
	if err := s.FinishLogin(ctx, "u", state, "code", ""); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("twice: %v", err)
	}
	state = begin()
	now = now.Add(time.Hour)
	if err := s.FinishLogin(ctx, "u", state, "code", ""); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("late: %v", err)
	}
	if st, err := s.Status(ctx); err != nil || !st.LoggedIn {
		t.Errorf("a login that failed ended the one in force: %+v %v", st, err)
	}

	// The login ends at Tripo: it is said once.
	f.refresh = "gone"
	now = now.Add(time.Hour)
	for range 2 {
		if _, err := s.Start(ctx, "p", "s", order("front"), false); !errors.Is(err, ErrNoLogin) || !strings.Contains(err.Error(), "ended") || strings.Contains(err.Error(), "refresh") {
			t.Errorf("ended: %v", err)
		}
	}
	if got := <-lost; got != "Tripo" || len(lost) != 0 {
		t.Errorf("told %q and %d more", got, len(lost))
	}
	if st, _ := s.Status(ctx); st.LoggedIn || !st.Ended {
		t.Errorf("%+v", st)
	}
	enter(t, s, f)
	if st, _ := s.Status(ctx); !st.LoggedIn || st.Ended {
		t.Errorf("%+v", st)
	}

	// A login from before a permission was asked for goes on, also when it is
	// renewed, and a new one has it.
	if st, _ := s.Status(ctx); st.Partial {
		t.Error("a new login lacks something")
	}
	old := bytes.Replace(set.login, []byte(`"scope":"a b"`), []byte(`"scope":""`), 1)
	if bytes.Equal(old, set.login) {
		t.Fatalf("no scope noted: %s", set.login)
	}
	set.login = old
	now = now.Add(time.Hour)
	if _, err := s.token(ctx, ""); err != nil {
		t.Error(err)
	}
	if st, _ := s.Status(ctx); !st.LoggedIn || !st.Partial {
		t.Errorf("an old login: %+v", st)
	}
	enter(t, s, f)
	if st, _ := s.Status(ctx); st.Partial {
		t.Error("logging in again did not help")
	}
}

func TestRefusal(t *testing.T) {
	for said, want := range map[string]error{
		`{"code":"invalid_arguments","message":"Omit it","retryable":false,"category":"input"}`: errInput,
		`{"code":"busy","message":"Too many tasks","retryable":true,"category":"limit"}`:        errLater,
		`{"code":"membership","message":"Upgrade","retryable":false}`:                           ErrRefused,
		"plain words": ErrRefused,
	} {
		err := refusal(said)
		if !errors.Is(err, want) || !errors.Is(err, ErrRefused) || want == ErrRefused && (errors.Is(err, errInput) || errors.Is(err, errLater)) || strings.Contains(err.Error(), "{") {
			t.Errorf("%s: %v", said, err)
		}
	}
}
