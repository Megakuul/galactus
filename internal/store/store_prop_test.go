package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/core"
)

var hostileStrings = []string{
	"", "a", "\x00", "a\x00b", "\xff\xfe", "é", "🙂", " ", "'; DROP TABLE kv; --", "%", "_", "\\", "\"", "\n\r\t",
	strings.Repeat("long", 50000), "NULL", "null", "{}", "[1,2]", " ", "\ufeffbom",
}

func extremeTime(r *rand.Rand) time.Time {
	switch r.Intn(9) {
	case 0:
		return time.Time{}
	case 1:
		return time.Unix(0, 0)
	case 2:
		return time.Unix(0, math.MaxInt64)
	case 3:
		return time.Unix(0, math.MinInt64)
	case 4:
		return time.Unix(0, math.MaxInt64).Add(time.Nanosecond) // just out of range
	case 5:
		return time.Date(1, 1, 1, 0, 0, 0, 1, time.UTC) // not zero, out of range
	case 6:
		return time.Now() // with a monotonic reading
	case 7:
		return time.Unix(r.Int63n(1<<33), r.Int63n(1e9)).In(time.FixedZone("odd", 5*3600+30*60+17))
	}
	return time.Unix(r.Int63n(1<<31), r.Int63n(1e9))
}

// fill sets every field of v to something awkward.
func fill(v reflect.Value, r *rand.Rand, depth int) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(hostileStrings[r.Intn(len(hostileStrings))])
	case reflect.Bool:
		v.SetBool(r.Intn(2) == 0)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		bits := v.Type().Bits()
		choices := []int64{0, 1, -1, math.MaxInt64 >> (64 - bits), math.MinInt64 >> (64 - bits), r.Int63() >> (64 - bits)}
		v.SetInt(choices[r.Intn(len(choices))])
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		bits := v.Type().Bits()
		choices := []uint64{0, 1, math.MaxUint64 >> (64 - bits), 1 << (bits - 1), r.Uint64() >> (64 - bits)}
		v.SetUint(choices[r.Intn(len(choices))])
	case reflect.Float32, reflect.Float64:
		choices := []float64{0, -1, 1e308, -1e-308, 0.1, math.Inf(1), math.NaN(), math.Copysign(0, -1)}
		v.SetFloat(choices[r.Intn(len(choices))])
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(extremeTime(r)))
			return
		}
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				fill(v.Field(i), r, depth+1)
			}
		}
	case reflect.Slice:
		if v.Type() == reflect.TypeOf(json.RawMessage(nil)) {
			v.Set(reflect.ValueOf(json.RawMessage([]string{`{"a":1}`, `null`, `"\u0000"`, "\xff not json", ""}[r.Intn(5)])))
			return
		}
		if depth > 4 || r.Intn(3) == 0 {
			return
		}
		n := r.Intn(3)
		s := reflect.MakeSlice(v.Type(), n, n)
		for i := 0; i < n; i++ {
			fill(s.Index(i), r, depth+1)
		}
		v.Set(s)
	case reflect.Map:
		if depth > 4 || r.Intn(3) == 0 {
			return
		}
		m := reflect.MakeMap(v.Type())
		for range r.Intn(3) {
			k := reflect.New(v.Type().Key()).Elem()
			fill(k, r, depth+1)
			e := reflect.New(v.Type().Elem()).Elem()
			fill(e, r, depth+1)
			m.SetMapIndex(k, e)
		}
		v.Set(m)
	case reflect.Pointer:
		if depth > 4 || r.Intn(2) == 0 {
			return
		}
		p := reflect.New(v.Type().Elem())
		fill(p.Elem(), r, depth+1)
		v.Set(p)
	}
}

// jsonStr is what encoding/json makes of a string: invalid bytes become
// U+FFFD.
func jsonStr(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && n == 1 {
			b.WriteRune(utf8.RuneError)
		} else {
			b.WriteString(s[:n])
		}
		s = s[n:]
	}
	return b.String()
}

