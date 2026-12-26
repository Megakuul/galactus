package clusteragent

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// sim is a cluster in one process: real agents with real files, on a clock that
// the test moves, a network that it cuts and machines that it switches off.
type sim struct {
	t     testing.TB
	at    time.Duration
	nodes map[string]*simNode
	order []string
	cut   map[string]bool // "a>b": nothing gets from a to b
	seq   int64
	// writes counts what db wrote; every machine that runs it does that.
	writes  int
	sending func(ctx context.Context, id string) error // before a copy goes out
}

type simNode struct {
	*Node
	s    *sim
	id   string
	dirs Dirs
	off  bool
	runs map[string]bool
	// froze is set while the data must not change.
	froze map[string]bool
	// onFreeze is what a test does just before.
	onFreeze func()
	// serves is the Caddyfile that the proxy goes by; it does not take another
	// one while it is starting.
	serves   string
	starting int
}

var errAway = errors.New("no route to host")

func newSim(t testing.TB, ids ...string) *sim {
	s := &sim{t: t, at: time.Hour, nodes: map[string]*simNode{}, order: ids, cut: map[string]bool{}, seq: 1}
	for _, id := range ids {
		root := filepath.Join(t.TempDir(), id)
		n := &simNode{s: s, id: id, runs: map[string]bool{}, froze: map[string]bool{}, dirs: Dirs{Agent: root + "/agent", Run: root + "/run", Units: root + "/units",
			State: root + "/state", Proxy: root + "/Caddyfile", Backups: root + "/backups", Secrets: root + "/secrets"}}
		for _, d := range []string{n.dirs.Units, n.dirs.State, root + "/store"} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		s.nodes[id] = n
		n.start()
	}
	return s
}

// start is a boot, or a start of the agent alone.
func (n *simNode) start() {
	n.s.t.Helper()
	var err error
	n.Node, err = New(n.dirs, n, n, DefaultTiming(), func() time.Duration { return n.s.at }, func() time.Time { return time.Unix(1e9, 0).Add(n.s.at) }, slog.New(slog.DiscardHandler))
	if err != nil {
		n.s.t.Fatal(err)
	}
	n.pause = time.Hour
	n.Room = func(string) (int64, int64, error) { return 100 << 30, 200 << 30, nil }
}

func (s *sim) crash(id string) {
	n := s.nodes[id]
	n.off, n.runs, n.froze = true, map[string]bool{}, map[string]bool{}
	_ = os.RemoveAll(n.dirs.Run)
}

func (s *sim) boot(id string) {
	n := s.nodes[id]
	n.off = false
	n.start()
	// The proxy reads its file early and takes a while to start.
	b, _ := os.ReadFile(n.dirs.Proxy)
	n.serves, n.starting = string(b), 2
	// systemd starts what may start.
	units, _ := filepath.Glob(filepath.Join(n.dirs.Units, "multi-user.target.wants", "*.service"))
	for _, u := range units {
		_ = n.Start(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(u), unitPrefix), ".service"))
	}
}

// --------------------------------------------------------------------- Host

func (n *simNode) Active(id string) bool { return n.runs[id] }

func (n *simNode) Start(id string) error {
	if _, err := os.Stat(n.unit(id)); err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(n.dirs.Units, unitPrefix+id+".service.d", "lease.conf"))
	if err == nil {
		_, cond, _ := strings.Cut(strings.TrimSpace(string(b)), "ConditionPathExists=")
		path, not := strings.CutPrefix(cond, "!")
		if _, err := os.Stat(path); (err == nil) == not {
			n.runs[id] = false
			return nil // as systemd: skipped, and no error
		}
	}
	n.runs[id] = true
	return nil
}

func (n *simNode) Stop(id string, _ time.Duration) error { n.runs[id] = false; return nil }
func (n *simNode) Freeze(id string) error {
	if n.onFreeze != nil {
		n.onFreeze()
	}
	n.froze[id] = true
	return nil
}
func (n *simNode) Thaw(id string) error { n.froze[id] = false; return nil }
func (n *simNode) Reload() error        { return nil }
func (n *simNode) ReloadProxy() error {
	if n.starting > 0 {
		n.starting--
		return errors.New("still starting")
	}
	b, err := os.ReadFile(n.dirs.Proxy)
	n.serves = string(b)
	return err
}

// -------------------------------------------------------------------- Peers

func (n *simNode) state(id string) known {
	n.mu.Lock()
	defer n.mu.Unlock()
	return *n.now[id]
}

func (n *simNode) reach(m Machine) (*simNode, error) {
	to := n.s.nodes[m.ID]
	if n.off || to.off || n.s.cut[n.id+">"+m.ID] {
		return nil, errAway
	}
	return to, nil
}

func (n *simNode) Call(_ context.Context, m Machine, what string, in, out any) error {
	to, err := n.reach(m)
	if err != nil {
		return err
	}
	var r any
	switch what {
	case "beat":
		r = to.onBeat(in.(beat))
	case "vote":
		r = to.onVote(in.(ballot))
	case "index":
		b := in.(ballot)
		if r, err = to.indexOf(b.By, b.ID, b.Epoch); err != nil {
			return err
		}
	}
	if n.s.cut[m.ID+">"+n.id] {
		return errAway // it was heard; the answer is lost
	}
	b, _ := json.Marshal(r)
	return json.Unmarshal(b, out)
}

