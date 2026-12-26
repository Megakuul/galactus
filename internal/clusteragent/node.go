package clusteragent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Dirs are the places on a machine; tests have others.
type Dirs struct {
	Agent string // what the agent keeps
	Run   string // gone after a boot
	Units string // the units of services, internal/deploy clusterUnits
	State string // their data, internal/deploy clusterState
	Proxy string // the Caddyfile
	Root  string // before the paths of packages, only in tests
	// Backups has a directory per service with the scheduled backup.
	Backups string
	// Secrets has a file per service, internal/deploy secretFile.
	Secrets string
}

func DefaultDirs() Dirs {
	return Dirs{
		Agent: "/var/lib/galactus-cluster/agent", Run: "/run/galactus-cluster-agent",
		Units: "/etc/systemd/system.control", State: "/var/lib/private",
		Proxy: "/var/lib/galactus-cluster/Caddyfile", Backups: "/var/lib/galactus-deploy/projects",
		Secrets: "/var/lib/galactus-cluster/secrets",
	}
}

// Host is what the agent does with the services of its machine.
type Host interface {
	Active(id string) bool
	// Start also starts one that is running, with a new unit, again.
	Start(id string) error
	// Stop returns at once; the service is killed after grace.
	Stop(id string, grace time.Duration) error
	Freeze(id string) error
	Thaw(id string) error
	// Reload reads the units again, ReloadProxy the Caddyfile. That fails while
	// the proxy does not run, and is tried again.
	Reload() error
	ReloadProxy() error
}

// Peers reaches the agents of other machines.
type Peers interface {
	Call(ctx context.Context, m Machine, what string, in, out any) error
	// Send streams a copy (copy.go) and returns the answer.
	Send(ctx context.Context, m Machine, from, id string, epoch int64, body io.Reader) error
}

const unitPrefix = "galactus-app-"

var idRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// kept is what has to survive a restart of the agent and of the machine: a
// vote that is forgotten could be given twice.
type kept struct {
	Closed int64  `json:"closed,omitempty"`
	Voted  int64  `json:"voted,omitempty"`
	Taken  *Taken `json:"taken,omitempty"`
}

// known is what is worked out anew after a start.
type known struct {
	// heard is when this machine last answered the owner, or began to listen.
	heard time.Duration
	// granted is when the answers were asked for that voters gave this machine.
	granted map[string]time.Duration
	// until is an end of the lease that does not come from them: the service was
	// just armed, or the agent has just started.
	until     time.Duration
	galactus  int64 // the epoch in which the control plane voted for this machine
	stopped   bool
	copyAt    time.Time // on the owner: the last copy that arrived
	copyError string
	why       string
}

type Node struct {
	Version string
	dirs    Dirs
	host    Host
	peers   Peers
	tm      Timing
	log     *slog.Logger
	// clock runs also while the machine sleeps; wall is what copies are dated
	// with, on one machine only.
	clock func() time.Duration
	wall  func() time.Time
	// Room is what a disk has, for copies; tests have another one.
	Room func(dir string) (free, total int64, err error)
	boot string

	mu    sync.Mutex
	cfg   Config
	kept  map[string]kept
	now   map[string]*known
	seen  map[string]time.Duration // machine -> its last sign of life
	told  time.Duration            // when the control plane last spoke
	dnsOK string                   // what the DNS was last set to
	dnsAt time.Duration
	dnsIs string // its last error
	// stale: the proxy may run with a Caddyfile from before the last change. So
	// it is taken to be after a start, which may have cut off the reload.
	stale bool

	// copies has a lock per service, held while its copy on this machine changes
	// or becomes its data.
	copies  sync.Map
	senders map[string]*sender
	copying map[string]transfer // services with a copy under way
	pause   time.Duration       // pauseMost, but in tests
}