// same compares a round-tripped value with the original: times as instants
// (zero stays zero), strings exactly or as JSON would have them, empty and
// nil collections alike.
func same(got, want reflect.Value, path string) string {
	switch want.Kind() {
	case reflect.String:
		if got.String() != want.String() && got.String() != jsonStr(want.String()) {
			return fmt.Sprintf("%s: %q, want %q", path, trunc(got.String()), trunc(want.String()))
		}
	case reflect.Float32, reflect.Float64:
		g, w := got.Float(), want.Float()
		if g != w && !(math.IsNaN(g) && math.IsNaN(w)) {
			return fmt.Sprintf("%s: %v, want %v", path, g, w)
		}
	case reflect.Struct:
		if want.Type() == reflect.TypeOf(time.Time{}) {
			g, w := got.Interface().(time.Time), want.Interface().(time.Time)
			if g.IsZero() != w.IsZero() || !g.Equal(w) {
				return fmt.Sprintf("%s: %v, want %v", path, g, w)
			}
			return ""
		}
		for i := 0; i < want.NumField(); i++ {
			if !want.Type().Field(i).IsExported() {
				continue
			}
			if d := same(got.Field(i), want.Field(i), path+"."+want.Type().Field(i).Name); d != "" {
				return d
			}
		}
	case reflect.Slice:
		if want.Type() == reflect.TypeOf(json.RawMessage(nil)) {
			if string(got.Bytes()) != string(want.Bytes()) {
				return fmt.Sprintf("%s: %q, want %q", path, got.Bytes(), want.Bytes())
			}
			return ""
		}
		if got.Len() != want.Len() {
			return fmt.Sprintf("%s: len %d, want %d", path, got.Len(), want.Len())
		}
		for i := 0; i < want.Len(); i++ {
			if d := same(got.Index(i), want.Index(i), fmt.Sprintf("%s[%d]", path, i)); d != "" {
				return d
			}
		}
	case reflect.Map:
		if got.Len() != want.Len() {
			return fmt.Sprintf("%s: len %d, want %d", path, got.Len(), want.Len())
		}
		for _, k := range want.MapKeys() {
			gk := k
			if k.Kind() == reflect.String && !got.MapIndex(k).IsValid() {
				gk = reflect.ValueOf(jsonStr(k.String())).Convert(k.Type())
			}
			if !got.MapIndex(gk).IsValid() {
				return fmt.Sprintf("%s: key %v missing", path, k)
			}
			if d := same(got.MapIndex(gk), want.MapIndex(k), fmt.Sprintf("%s[%v]", path, k)); d != "" {
				return d
			}
		}
	case reflect.Pointer:
		if got.IsNil() != want.IsNil() {
			return fmt.Sprintf("%s: nil %v, want nil %v", path, got.IsNil(), want.IsNil())
		}
		if !want.IsNil() {
			return same(got.Elem(), want.Elem(), path)
		}
	default:
		if !reflect.DeepEqual(got.Interface(), want.Interface()) {
			return fmt.Sprintf("%s: %v, want %v", path, got.Interface(), want.Interface())
		}
	}
	return ""
}

func trunc(s string) string {
	if len(s) > 60 {
		return s[:60] + "…"
	}
	return s
}

// hasUnstorable reports whether v holds a value the store documents it
// refuses: a non-zero time outside 1678-2262 in a column (a direct field of
// the entity, depth 1), a time JSON cannot write (year outside 0-9999) in a
// nested value, which the store keeps as JSON, or a NaN/Inf float.
func hasUnstorable(v reflect.Value, depth int) bool {
	jsonTimes := depth > 1
	switch v.Kind() {
	case reflect.Float32, reflect.Float64:
		return math.IsNaN(v.Float()) || math.IsInf(v.Float(), 0)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			t := v.Interface().(time.Time)
			if jsonTimes {
				// Times inside a JSON column: RFC 3339 has four-digit years.
				return t.UTC().Year() < 0 || t.UTC().Year() > 9999
			}
			return !t.IsZero() && (t.Before(minTime) || t.After(maxTime))
		}
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() && hasUnstorable(v.Field(i), depth+1) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			if hasUnstorable(v.Index(i), depth+1) {
				return true
			}
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			if hasUnstorable(k, depth+1) || hasUnstorable(v.MapIndex(k), depth+1) {
				return true
			}
		}
	case reflect.Pointer:
		return !v.IsNil() && hasUnstorable(v.Elem(), depth+1)
	}
	return false
}