func (n *simNode) Send(ctx context.Context, m Machine, from, id string, epoch int64, body io.Reader) error {
	to, err := n.reach(m)
	if err != nil {
		return err
	}
	if n.s.sending != nil {
		if err := n.s.sending(ctx, id); err != nil {
			return err
		}
	}
	if err := to.receive(from, id, epoch, body); err != nil {
		return err
	}
	if n.s.cut[m.ID+">"+n.id] {
		return errAway
	}
	return nil
}

// ------------------------------------------------------------ the services

func (s *sim) machines() []Machine {
	var out []Machine
	for i, id := range s.order {
		out = append(out, Machine{ID: id, Name: id, Addr: fmt.Sprintf("10.87.0.%d", i+1), Public: []string{fmt.Sprintf("192.0.2.%d", i+1)}})
	}
	return out
}

func (s *sim) addr(id string) string { return fmt.Sprintf("10.87.0.%d", slices.Index(s.order, id)+1) }

// place puts a service on a machine as clusterSync does.
func (s *sim) place(id, on string, port int) {
	s.t.Helper()
	n := s.nodes[on]
	name := unitPrefix + id + ".service"
	wants := filepath.Join(n.dirs.Units, "multi-user.target.wants")
	_ = os.MkdirAll(wants, 0o755)
	_ = os.Symlink("../"+name, filepath.Join(wants, name))
	if err := os.WriteFile(filepath.Join(n.dirs.Units, name), fmt.Appendf(nil, "HOST=%s PORT=%d\n", s.addr(on), port), 0o644); err != nil {
		s.t.Fatal(err)
	}
	if err := os.MkdirAll(n.dataDir(id), 0o700); err != nil {
		s.t.Fatal(err)
	}
	for _, m := range s.nodes {
		b, _ := os.ReadFile(m.dirs.Proxy)
		if err := os.WriteFile(m.dirs.Proxy, fmt.Appendf(b, "reverse_proxy %s:%d\n", s.addr(on), port), 0o644); err != nil {
			s.t.Fatal(err)
		}
	}
	n.runs[id] = true
}

func db(epoch int64, owner, standby string, voters ...string) Service {
	return Service{ID: "db", Epoch: epoch, Owner: owner, Standby: standby, Voters: voters, Port: 20001, MemoryMB: 100, Data: true, LossSeconds: 60, AfterSeconds: 180}
}

func web(epoch int64, owner, standby string, voters ...string) Service {
	return Service{ID: "web", Epoch: epoch, Owner: owner, Standby: standby, Voters: voters, Port: 20002, MemoryMB: 100, AfterSeconds: 180}
}

// config is what a machine gets.
func (s *sim) config(id string, placed map[string]string, svcs ...Service) *Config {
	c := &Config{Seq: s.seq, Me: id, Machines: s.machines(), MemoryMB: 1000, Placed: placed}
	for _, v := range svcs {
		if v.Standby == id {
			v.StorePath = filepath.Dir(s.nodes[id].dirs.Agent) + "/store"
			v.Unit = fmt.Sprintf("HOST=%s PORT=%d WEB=%s:20002\n", s.addr(id), v.Port, s.addr("a"))
		}
		c.Services = append(c.Services, v)
	}
	return c
}

// arm tells the owners first, as the control plane does.
func (s *sim) arm(placed map[string]string, svcs ...Service) {
	s.t.Helper()
	s.seq++
	order := slices.Clone(s.order)
	slices.SortStableFunc(order, func(a, b string) int {
		own := func(id string) int {
			if slices.ContainsFunc(svcs, func(v Service) bool { return v.Owner == id }) {
				return 0
			}
			return 1
		}
		return own(a) - own(b)
	})
	for _, id := range order {
		if n := s.nodes[id]; !n.off {
			if _, err := n.Tell(Tell{Config: s.config(id, placed, svcs...)}); err != nil {
				s.t.Fatal(err)
			}
		}
	}
}

func (s *sim) running(id string) []string {
	var out []string
	for _, m := range s.order {
		if s.nodes[m].runs[id] {
			out = append(out, m)
		}
	}
	return out
}

// pass lets time go by, a second at a time. All that runs writes.
func (s *sim) pass(d time.Duration) {
	s.t.Helper()
	for end := s.at + d; s.at < end; s.at += time.Second {
		for i, id := range s.order {
			n := s.nodes[id]
			if n.off {
				continue
			}
			if n.runs["db"] {
				s.write(n)
			}
			// They do not beat at the same time.
			if (int(s.at/time.Second)+i)%5 == 0 {
				n.Tick(context.Background())
			}
			if (int(s.at/time.Second)+i)%2 == 0 {
				n.Copy(context.Background())
			}
			s.check()
		}
	}
}

func (s *sim) check() {
	s.t.Helper()
	if on := s.running("db"); len(on) > 1 {
		s.t.Fatalf("at %s db runs on %v", s.at, on)
	}
}