func New(d Dirs, h Host, p Peers, tm Timing, clock func() time.Duration, wall func() time.Time, log *slog.Logger) (*Node, error) {
	n := &Node{dirs: d, host: h, peers: p, tm: tm, log: log, clock: clock, wall: wall, Room: diskRoom, boot: randomID(),
		kept: map[string]kept{}, now: map[string]*known{}, seen: map[string]time.Duration{}, senders: map[string]*sender{}, copying: map[string]transfer{}, pause: pauseMost, stale: true}
	for _, dir := range []string{d.Agent, d.Run, n.path("taken"), n.path("lost")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	// systemd looks for the marks of services that start; what is secret has a mode of its own.
	if err := errors.Join(readJSON(n.path("config.json"), &n.cfg), readJSON(n.path("state.json"), &n.kept)); err != nil {
		return nil, err
	}
	if n.kept == nil {
		n.kept = map[string]kept{}
	}
	// What was still arriving when the agent ended.
	left, _ := filepath.Glob(filepath.Join(d.State, unitPrefix+"*.copy", newJournal))
	for _, f := range left {
		_ = os.Remove(f)
	}
	at := clock()
	n.told = at
	for _, m := range n.cfg.Machines {
		n.seen[m.ID] = at
	}
	for _, s := range n.cfg.Services {
		k := &known{heard: at, granted: map[string]time.Duration{}}
		if s.Owner == n.cfg.Me && s.Data {
			// The lease goes on until it would have ended. After a boot there is none.
			if b, err := os.ReadFile(n.goFile(s.ID)); err == nil {
				ns, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
				k.until = min(time.Duration(ns), at+tm.Lease)
			}
			// The agent that froze it may have been killed.
			_ = h.Thaw(s.ID)
		}
		n.now[s.ID] = k
	}
	return n, nil
}

func (n *Node) path(name ...string) string {
	return filepath.Join(append([]string{n.dirs.Agent}, name...)...)
}
func (n *Node) goFile(id string) string   { return filepath.Join(n.dirs.Run, "go-"+id) }
func (n *Node) lostFile(id string) string { return n.path("lost", id) }
func (n *Node) unit(id string) string {
	return filepath.Join(n.dirs.Units, unitPrefix+id+".service")
}

// keep writes the state down. Nothing that depends on it may happen before.
func (n *Node) keep() error { return writeJSON(n.path("state.json"), n.kept) }

func (n *Node) service(id string) (Service, *known, bool) {
	for _, s := range n.cfg.Services {
		if s.ID == id {
			return s, n.now[id], true
		}
	}
	return Service{}, nil, false
}

func (n *Node) machine(id string) (Machine, bool) {
	i := slices.IndexFunc(n.cfg.Machines, func(m Machine) bool { return m.ID == id })
	if i < 0 {
		return Machine{}, false
	}
	return n.cfg.Machines[i], true
}

// takenLocked is the takeover of s in its present epoch, if there was one.
func (n *Node) takenLocked(s Service) *Taken {
	if t := n.kept[s.ID].Taken; t != nil && t.Epoch >= s.Epoch {
		return t
	}
	return nil
}

// ------------------------------------------------------- the control plane

// Tell takes what the control plane says and answers how things are here.
func (n *Node) Tell(t Tell) (Status, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.told = n.clock()
	changed := false
	for _, r := range t.Close {
		if k := n.kept[r.ID]; k.Closed < r.Epoch {
			k.Closed = r.Epoch
			n.kept[r.ID] = k
			changed = true
		}
	}
	if changed {
		if err := n.keep(); err != nil {
			return Status{}, err
		}
	}
	if t.Config != nil && t.Config.Seq >= n.cfg.Seq {
		if err := n.configure(*t.Config); err != nil {
			return Status{}, err
		}
	}
	for _, r := range t.Votes {
		if s, k, ok := n.service(r.ID); ok && s.Epoch == r.Epoch {
			k.galactus = r.Epoch
		}
	}
	if t.Boot == n.boot {
		for _, r := range t.Grants {
			if s, k, ok := n.service(r.ID); ok && s.Epoch == r.Epoch && s.Owner == n.cfg.Me {
				k.granted[Control] = max(k.granted[Control], min(t.Clock, n.clock()))
			}
		}
	}
	return n.statusLocked(), nil
}

func (n *Node) statusLocked() Status {
	st := Status{Version: n.Version, Seq: n.cfg.Seq, Boot: n.boot, Clock: n.clock(), Services: map[string]ServiceStatus{}, DNSError: n.dnsIs}
	for _, s := range n.cfg.Services {
		k, now := n.kept[s.ID], n.now[s.ID]
		v := ServiceStatus{Epoch: s.Epoch, Closed: k.Closed, Voted: k.Voted, Taken: n.takenLocked(s)}
		switch n.cfg.Me {
		case s.Owner:
			v.Stopped, v.CopyAt, v.CopyError = now.stopped, now.copyAt, now.copyError
		case s.Standby:
			v.Why = now.why
			if s.Data {
				v.CopyAt = n.copyMeta(s.ID).At
			}
		}
		st.Services[s.ID] = v
	}
	// One that was closed and is not armed any more is still asked about.
	for id, k := range n.kept {
		if _, ok := st.Services[id]; !ok {
			st.Services[id] = ServiceStatus{Closed: k.Closed, Voted: k.Voted, Taken: k.Taken}
		}
	}
	return st
}

// configure takes a new configuration. What systemd has to know is written
// before it is recorded, so an agent that is killed in between does it again.
func (n *Node) configure(c Config) error {
	for _, s := range c.Services {
		if !idRE.MatchString(s.ID) {
			return fmt.Errorf("invalid service id %q", s.ID)
		}
	}
	at := n.clock()
	old := n.cfg
	was := map[string]Service{}
	for _, s := range old.Services {
		was[s.ID] = s
	}
	next := map[string]*known{}
	reload := false
	for _, s := range c.Services {
		k := n.now[s.ID]
		if o, ok := was[s.ID]; !ok || o.Epoch != s.Epoch || o.Owner != s.Owner || k == nil {
			// The voters may hear of it a moment later than its owner.
			k = &known{heard: at, granted: map[string]time.Duration{}, until: at + n.tm.Lease}
		}
		next[s.ID] = k
		if s.Owner != c.Me {
			if o, ok := was[s.ID]; ok && o.Owner == old.Me {
				reload = n.release(s.ID, c) || reload
			}
			continue
		}
		if t := n.kept[s.ID].Taken; t != nil && t.Epoch < s.Epoch {
			_ = os.Remove(n.lostFile(s.ID))
		}
		did, err := n.gate(s, k)
		if err != nil {
			return err
		}
		reload = did || reload
	}
	for id, s := range was {
		if _, ok := next[id]; !ok && s.Owner == old.Me {
			reload = n.release(id, c) || reload
		}
	}
	for id := range n.kept {
		if _, ok := next[id]; ok {
			continue
		}
		// Not armed any more. What was taken over here is placed here now, or
		// was moved on by the control plane.
		_ = os.Remove(n.path("taken", id))
		if n.mayOpen(id, c) {
			_ = os.Remove(n.lostFile(id))
		}
	}
	for _, s := range c.Services {
		if t := n.kept[s.ID].Taken; t != nil && t.Epoch < s.Epoch {
			_ = os.Remove(n.path("taken", s.ID))
		}
	}
	if err := writeJSON(n.path("config.json"), c); err != nil {
		return err
	}
	for id := range n.kept {
		if _, ok := next[id]; !ok && c.Placed[id] == "" {
			delete(n.kept, id)
		}
	}
	if err := n.keep(); err != nil {
		return err
	}
	for _, m := range c.Machines {
		if _, ok := n.seen[m.ID]; !ok {
			n.seen[m.ID] = at
		}
	}
	if !sameDNS(old.DNS, c.DNS) {
		n.dnsOK = ""
	}
	n.cfg, n.now = c, next
	for id := range n.senders {
		if s, _, ok := n.service(id); !ok || s.Owner != c.Me || s.Standby != was[id].Standby {
			delete(n.senders, id)
		}
	}
	n.dropCopies()
	if reload {
		return n.host.Reload()
	}
	return nil
}

func sameDNS(a, b *DNS) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// gate makes systemd ask before every start of a service whether it may run
// here: with data only while there is a lease, without unless another machine
// has taken it over.
func (n *Node) gate(s Service, k *known) (changed bool, err error) {
	if _, err := os.Stat(n.unit(s.ID)); err != nil {
		return false, nil // the control plane delivers it, and tells again
	}
	cond := "!" + n.lostFile(s.ID)
	if s.Data {
		cond = n.goFile(s.ID)
		// One that runs goes on while the voters hear of it.
		if n.takenLocked(s) == nil && k.until > n.clock() {
			if err := n.allow(s.ID, k.until); err != nil {
				return false, err
			}
		}
	}
	d := n.unit(s.ID) + ".d"
	if err := os.MkdirAll(d, 0o755); err != nil {
		return false, err
	}
	return writeIfNew(filepath.Join(d, "lease.conf"), "# Written by galactus-cluster-agent.\n[Unit]\nConditionPathExists="+cond+"\n")
}

func (n *Node) allow(id string, until time.Duration) error {
	return writeFile(n.goFile(id), []byte(strconv.FormatInt(int64(until), 10)+"\n"), 0o644)
}

// mayOpen: nothing here could start id where it does not belong. The control
// plane removes the unit of one that was moved away; until it has, the gate
// stays shut.
func (n *Node) mayOpen(id string, c Config) bool {
	_, err := os.Stat(n.unit(id))
	return err != nil || c.Placed[id] == c.Me
}

// release ends this machine's part as the owner of a service.
func (n *Node) release(id string, c Config) (changed bool) {
	_ = os.Remove(n.goFile(id))
	if !n.mayOpen(id, c) {
		return false
	}
	return os.Remove(filepath.Join(n.unit(id)+".d", "lease.conf")) == nil
}

// -------------------------------------------------------------- the beat

// Tick is one round: ask the others, stop what has no lease, take over what
// has no owner, and send requests to where services are now.
func (n *Node) Tick(ctx context.Context) {
	n.mu.Lock()
	cfg := n.cfg
	b := beat{From: cfg.Me, Seq: cfg.Seq, Taken: n.takeoversLocked()}
	asked := n.clock()
	for _, s := range cfg.Services {
		if s.Owner == cfg.Me && n.takenLocked(s) == nil {
			b.Own = append(b.Own, Ref{s.ID, s.Epoch})
		}
	}
	n.mu.Unlock()
	if cfg.Me == "" {
		return
	}
	n.each(cfg, "", func(m Machine) {
		var r beatReply
		if n.peers.Call(ctx, m, "beat", b, &r) != nil {
			return
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		n.seen[m.ID] = n.clock()
		n.learnLocked(r.Taken)
		for _, o := range b.Own {
			if s, k, ok := n.service(o.ID); ok && s.Epoch == o.Epoch && !slices.Contains(r.Refused, o.ID) {
				// From when it was asked: the voter counts from later.
				k.granted[m.ID] = asked
			}
		}
	})
	for _, s := range cfg.Services {
		switch cfg.Me {
		case s.Owner:
			n.guard(s)
		case s.Standby:
			n.stand(ctx, s)
		}
	}
	n.reroute()
}

// each calls f for the other machines, all at once.
func (n *Node) each(cfg Config, not string, f func(Machine)) {
	var wg sync.WaitGroup
	for _, m := range cfg.Machines {
		if m.ID != cfg.Me && m.ID != not {
			wg.Go(func() { f(m) })
		}
	}
	wg.Wait()
}

func (n *Node) takeoversLocked() map[string]Taken {
	out := map[string]Taken{}
	for _, s := range n.cfg.Services {
		if t := n.takenLocked(s); t != nil {
			out[s.ID] = *t
		}
	}
	return out
}

// learnLocked notes takeovers that other machines know of.
func (n *Node) learnLocked(all map[string]Taken) {
	changed := false
	for id, t := range all {
		s, _, ok := n.service(id)
		if !ok || t.Epoch != s.Epoch || t.By != s.Standby || t.By == n.cfg.Me || n.takenLocked(s) != nil {
			continue
		}
		k := n.kept[id]
		k.Taken = &t
		n.kept[id] = k
		changed = true
	}
	if changed {
		if err := n.keep(); err != nil {
			n.log.Error("keeping what was taken over", "err", err)
		}
	}
}

// onBeat answers another machine. For the services it owns, that is a vote for
// it to go on.
func (n *Node) onBeat(b beat) beatReply {
	n.mu.Lock()
	defer n.mu.Unlock()
	at := n.clock()
	if _, ok := n.machine(b.From); ok {
		n.seen[b.From] = at
	}
	n.learnLocked(b.Taken)
	r := beatReply{Taken: n.takeoversLocked()}
	for _, o := range b.Own {
		s, k, armed := n.service(o.ID)
		placed, known := n.cfg.Placed[o.ID]
		t := n.kept[o.ID].Taken
		switch {
		case n.kept[o.ID].Voted >= o.Epoch,
			t != nil && t.Epoch >= o.Epoch && t.By != b.From,
			armed && s.Epoch >= o.Epoch && s.Owner != b.From,
			// It was moved or removed while that machine was away.
			known && placed != b.From, !known && n.cfg.Seq > b.Seq:
			r.Refused = append(r.Refused, o.ID)
		case armed:
			k.heard = at
		}
	}
	return r
}

func (n *Node) leaseLocked(s Service, k *known) time.Duration {
	// The answer that completes the majority, this machine's own included.
	var ends []time.Duration
	for id, at := range k.granted {
		if s.votes(id) && id != n.cfg.Me {
			ends = append(ends, at+n.tm.Lease)
		}
	}
	slices.SortFunc(ends, func(a, b time.Duration) int { return cmp.Compare(b, a) })
	need := s.majority()
	if s.votes(n.cfg.Me) {
		need--
	}
	if need <= 0 {
		return n.clock() + n.tm.Lease
	}
	if len(ends) < need {
		return k.until
	}
	return max(k.until, ends[need-1])
}

// guard stops a service of this machine that another one may take over, and
// starts it again when that cannot happen any more.
func (n *Node) guard(s Service) {
	n.mu.Lock()
	defer n.mu.Unlock()
	cur, k, ok := n.service(s.ID)
	if !ok || cur.Epoch != s.Epoch {
		return
	}
	if t := n.takenLocked(s); t != nil {
		if _, err := os.Stat(n.lostFile(s.ID)); err == nil && !n.host.Active(s.ID) {
			return
		}
		n.log.Warn("another server has taken it over; it stays off here", "service", s.ID, "server", t.By)
		if err := writeFile(n.lostFile(s.ID), []byte(t.By+"\n"), 0o644); err != nil {
			n.log.Error("marking a service as taken over", "err", err)
		}
		_ = os.Remove(n.goFile(s.ID))
		// It would save data that nobody uses any more.
		_ = os.Remove(filepath.Join(n.dirs.Backups, s.ID, "backup.env"))
		if err := n.host.Stop(s.ID, n.tm.Stop); err != nil {
			n.log.Error("stopping", "service", s.ID, "err", err)
		}
		k.stopped = true
		return
	}
	if !s.Data {
		return
	}
	until := n.leaseLocked(s, k)
	if until > n.clock() {
		if err := n.allow(s.ID, until); err != nil {
			n.log.Error("noting the lease", "err", err)
		}
		if k.stopped || !n.host.Active(s.ID) {
			if k.stopped {
				n.log.Info("the other servers answer again", "service", s.ID)
			}
			if _, err := os.Stat(n.unit(s.ID)); err == nil && n.host.Start(s.ID) == nil {
				k.stopped = false
			}
		}
		return
	}
	_ = os.Remove(n.goFile(s.ID))
	if !k.stopped || n.host.Active(s.ID) {
		n.log.Warn("cut off from most other servers: another one may take it over, so it stops here", "service", s.ID)
		if err := n.host.Stop(s.ID, n.tm.Stop); err != nil {
			n.log.Error("stopping", "service", s.ID, "err", err)
		}
		k.stopped = true
	}
}

// ------------------------------------------------------------- taking over

// mayLocked says why this machine cannot take s over, "" if it can.
func (n *Node) mayLocked(s Service, silent time.Duration) string {
	if s.Unit == "" || s.StorePath == "" {
		return "its package is not ready here"
	}
	if _, err := os.Stat(n.dirs.Root + s.StorePath); err != nil {
		return "its package is not on this server"
	}
	used := n.cfg.UsedMB
	for _, o := range n.cfg.Services {
		if t := n.takenLocked(o); t != nil && t.By == n.cfg.Me {
			used += o.MemoryMB
		}
	}
	if used+s.MemoryMB > n.cfg.MemoryMB {
		return fmt.Sprintf("this server has %d MB left for the %d it reserves", max(n.cfg.MemoryMB-used, 0), s.MemoryMB)
	}
	if s.Data {
		m := n.copyMeta(s.ID)
		if m.At.IsZero() {
			return "there is no complete copy of its data"
		}
		if lost := n.wall().Add(-silent).Sub(m.At); lost > time.Duration(s.LossSeconds)*time.Second+n.tm.Beat {
			step := time.Second
			if lost > 2*time.Minute {
				step = time.Minute // the clock is not read at the same moment every time
			}
			return fmt.Sprintf("its copy was %s old when the server fell silent, more than you allowed", strings.TrimSuffix(lost.Round(step).String(), "m0s")+map[bool]string{true: "m"}[step == time.Minute])
		}
	}
	return ""
}

// stand takes a service over when its owner has been silent for too long.
func (n *Node) stand(ctx context.Context, s Service) {
	n.mu.Lock()
	cfg := n.cfg
	cur, k, ok := n.service(s.ID)
	if !ok || cur.Epoch != s.Epoch {
		n.mu.Unlock()
		return
	}
	s = cur
	t := n.takenLocked(s)
	silent := n.clock() - k.heard
	if t != nil {
		n.mu.Unlock()
		if t.By == cfg.Me && !t.Done {
			n.promote(s)
		}
		return
	}
	if n.kept[s.ID].Closed >= s.Epoch || silent < s.after(n.tm) {
		k.why = ""
		n.mu.Unlock()
		return
	}
	k.why = n.mayLocked(s, silent)
	if k.why != "" {
		n.mu.Unlock()
		return
	}
	votes := 0
	if k.galactus == s.Epoch && s.votes(Control) {
		votes++
	}
	n.mu.Unlock()

	var mu sync.Mutex
	no := map[string]string{}
	n.each(cfg, s.Owner, func(m Machine) {
		if !s.votes(m.ID) {
			return
		}
		var r ballotReply
		err := n.peers.Call(ctx, m, "vote", ballot{Ref{s.ID, s.Epoch}, cfg.Me}, &r)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case err != nil:
			no[m.Name] = "does not answer"
		case !r.Yes:
			no[m.Name] = r.Why
		default:
			votes++
		}
	})

	n.mu.Lock()
	cur, k, ok = n.service(s.ID)
	// Its own vote comes last: until then the owner can still go on.
	switch {
	case !ok || cur.Epoch != s.Epoch || n.kept[s.ID].Closed >= s.Epoch:
	case n.clock()-k.heard < s.after(n.tm): // it is back
	case votes+1 < s.majority() || !s.votes(cfg.Me):
		var why []string
		for _, name := range slices.Sorted(maps.Keys(no)) {
			why = append(why, name+": "+no[name])
		}
		k.why = "too few other servers confirm that the server is gone"
		if len(why) > 0 {
			k.why += " (" + strings.Join(why, "; ") + ")"
		}
	default:
		if k.why = n.mayLocked(cur, n.clock()-k.heard); k.why != "" {
			break
		}
		st := n.kept[s.ID]
		st.Voted = s.Epoch
		st.Taken = &Taken{Epoch: s.Epoch, By: cfg.Me, At: n.wall().UTC(), Data: n.copyMeta(s.ID).At}
		n.kept[s.ID] = st
		if err := n.keep(); err != nil {
			// Whether it was written is not known, so it counts as a vote only.
			st.Taken = nil
			n.kept[s.ID] = st
			k.why = "this server cannot write: " + err.Error()
			break
		}
		n.log.Warn("the server that ran it is gone; it goes on here", "service", s.ID, "from", s.Owner)
		n.mu.Unlock()
		n.promote(cur)
		return
	}
	n.mu.Unlock()
}

// onVote is asked by a standby whether the owner is gone.
func (n *Node) onVote(b ballot) ballotReply {
	n.mu.Lock()
	defer n.mu.Unlock()
	s, k, ok := n.service(b.ID)
	switch {
	case !ok || s.Epoch != b.Epoch || s.Standby != b.By || !s.votes(n.cfg.Me):
		return ballotReply{Why: "it was told something else"}
	case s.Owner == n.cfg.Me:
		return ballotReply{Why: "it runs the service"}
	case n.kept[s.ID].Closed >= s.Epoch:
		return ballotReply{Why: "the control plane is changing the service"}
	case n.kept[s.ID].Voted >= s.Epoch:
		return ballotReply{Yes: true}
	}
	if silent := n.clock() - k.heard; silent < s.after(n.tm) {
		return ballotReply{Why: fmt.Sprintf("the server answered %s ago", silent.Round(time.Second))}
	}
	st := n.kept[s.ID]
	st.Voted = s.Epoch
	n.kept[s.ID] = st
	if err := n.keep(); err != nil {
		return ballotReply{Why: "it cannot write: " + err.Error()}
	}
	return ballotReply{Yes: true}
}

// putSecrets gives systemd what it reads the secrets of a service from.
func (n *Node) putSecrets(s Service) error {
	path := filepath.Join(n.dirs.Secrets, s.ID+".env")
	if s.Env == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(n.dirs.Secrets, 0o700); err != nil {
		return err
	}
	return writeFile(path, []byte(s.Env), 0o600)
}

// promote runs a service here that was taken over. It can be done again: a
// takeover that was cut off is finished with the next tick.
func (n *Node) promote(s Service) {
	err := func() error {
		if s.Data {
			if err := n.useCopy(s.ID); err != nil {
				return fmt.Errorf("putting the copy of its data in place: %w", err)
			}
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		// The control plane does not know yet and would stop it (clusterSync).
		if err := writeFile(n.path("taken", s.ID), []byte(strconv.FormatInt(s.Epoch, 10)+"\n"), 0o644); err != nil {
			return err
		}
		// Marks of a time when it was the owner here.
		_ = os.Remove(n.lostFile(s.ID))
		_ = os.Remove(filepath.Join(n.unit(s.ID)+".d", "lease.conf"))
		if err := n.putSecrets(s); err != nil {
			return err
		}
		if err := writeFile(n.unit(s.ID), []byte(n.routed(s.Unit)), 0o644); err != nil {
			return err
		}
		wants := filepath.Join(n.dirs.Units, "multi-user.target.wants")
		if err := os.MkdirAll(wants, 0o755); err != nil {
			return err
		}
		link := filepath.Join(wants, unitPrefix+s.ID+".service")
		_ = os.Remove(link)
		if err := os.Symlink("../"+unitPrefix+s.ID+".service", link); err != nil {
			return err
		}
		if err := n.host.Reload(); err != nil {
			return err
		}
		if err := n.host.Start(s.ID); err != nil {
			return err
		}
		k := n.kept[s.ID]
		if k.Taken != nil {
			t := *k.Taken
			t.Done = true
			k.Taken = &t
			n.kept[s.ID] = k
		}
		return n.keep()
	}()
	if err != nil {
		n.log.Error("taking a service over", "service", s.ID, "err", err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, k, ok := n.service(s.ID); ok {
		k.why = ""
		if err != nil {
			k.why = err.Error()
		}
	}
}

// ------------------------------------------------------------------ routes

// routed puts the addresses of services that were taken over into a file that
// the control plane wrote. Each has a port of its own in the cluster, so an
// address with it means that service.
func (n *Node) routed(text string) string {
	for _, s := range n.cfg.Services {
		t := n.takenLocked(s)
		if t == nil {
			continue
		}
		from, ok1 := n.machine(s.Owner)
		to, ok2 := n.machine(t.By)
		if ok1 && ok2 {
			port := strconv.Itoa(s.Port)
			text = strings.ReplaceAll(text, net.JoinHostPort(from.Addr, port), net.JoinHostPort(to.Addr, port))
		}
	}
	return text
}

// reroute makes the proxy and the services of this machine use the present
// places of those that were taken over.
func (n *Node) reroute() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.takeoversLocked()) == 0 && !n.stale {
		return
	}
	change := func(path string) bool {
		b, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		text := n.routed(string(b))
		if text == string(b) {
			return false
		}
		if err := writeFile(path, []byte(text), 0o644); err != nil {
			n.log.Error("changing the way to a service", "file", path, "err", err)
			return false
		}
		return true
	}
	if change(n.dirs.Proxy) {
		n.stale = true
	}
	if n.stale {
		if err := n.host.ReloadProxy(); err == nil {
			n.stale = false
		} else {
			n.log.Debug("reloading the proxy", "err", err)
		}
	}
	units, _ := filepath.Glob(n.unit("*"))
	var again []string
	for _, u := range units {
		id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(u), unitPrefix), ".service")
		if change(u) {
			again = append(again, id)
		}
	}
	if len(again) == 0 {
		return
	}
	if err := n.host.Reload(); err != nil {
		n.log.Error("reloading the units", "err", err)
	}
	for _, id := range again {
		if n.host.Active(id) {
			if err := n.host.Start(id); err != nil {
				n.log.Error("restarting", "service", id, "err", err)
			}
		}
	}
}