type roundTrip struct {
	name string
	typ  reflect.Type
	prep func(v reflect.Value, id string) // set the key fields
	put  func(s *Store, v any) error
	get  func(s *Store, id string) (any, error)
}

var roundTrips = []roundTrip{
	{"project", reflect.TypeOf(core.Project{}), func(v reflect.Value, id string) {
		v.FieldByName("ID").SetString(id)
		v.FieldByName("Slug").SetString("slug-" + id)
	}, func(s *Store, v any) error { return s.PutProject(ctx, v.(core.Project)) },
		func(s *Store, id string) (any, error) { return s.GetProject(ctx, id) }},
	{"account", reflect.TypeOf(core.Account{}), func(v reflect.Value, id string) {
		v.FieldByName("ID").SetString(id)
		for _, name := range []string{"WorkedSince", "WorkedModel", "ModelsKnown"} { // only in reports
			v.FieldByName("Usage").FieldByName(name).SetZero()
		}
		v.FieldByName("Size").SetFloat(0) // filled in by the pool, not stored
	},
		func(s *Store, v any) error { return s.PutAccount(ctx, v.(core.Account)) },
		func(s *Store, id string) (any, error) { return s.GetAccount(ctx, id) }},
	{"session", reflect.TypeOf(core.Session{}), func(v reflect.Value, id string) {
		v.FieldByName("ID").SetString(id)
		v.FieldByName("Quiet").SetBool(false)        // only on the bus
		v.FieldByName("WaitsForRoom").SetBool(false) // filled in by the manager, not stored
		v.FieldByName("WaitsForDisk").SetBool(false) // as well
		v.FieldByName("Packed").SetBool(false)       // as well
		v.FieldByName("For").SetString("")           // filled in by the API, not stored
	},
		func(s *Store, v any) error { return s.PutSession(ctx, v.(core.Session)) },
		func(s *Store, id string) (any, error) { return s.GetSession(ctx, id) }},
	{"node", reflect.TypeOf(core.Node{}), func(v reflect.Value, id string) { v.FieldByName("ID").SetString(id) },
		func(s *Store, v any) error { return s.PutNode(ctx, v.(core.Node)) },
		func(s *Store, id string) (any, error) { return s.GetNode(ctx, id) }},
	{"job", reflect.TypeOf(core.Job{}), func(v reflect.Value, id string) { v.FieldByName("ID").SetString(id) },
		func(s *Store, v any) error { return s.PutJob(ctx, v.(core.Job)) },
		func(s *Store, id string) (any, error) { return s.GetJob(ctx, id) }},
	{"question", reflect.TypeOf(core.Question{}), func(v reflect.Value, id string) { v.FieldByName("ID").SetString(id) },
		func(s *Store, v any) error { return s.PutQuestion(ctx, v.(core.Question)) },
		func(s *Store, id string) (any, error) { return s.GetQuestion(ctx, id) }},
	{"idea", reflect.TypeOf(core.Idea{}), func(v reflect.Value, id string) { v.FieldByName("ID").SetString(id) },
		func(s *Store, v any) error { return s.PutIdea(ctx, v.(core.Idea)) },
		func(s *Store, id string) (any, error) { return s.GetIdea(ctx, id) }},
}