// write adds a line to a file and counts in another one: both have to agree in
// every copy.
func (s *sim) write(n *simNode) {
	s.t.Helper()
	if n.froze["db"] {
		s.t.Fatal("written while it is copied")
	}
	s.writes++
	dir := n.dataDir("db")
	count, _ := strconv.Atoi(s.read(n, "count"))
	f, err := os.OpenFile(filepath.Join(dir, "log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		s.t.Fatal(err)
	}
	fmt.Fprintf(f, "%d\n", count+1)
	f.Close()
	if err := os.WriteFile(filepath.Join(dir, "count"), []byte(strconv.Itoa(count+1)), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *sim) read(n *simNode, name string) string {
	b, _ := os.ReadFile(filepath.Join(n.dataDir("db"), name))
	return string(b)
}

// whole checks that the data of db on a machine is of one moment, and returns
// how much was written until then.
func (s *sim) whole(id string) int {
	s.t.Helper()
	count, _ := strconv.Atoi(s.read(s.nodes[id], "count"))
	if n := strings.Count(s.read(s.nodes[id], "log"), "\n"); n != count {
		s.t.Fatalf("on %s the log has %d lines and the count is %d", id, n, count)
	}
	return count
}

// ------------------------------------------------------------------- tests

func three(t testing.TB) *sim {
	s := newSim(t, "a", "b", "c")
	s.place("db", "a", 20001)
	s.place("web", "a", 20002)
	s.arm(map[string]string{"db": "a", "web": "a"}, db(1, "a", "b", "a", "b", "c"), web(1, "a", "c", "a", "b", "c"))
	return s
}

func TestTakeover(t *testing.T) {
	s := three(t)
	s.pass(5 * time.Minute)
	if on := s.running("db"); !slices.Equal(on, []string{"a"}) {
		t.Fatalf("while all is well db runs on %v", on)
	}
	if at := s.nodes["a"].now["db"]; at.copyError != "" || time.Unix(1e9, 0).Add(s.at).Sub(at.copyAt) > 30*time.Second {
		t.Fatalf("the copy: %+v", at)
	}
	had := s.whole("a")
	s.crash("a")
	s.pass(170 * time.Second)
	if on := s.running("db"); len(on) != 0 {
		t.Fatalf("too early on %v", on)
	}
	s.pass(40 * time.Second)
	if db, web := s.running("db"), s.running("web"); !slices.Equal(db, []string{"b"}) || !slices.Equal(web, []string{"c"}) {
		t.Fatalf("db on %v, web on %v; %+v", db, web, s.nodes["b"].now["db"])
	}
	s.pass(time.Second)
	st, _ := s.nodes["c"].Tell(Tell{})
	if v := st.Services["db"].Taken; v == nil || v.By != "b" || v.Epoch != 1 {
		t.Fatalf("c does not know: %+v", st)
	}
	if n := s.whole("b"); n > had+45 || n < had-60 {
		t.Errorf("a had written %d, b has %d", had, n)
	}
	// Requests go to the new places, and so does what the services know.
	for _, id := range []string{"b", "c"} {
		b, _ := os.ReadFile(s.nodes[id].dirs.Proxy)
		if string(b) != "reverse_proxy 10.87.0.2:20001\nreverse_proxy 10.87.0.3:20002\n" {
			t.Errorf("proxy of %s:\n%s", id, b)
		}
	}
	if b, _ := os.ReadFile(s.nodes["b"].unit("db")); string(b) != "HOST=10.87.0.2 PORT=20001 WEB=10.87.0.3:20002\n" {
		t.Errorf("unit: %s", b)
	}

	// The dead one comes back while the control plane is away.
	backup := filepath.Join(s.nodes["a"].dirs.Backups, "db", "backup.env")
	_ = os.MkdirAll(filepath.Dir(backup), 0o755)
	_ = os.WriteFile(backup, nil, 0o600)
	was := s.whole("b")
	s.boot("a")
	if s.nodes["a"].runs["db"] {
		t.Fatal("db starts with the boot")
	}
	s.pass(time.Minute)
	if db, web := s.running("db"), s.running("web"); !slices.Equal(db, []string{"b"}) || !slices.Equal(web, []string{"c"}) {
		t.Fatalf("db on %v, web on %v", db, web)
	}
	if b, _ := os.ReadFile(s.nodes["a"].dirs.Proxy); !strings.Contains(string(b), "10.87.0.2:20001") {
		t.Errorf("a sends requests to its old copy:\n%s", b)
	} else if got := s.nodes["a"].serves; got != string(b) {
		t.Errorf("the proxy of a goes by what was there when it started:\n%s", got)
	}
	if _, err := os.Stat(backup); err == nil {
		t.Error("a goes on with backups of its old data")
	}
	if n := s.whole("b"); n <= was {
		t.Errorf("b had %d, and has %d", was, n)
	}
	if n := s.whole("a"); n != had {
		t.Errorf("the data that a had was changed: %d, not %d", n, had)
	}
	// Also after the next boot.
	s.crash("a")
	s.boot("a")
	s.pass(5 * time.Minute)
	if on := s.running("db"); !slices.Equal(on, []string{"b"}) {
		t.Fatalf("db on %v", on)
	}

	// The control plane is back: b is the owner, a the standby.
	s.arm(map[string]string{"db": "b", "web": "c"}, db(2, "b", "a", "a", "b", "c"))
	s.pass(2 * time.Minute)
	if on := s.running("db"); !slices.Equal(on, []string{"b"}) || s.nodes["b"].now["db"].copyError != "" {
		t.Fatalf("db on %v, %+v", on, s.nodes["b"].now["db"])
	}
	_ = os.Remove(s.nodes["a"].unit("db")) // clusterSync did
	n := s.whole("b")
	s.crash("b")
	s.pass(4 * time.Minute)
	if on := s.running("db"); !slices.Equal(on, []string{"a"}) {
		t.Fatalf("db on %v, %+v", on, s.nodes["a"].now["db"])
	}
	if got := s.whole("a"); got < n-30 {
		t.Errorf("a goes on with %d of %d", got, n)
	}
}

// A server that is only cut off stops its copy before another one starts it.
func TestCutOff(t *testing.T) {
	s := three(t)
	s.pass(2 * time.Minute)
	for _, o := range []string{"b", "c"} {
		s.cut["a>"+o], s.cut[o+">a"] = true, true
	}
	s.pass(80 * time.Second)
	if on := s.running("db"); !slices.Equal(on, []string{"a"}) {
		t.Fatalf("db on %v", on)
	}
	s.pass(20 * time.Second)
	if on := s.running("db"); len(on) != 0 {
		t.Fatalf("a goes on without the others: %v", on)
	}
	if !s.nodes["a"].runs["web"] {
		t.Error("what has no data need not stop")
	}
	s.pass(2 * time.Minute)
	if on := s.running("db"); !slices.Equal(on, []string{"b"}) {
		t.Fatalf("db on %v", on)
	}
	clear(s.cut)
	s.pass(time.Minute)
	if db, web := s.running("db"), s.running("web"); !slices.Equal(db, []string{"b"}) || !slices.Equal(web, []string{"c"}) {
		t.Fatalf("db on %v, web on %v", db, web)
	}
}

// It comes back before anybody took over: nothing moves.
func TestShortCut(t *testing.T) {
	s := three(t)
	s.pass(time.Minute)
	for _, o := range []string{"b", "c"} {
		s.cut["a>"+o] = true
	}
	s.pass(150 * time.Second)
	if on := s.running("db"); len(on) != 0 {
		t.Fatalf("db on %v", on)
	}
	clear(s.cut)
	s.pass(time.Minute)
	if on := s.running("db"); !slices.Equal(on, []string{"a"}) {
		t.Fatalf("db on %v", on)
	}
}

// One of the others gone, or the control plane, stops nothing.
func TestOneAway(t *testing.T) {
	for _, gone := range []string{"b", "c"} {
		s := three(t)
		s.pass(time.Minute)
		s.crash(gone)
		s.pass(time.Hour)
		if on := s.running("db"); !slices.Equal(on, []string{"a"}) {
			t.Fatalf("without %s db runs on %v", gone, on)
		}
	}
}

func TestRestartOfAgent(t *testing.T) {
	s := three(t)
	s.pass(time.Minute)
	s.nodes["a"].froze["db"] = true // it was killed in the middle of a copy
	s.nodes["a"].start()
	if s.nodes["a"].froze["db"] || !s.nodes["a"].runs["db"] {
		t.Fatal("db stands still")
	}
	s.pass(time.Minute)
	if on := s.running("db"); !slices.Equal(on, []string{"a"}) {
		t.Fatalf("db on %v", on)
	}
	// It does not get a new lease by starting again.
	for _, o := range []string{"b", "c"} {
		s.cut["a>"+o] = true
	}
	for range 11 {
		s.pass(10 * time.Second)
		s.nodes["a"].start()
	}
	s.pass(10 * time.Second)
	if on := s.running("db"); len(on) != 0 {
		t.Fatalf("db on %v", on)
	}
}

func TestTooOldACopy(t *testing.T) {
	s := three(t)
	s.pass(time.Minute)
	b := s.nodes["b"]
	journal := b.copyDir("db")
	s.cut["a>b"] = true // copies do not arrive; c still hears a
	s.pass(5 * time.Minute)
	if on := s.running("db"); !slices.Equal(on, []string{"a"}) {
		t.Fatalf("db on %v", on)
	}
	if e := s.nodes["a"].now["db"].copyError; !strings.Contains(e, "b: no route") {
		t.Errorf("copy error %q", e)
	}
	// b hears it again for a moment, and then it dies before a copy was made.
	b.now["db"].heard = s.at
	s.crash("a")
	s.pass(10 * time.Minute)
	if on := s.running("db"); len(on) != 0 {
		t.Fatalf("db starts with old data on %v", on)
	}
	if why := b.now["db"].why; !strings.Contains(why, "more than you allowed") {
		t.Errorf("why: %q", why)
	}
	if b.kept["db"].Voted != 0 || s.nodes["c"].kept["db"].Voted != 0 {
		t.Error("somebody voted for nothing")
	}
	if _, err := os.Stat(journal); err != nil {
		t.Error("the copy is gone")
	}
}

func TestNoRoom(t *testing.T) {
	s := three(t)
	s.nodes["b"].cfg.UsedMB = 950
	s.pass(time.Minute)
	s.crash("a")
	s.pass(10 * time.Minute)
	if on := s.running("db"); len(on) != 0 || !strings.Contains(s.nodes["b"].now["db"].why, "50 MB left") {
		t.Fatalf("db on %v: %s", on, s.nodes["b"].now["db"].why)
	}
}

// The control plane ends an epoch: then nobody takes over in it.
func TestClose(t *testing.T) {
	s := three(t)
	s.pass(time.Minute)
	for _, id := range []string{"b", "c"} {
		st, err := s.nodes[id].Tell(Tell{Close: []Ref{{"db", 1}}})
		if err != nil || st.Services["db"].Closed != 1 {
			t.Fatalf("%+v %v", st, err)
		}
	}
	s.crash("a")
	s.pass(time.Hour)
	if on := s.running("db"); len(on) != 0 {
		t.Fatalf("db on %v", on)
	}
	if on := s.running("web"); !slices.Equal(on, []string{"c"}) {
		t.Errorf("web on %v", on)
	}
}

// Two servers cannot tell which of them is cut off: the control plane is the
// third to ask.
func TestTwoServers(t *testing.T) {
	arm := func() *sim {
		s := newSim(t, "a", "b")
		s.place("db", "a", 20001)
		s.arm(map[string]string{"db": "a"}, db(1, "a", "b", "a", "b", Control))
		s.pass(time.Minute)
		return s
	}
	s := arm()
	s.crash("a")
	s.pass(10 * time.Minute)
	if on := s.running("db"); len(on) != 0 {
		t.Fatalf("db on %v without the control plane", on)
	}
	if _, err := s.nodes["b"].Tell(Tell{Votes: []Ref{{"db", 1}}}); err != nil {
		t.Fatal(err)
	}
	s.pass(10 * time.Second)
	if on := s.running("db"); !slices.Equal(on, []string{"b"}) {
		t.Fatalf("db on %v: %s", on, s.nodes["b"].now["db"].why)
	}

	s = arm()
	s.crash("b") // a is alone, but the control plane answers it
	for range 20 {
		st, _ := s.nodes["a"].Tell(Tell{})
		s.pass(30 * time.Second)
		if _, err := s.nodes["a"].Tell(Tell{Grants: []Ref{{"db", 1}}, Boot: st.Boot, Clock: st.Clock}); err != nil {
			t.Fatal(err)
		}
	}
	if on := s.running("db"); !slices.Equal(on, []string{"a"}) {
		t.Fatalf("db on %v", on)
	}
	s.pass(2 * time.Minute)
	if on := s.running("db"); len(on) != 0 {
		t.Fatalf("db on %v, although nobody answers", on)
	}
}

// Whatever happens to the machines, the network and the agents: db never runs
// twice, and what it goes on with is the data of one moment. After a change of
// the rules run more of it: GALACTUS_CHAOS=300.
func TestChaos(t *testing.T) {
	runs := 15
	if testing.Short() {
		runs = 5
	}
	if n, err := strconv.Atoi(os.Getenv("GALACTUS_CHAOS")); err == nil {
		runs = n
	}
	for seed := range runs {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(uint64(seed), 1))
			s := three(t)
			took := 0
			owner, standby, epoch := "a", "b", int64(1)
			for range 40 {
				id := s.order[r.IntN(3)]
				n := s.nodes[id]
				switch k := r.IntN(10); {
				case k < 3 && !n.off:
					s.crash(id)
				case k < 5 && n.off:
					s.boot(id)
				case k < 7:
					o := s.order[r.IntN(3)]
					s.cut[id+">"+o] = !s.cut[id+">"+o]
				case k == 7 && !n.off:
					n.start()
				case k == 8:
					clear(s.cut)
				case k == 9:
					// The control plane looks: all have to answer, as in deploy.
					if s.nodes["a"].off || s.nodes["b"].off || s.nodes["c"].off {
						break
					}
					st, err := s.nodes[standby].Tell(Tell{Close: []Ref{{"db", epoch}}})
					if err != nil {
						t.Fatal(err)
					}
					if st.Services["db"].Taken != nil {
						owner, standby = standby, owner
						took++
						// clusterSync takes it off the old machine, and leaves it here.
						_ = os.Remove(s.nodes[standby].unit("db"))
						s.nodes[standby].runs["db"] = false
					}
					epoch++
					s.arm(map[string]string{"db": owner, "web": "a"}, db(epoch, owner, standby, "a", "b", "c"))
				}
				s.pass(time.Duration(10+r.IntN(150)) * time.Second)
				if on := s.running("db"); len(on) == 1 {
					s.whole(on[0])
				}
			}
		})
	}
}

// ------------------------------------------------------------------- copies

func TestCopy(t *testing.T) {
	s := three(t)
	a, b := s.nodes["a"], s.nodes["b"]
	dir := a.dataDir("db")
	write := func(name string, data []byte) {
		t.Helper()
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o750)
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	big := make([]byte, 5*copyBlock+123)
	for i := range big {
		big[i] = byte(i * 7 / 3)
	}
	same := func(what string) {
		t.Helper()
		s.at += time.Minute
		a.Copy(context.Background())
		if e := a.now["db"].copyError; e != "" {
			t.Fatalf("%s: %s", what, e)
		}
		list := func(dir string) string {
			var out strings.Builder
			if err := walk(dir, func(root *os.Root, e entry) error {
				data, _ := root.ReadFile(e.Path)
				if e.dir() {
					data = nil
				}
				fmt.Fprintf(&out, "%s %o %d %s %x\n", e.Path, e.Mode, e.Size, e.Link, sumOf(data))
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			return out.String()
		}
		if x, y := list(dir), list(b.copyDir("db", "data")); x != y {
			t.Fatalf("%s:\n%s\nis there as\n%s", what, x, y)
		}
	}
	write("big", big)
	if runtime.GOOS == "linux" { // others refuse such names
		write("caf\xe9/men\xfc \xff.txt", []byte("Latin-1"))
	}
	write("sub/deep/x", []byte("x"))
	write("empty", nil)
	_ = os.Symlink("/etc/passwd", filepath.Join(dir, "link"))
	hole, _ := os.Create(filepath.Join(dir, "hole"))
	_ = hole.Truncate(3 * copyBlock)
	hole.Close()
	same("the first one")
	big[2*copyBlock+5]++
	write("big", big)
	same("a changed block")
	write("big", big[:copyBlock+10])
	same("a shorter file")
	write("big", append(slices.Clone(big[:copyBlock+10]), make([]byte, 2*copyBlock)...))
	same("longer again, with zeros")
	_ = os.RemoveAll(filepath.Join(dir, "sub"))
	write("sub", []byte("a file where a directory was"))
	_ = os.Remove(filepath.Join(dir, "link"))
	_ = os.Mkdir(filepath.Join(dir, "link"), 0o700)
	write("link/y", []byte("y"))
	same("other kinds")
	_ = os.Chmod(filepath.Join(dir, "big"), 0o600)
	same("another mode")
	// The service writes until the moment it is held.
	a.onFreeze = func() {
		write("late", []byte("just before"))
		_ = os.Remove(filepath.Join(dir, "empty"))
		write("big", big)
	}
	write("early", []byte("x"))
	same("changes meanwhile")
	a.onFreeze = nil
	same("nothing")

	// Neither side knows what the other has after a restart.
	a.start()
	b.start()
	write("big", big[1:])
	if runtime.GOOS == "linux" {
		// Files whose names only differ in what is not UTF-8.
		write("z\xff", bytes.Repeat([]byte("z"), copyBlock+5))
		write("z\ufffd", []byte("another"))
		_ = os.Symlink("to\xff", filepath.Join(dir, "link\xff"))
	}
	same("after a restart")
	if runtime.GOOS == "linux" {
		a.start()
		_ = os.RemoveAll(filepath.Join(dir, "caf\xe9"))
		write("z\xff", make([]byte, copyBlock+5))
		write("z\ufffd", []byte("changed"))
		same("such names after a restart")
	}
	// The answer gets lost.
	s.cut["b>a"] = true
	write("big", big[2:])
	s.at += time.Minute
	a.Copy(context.Background())
	if a.now["db"].copyError == "" {
		t.Fatal("no error")
	}
	delete(s.cut, "b>a")
	write("early", []byte("y"))
	same("after a lost answer")
}

// A copy leaves room for what else lives on the disk of the standby.
func TestCopyNeedsRoom(t *testing.T) {
	s := three(t)
	a, b := s.nodes["a"], s.nodes["b"]
	s.write(a)
	b.Room = func(string) (int64, int64, error) { return 9 << 30, 200 << 30, nil }
	a.Copy(context.Background())
	if e := a.now["db"].copyError; !strings.Contains(e, "not enough space") {
		t.Fatalf("copy error %q", e)
	}
	if left, _ := filepath.Glob(b.copyDir("db", newJournal)); len(left) > 0 || b.copyMeta("db").ID != "" {
		t.Errorf("left behind: %v", left)
	}
	b.Room = func(string) (int64, int64, error) { return 11 << 30, 200 << 30, nil }
	s.at += time.Minute
	a.Copy(context.Background())
	if e := a.now["db"].copyError; e != "" || b.copyMeta("db").ID == "" {
		t.Errorf("with room: %q", e)
	}
}

// Reading what changes all the time takes longer than the service may stand
// still: then it is not held at all, and not tried again soon.
func TestCopyTooBusy(t *testing.T) {
	s := three(t)
	a := s.nodes["a"]
	s.write(a)
	held := 0
	a.onFreeze = func() { held++ }
	a.pause = 0
	for i := range 3 {
		a.Copy(context.Background())
		if e := a.now["db"].copyError; !strings.Contains(e, "change all the time") || !strings.Contains(e, "the biggest is") || held != 0 {
			t.Fatalf("held %d times, %q", held, e)
		}
		if next, want := a.senders["db"].next-s.at, tooBusyMin<<i; next != want {
			t.Errorf("tried again after %s, not %s", next, want)
		}
		s.at = a.senders["db"].next
		s.write(a)
	}
	// Another reason: soon after a second, less often after minutes, and not
	// after hours when its cause may long be gone.
	s.sending = func(context.Context, string) error { return errors.New("its disk is full") }
	a.pause = time.Hour
	a.Copy(context.Background())
	if d := a.senders["db"].next - s.at; d > time.Minute {
		t.Errorf("after a quick failure it waits for %s", d)
	}
	s.sending = func(context.Context, string) error { s.at += 5 * time.Minute; return errors.New("its disk is full") }
	var pauses []time.Duration
	for range 4 {
		s.at = a.senders["db"].next
		a.Copy(context.Background())
		pauses = append(pauses, a.senders["db"].next-s.at)
	}
	if want := []time.Duration{20 * time.Minute, failedMost, failedMost, failedMost}; !slices.Equal(pauses, want) {
		t.Errorf("after five minutes for nothing it waits for %s", pauses)
	}
	s.sending, s.at, held = nil, a.senders["db"].next, 0
	a.Copy(context.Background())
	if e := a.now["db"].copyError; e != "" || held != 1 || a.senders["db"].busy != 0 {
		t.Errorf("when it is calm again: held %d times, %q", held, e)
	}
}

// A copy that nobody waits for any more is given up, and does not keep the next
// one from beginning.
func TestCopyIsGivenUp(t *testing.T) {
	for _, c := range []struct {
		why  string
		what func(s *sim)
	}{
		{"stopped answering", func(s *sim) { s.at += 2 * time.Minute }},
		{"changed something", func(s *sim) {
			s.arm(map[string]string{"db": "a", "web": "a"}, db(2, "a", "b", "a", "b", "c"), web(1, "a", "c", "a", "b", "c"))
		}},
	} {
		s := three(t)
		a := s.nodes["a"]
		s.write(a)
		sending, ended := make(chan struct{}), make(chan error, 1)
		s.sending = func(ctx context.Context, _ string) error {
			close(sending)
			<-ctx.Done()
			ended <- context.Cause(ctx)
			return context.Cause(ctx)
		}
		first := a.startCopies(context.Background())
		<-sending
		a.startCopies(context.Background())
		select {
		case err := <-ended:
			t.Fatalf("%s: given up while all is well: %v", c.why, err)
		case <-time.After(20 * time.Millisecond):
		}
		a.mu.Lock()
		at := s.at
		a.mu.Unlock()
		c.what(s)
		a.startCopies(context.Background())
		first.Wait()
		if err := <-ended; err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", c.why, err)
		}
		a.mu.Lock()
		if len(a.copying) != 0 {
			t.Errorf("%s: still under way", c.why)
		}
		if took := s.at - at; took > 0 && a.senders["db"].next < s.at+2*took {
			t.Errorf("%s: tried again %s after one that took %s", c.why, a.senders["db"].next-s.at, took)
		}
		a.mu.Unlock()
	}
}

// Slow copies do not get older than what may be lost by waiting for the next.
func TestNextCopy(t *testing.T) {
	sec := func(n float64) time.Duration { return time.Duration(n * float64(time.Second)) }
	for _, c := range []struct {
		loss, took, paused, want float64
		whole                    bool
	}{
		{60, 0.1, 0, 20, false},
		{60, 1, 0.1, 20, false},
		{60, 5, 1, 40, false},    // held for a second: as seldom as may be
		{60, 15, 0.5, 30, false}, // and arrives after 45
		{60, 40, 0.5, 80, false}, // nothing would do
		{300, 70, 1, 160, false}, // not 280
		{300, 18, 6, 200, false},
		{300, 600, 1, 620, true}, // the first one: the next is quick
		{60, 0.1, 0, 20.1, true},
	} {
		if got := nextCopy(sec(c.loss), sec(c.took), sec(c.paused), c.whole); got != sec(c.want) {
			t.Errorf("%+v: %s", c, got)
		}
	}
	for loss := 60.0; loss < 3600; loss *= 1.7 {
		for took := 0.0; took < loss/4; took += 0.5 {
			if age := nextCopy(sec(loss), sec(took), time.Second, false) + sec(took); age > sec(loss) {
				t.Errorf("%gs a copy: %s old where %gs may be lost", took, age, loss)
			}
		}
	}
}

// A service whose copy takes long does not make those of others old.
func TestCopiesDoNotWait(t *testing.T) {
	s := three(t)
	s.place("big", "a", 20003)
	big := db(2, "a", "b", "a", "b", "c")
	big.ID, big.Port = "big", 20003
	s.arm(map[string]string{"db": "a", "web": "a", "big": "a"}, big, db(2, "a", "b", "a", "b", "c"), web(2, "a", "c", "a", "b", "c"))
	a := s.nodes["a"]
	s.write(a)
	hold := make(chan struct{})
	s.sending = func(_ context.Context, id string) error {
		if id == "big" {
			<-hold
		}
		return nil
	}
	first := a.startCopies(context.Background())
	for i := range 2 {
		deadline := time.Now().Add(20 * time.Second)
		for a.state("db").copyAt.IsZero() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if a.state("db").copyAt.IsZero() || !a.state("big").copyAt.IsZero() {
			t.Fatalf("round %d: %+v, big %+v", i, a.state("db"), a.state("big"))
		}
		if i == 0 {
			// The next one of db goes while the first of big is still under way.
			a.mu.Lock()
			s.at += time.Minute
			a.now["db"].copyAt = time.Time{}
			a.mu.Unlock()
			a.startCopies(context.Background())
		}
	}
	close(hold)
	first.Wait()
	if a.state("big").copyAt.IsZero() {
		t.Error("big was not copied in the end")
	}
}

// How long a service stands still for a copy, with a real disk and clock:
// GALACTUS_COPY_MB=1000 go test -v -run TestPause ./internal/clusteragent
//
// With GALACTUS_COPY_STILL=1 the big file does not change, but a small one
// beside it. The copies go over the connection that real agents have.
func TestPause(t *testing.T) {
	mb, _ := strconv.Atoi(os.Getenv("GALACTUS_COPY_MB"))
	if mb == 0 {
		t.Skip("GALACTUS_COPY_MB is not set")
	}
	s := three(t)
	a := s.nodes["a"]
	a.pause = pauseMost
	a.peers = wired(t, s.nodes["b"])
	f, err := os.Create(filepath.Join(a.dataDir("db"), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b := make([]byte, 1<<20)
	r := rand.New(rand.NewPCG(1, 1))
	for range mb {
		for i := 0; i < len(b); i += 8 {
			binary.LittleEndian.PutUint64(b[i:], r.Uint64())
		}
		if _, err := f.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	busy, size := f, int64(mb)<<20
	if os.Getenv("GALACTUS_COPY_STILL") != "" {
		if busy, err = os.Create(filepath.Join(a.dataDir("db"), "small")); err != nil {
			t.Fatal(err)
		}
		defer busy.Close()
		size = 1 << 20
	}
	// Something changes all the time, but while it is held.
	var held atomic.Bool
	done := make(chan struct{})
	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(done)
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			case <-time.After(200 * time.Millisecond):
			}
			if !held.Load() {
				_, _ = busy.WriteAt([]byte{byte(i)}, r.Int64N(size))
			}
		}
	})
	a.onFreeze = func() { held.Store(true) }
	for i := range 4 {
		s.at += 7 * time.Hour
		start := time.Now()
		a.Copy(context.Background())
		held.Store(false)
		t.Logf("copy %d: held for %s, all in %s %s", i, a.senders["db"].paused, time.Since(start), a.now["db"].copyError)
		time.Sleep(time.Second)
	}
}