// Every type round-trips arbitrary strings, extreme numbers and times, or is
// refused as a whole when it holds something documented as unstorable.
func TestRoundTripHostileValuesProp(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		r := rand.New(rand.NewSource(1))
		failures := map[string]int{}
		for i := 0; i < 300; i++ {
			for _, rt := range roundTrips {
				id := fmt.Sprintf("%s-%d", rt.name, i)
				v := reflect.New(rt.typ).Elem()
				fill(v, r, 0)
				rt.prep(v, id)
				err := rt.put(s, v.Interface())
				if hasUnstorable(v, 0) {
					if err == nil {
						t.Fatalf("%s with an unstorable value was accepted: %+v", rt.name, v.Interface())
					}
					if _, gerr := rt.get(s, id); !errors.Is(gerr, core.ErrNotFound) {
						t.Fatalf("%s refused but something was stored: %v", rt.name, gerr)
					}
					continue
				}
				if err != nil {
					failures[rt.name+": "+err.Error()]++
					continue
				}
				got, err := rt.get(s, id)
				if err != nil {
					t.Fatalf("%s: get after put: %v", rt.name, err)
				}
				if d := same(reflect.ValueOf(got), v, rt.name); d != "" {
					t.Fatalf("round trip: %s", d)
				}
			}
		}
		for msg, n := range failures {
			t.Errorf("%d× put failed for a storable value: %s", n, trunc(msg))
		}
	})
}

func FuzzKV(f *testing.F) {
	f.Add("ns", "key", []byte("v"))
	f.Add("", "", []byte(nil))
	f.Add("a\x00b", "\xff", []byte{0, 1, 2})
	f.Add("%", "_", []byte("%"))
	f.Add("discord", "q:o:1", []byte(strings.Repeat("x", 100000)))
	var once sync.Once
	var s *Store
	f.Fuzz(func(t *testing.T, ns, key string, value []byte) {
		once.Do(func() {
			var err error
			if s, err = Open(":memory:"); err != nil {
				panic(err)
			}
		})
		if err := s.KVPut(ctx, ns, key, value); err != nil {
			t.Fatalf("KVPut(%q, %q): %v", ns, key, err)
		}
		got, err := s.KVGet(ctx, ns, key)
		if err != nil || string(got) != string(value) {
			t.Fatalf("KVGet(%q, %q) = %q, %v; want %q", ns, key, got, err, value)
		}
		all, err := s.KVList(ctx, ns)
		if err != nil {
			t.Fatal(err)
		}
		if v, ok := all[key]; !ok || string(v) != string(value) {
			t.Fatalf("KVList(%q) misses %q", ns, key)
		}
		// A namespace that is a prefix or LIKE pattern of another sees
		// nothing of it.
		for _, other := range []string{ns + "x", "%", "_", ns[:len(ns)/2]} {
			if other == ns {
				continue
			}
			o, err := s.KVList(ctx, other)
			if err != nil {
				t.Fatal(err)
			}
			if v, ok := o[key]; ok && string(v) == string(value) {
				if _, gerr := s.KVGet(ctx, other, key); gerr != nil {
					t.Fatalf("KVList(%q) returns a key of namespace %q", other, ns)
				}
			}
		}
		if err := s.KVDelete(ctx, ns, key); err != nil {
			t.Fatal(err)
		}
		if _, err := s.KVGet(ctx, ns, key); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("after delete: %v", err)
		}
	})
}