// A copy that is cut off changes nothing, and one that was complete is carried
// out after a crash.
func TestCopyCutOff(t *testing.T) {
	s := three(t)
	a, b := s.nodes["a"], s.nodes["b"]
	s.write(a)
	a.Copy(context.Background())
	good := b.copyMeta("db")
	if good.ID == "" {
		t.Fatal(a.now["db"].copyError)
	}
	s.write(a)
	snd := a.senders["db"]
	var all strings.Builder
	if _, err := snd.write(context.Background(), &all, "next"); err != nil {
		t.Fatal(err)
	}
	for _, cut := range []int{0, 1, all.Len() / 2, all.Len() - 1} {
		if err := b.receive("a", "db", 1, strings.NewReader(all.String()[:cut])); err == nil {
			t.Fatalf("%d of %d bytes were taken", cut, all.Len())
		}
		if got := b.copyMeta("db"); got != good {
			t.Fatalf("%+v", got)
		}
	}
	// Complete, but the machine dies before it is carried out.
	if err := os.WriteFile(b.copyDir("db", "journal"), []byte(all.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(b.copyDir("db", "meta.next"), copyMeta{ID: "next", At: time.Unix(1e9, 0)}); err != nil {
		t.Fatal(err)
	}
	if err := b.useCopy("db"); err != nil {
		t.Fatal(err)
	}
	if n := s.whole("b"); n != 2 {
		t.Errorf("%d", n)
	}
	// Not from anybody else, and not when it is given up.
	for _, from := range []string{"c", "b", ""} {
		if err := b.receive(from, "db", 1, strings.NewReader(all.String())); err == nil {
			t.Errorf("taken from %q", from)
		}
	}
	b.kept["db"] = kept{Voted: 1}
	if err := b.receive("a", "db", 1, strings.NewReader(all.String())); err == nil || !strings.Contains(err.Error(), "taken the service over") {
		t.Errorf("%v", err)
	}
}

func TestPathsStayInside(t *testing.T) {
	dir := t.TempDir()
	out := t.TempDir()
	_ = os.Symlink(out, filepath.Join(dir, "way"))
	for _, p := range []string{"../x", "/x", "way/x", "a/../../x"} {
		if err := put(dir, entry{Path: p, Mode: 0o100600}); err == nil {
			t.Errorf("%s was written", p)
		}
		_ = apply(dir, record{Drop: p})
	}
	if l, _ := os.ReadDir(out); len(l) != 0 {
		t.Errorf("%v", l)
	}
}

// ---------------------------------------------------------------------- DNS

func TestDNSDuty(t *testing.T) {
	s := three(t)
	for _, n := range s.nodes {
		n.cfg.DNS = &DNS{Provider: "hetzner", Names: []string{"x.test"}}
	}
	duty := func() (who string, want []netip.Addr) {
		for _, id := range s.order {
			if s.nodes[id].off {
				continue
			}
			if _, w, ours, ok := s.nodes[id].dnsDuty(); ok {
				who += id
				want = w
				if len(ours) != 3 {
					t.Errorf("ours: %v", ours)
				}
			}
		}
		return who, want
	}
	s.pass(4 * time.Minute)
	if who, _ := duty(); who != "" {
		t.Errorf("%s, although the control plane was there just now", who)
	}
	s.pass(2 * time.Minute)
	if who, want := duty(); who != "a" || len(want) != 3 {
		t.Errorf("%s %v", who, want)
	}
	s.crash("a")
	s.pass(4 * time.Minute)
	if who, want := duty(); who != "b" || fmt.Sprint(want) != "[192.0.2.2 192.0.2.3]" {
		t.Errorf("%s %v", who, want)
	}
	// One that sees nobody else changes nothing.
	s.cut["b>c"], s.cut["c>b"] = true, true
	s.pass(4 * time.Minute)
	if who, _ := duty(); who != "" {
		t.Errorf("%s decides alone", who)
	}
}