// Seq stays strictly increasing per session, without reuse, while appends,
// prunes, reads and deletes of other sessions run concurrently.
func TestEventSeqUnderConcurrentPruneProp(t *testing.T) {
	both(t, func(t *testing.T, s *Store) {
		const sessions = 3
		for i := 0; i < sessions; i++ {
			if err := s.PutSession(ctx, core.Session{ID: fmt.Sprint("s", i)}); err != nil {
				t.Fatal(err)
			}
		}
		var wg sync.WaitGroup
		errs := make(chan error, 100)
		stop := make(chan struct{})
		var mu sync.Mutex
		last := map[string]int64{}
		for i := 0; i < sessions; i++ {
			for w := 0; w < 3; w++ {
				wg.Add(1)
				go func(sid string, w int) {
					defer wg.Done()
					r := rand.New(rand.NewSource(int64(w)))
					for n := 0; n < 80; n++ {
						kind := []core.EventKind{core.EventAssistant, core.EventToolUse, core.EventToolResult, core.EventUser}[r.Intn(4)]
						tm := time.Now().Add(-time.Duration(r.Intn(3)) * time.Hour)
						e, err := s.AppendEvent(ctx, core.Event{SessionID: sid, Kind: kind, Time: tm, Data: json.RawMessage(`{}`)})
						if err != nil {
							errs <- err
							return
						}
						mu.Lock()
						if e.Seq > last[sid] {
							last[sid] = e.Seq
						}
						mu.Unlock()
					}
				}(fmt.Sprint("s", i), w)
			}
		}
		// Pruner and a session that is created, filled and deleted again.
		wg.Add(2)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := s.PruneEvents(ctx, time.Now(), core.EventToolUse, core.EventToolResult, core.EventAssistant); err != nil {
					errs <- err
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for n := 0; n < 30; n++ {
				id := fmt.Sprint("tmp", n)
				if err := s.PutSession(ctx, core.Session{ID: id}); err != nil {
					errs <- err
					return
				}
				s.AppendEvent(ctx, core.Event{SessionID: id, Kind: core.EventUser})
				if err := s.DeleteSession(ctx, id); err != nil {
					errs <- err
					return
				}
			}
		}()
		// Readers watch Seq only ever grow in what they see at the tail.
		seen := map[string]int64{}
		for n := 0; n < 200; n++ {
			for i := 0; i < sessions; i++ {
				sid := fmt.Sprint("s", i)
				evs, err := s.TailEvents(ctx, sid, 0, 1)
				if err != nil {
					t.Fatal(err)
				}
				if len(evs) == 1 {
					if evs[0].Seq < seen[sid] {
						t.Fatalf("%s: tail Seq went back from %d to %d", sid, seen[sid], evs[0].Seq)
					}
					seen[sid] = evs[0].Seq
				}
			}
		}
		// Let the writers finish, then stop the pruner.
		waitWriters := make(chan struct{})
		go func() {
			for {
				mu.Lock()
				done := true
				for i := 0; i < sessions; i++ {
					if last[fmt.Sprint("s", i)] < 3*80 {
						done = false
					}
				}
				mu.Unlock()
				if done {
					close(waitWriters)
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		select {
		case <-waitWriters:
		case err := <-errs:
			t.Fatal(err)
		case <-time.After(60 * time.Second):
			t.Fatal("writers did not finish")
		}
		close(stop)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		for i := 0; i < sessions; i++ {
			sid := fmt.Sprint("s", i)
			// 240 appends, Seqs 1..240 handed out once each: the last
			// is 240 and is still stored (the newest is never pruned).
			evs, err := s.TailEvents(ctx, sid, 0, 1)
			if err != nil || len(evs) != 1 || evs[0].Seq != 3*80 {
				t.Fatalf("%s: tail %+v %v, want Seq %d", sid, evs, err, 3*80)
			}
			all, err := s.ListEvents(ctx, sid, 0, MaxLimit)
			if err != nil {
				t.Fatal(err)
			}
			for j := 1; j < len(all); j++ {
				if all[j].Seq <= all[j-1].Seq {
					t.Fatalf("%s: Seq not increasing at %d", sid, j)
				}
			}
		}
	})
}

// Finding: core.Job.Detail (why a job is queued, why it could not run, that
// its node was lost) has no column, so PutJob drops it and every job read
// back from the store, e.g. after a restart or in the job history, has lost
// its explanation.
func TestFindingJobDetailNotStored(t *testing.T) {
	s := openMem(t)
	j := core.Job{ID: "j1", State: core.JobFailed, Detail: "no node has a GPU"}
	if err := s.PutJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetJob(ctx, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Detail != j.Detail {
		t.Fatalf("Detail %q, want %q", got.Detail, j.Detail)
	}
}
