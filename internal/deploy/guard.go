package deploy

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/clusteragent"
	"github.com/megakuul/galactus/internal/core"
)

// The servers of a cluster take over from each other by themselves
// (internal/clusteragent). This is the control plane's part of it: it chooses
// for every service the server that would go on with it, tells the agents, and
// takes over into its records what they did.
//
// The order of things is what keeps a service from running twice:
//
//   - Before Galactus changes anything about a service it ends the epoch
//     (suspend). From then on no server takes it over by itself, and the agent of
//     its own server does not start it again.
//   - A takeover that has happened is recorded (adopt) before the machines are
//     made to run what is recorded.
//   - The next look at the cluster begins a new epoch (arm).

const (
	nsGuards = "deploy.cluster.guards" // service ID -> guard
	// nsSpares has the packages that were built where a service would go on.
	nsSpares = "deploy.cluster.spares" // service ID -> spare
)

type guardState string

const (
	guardOff guardState = "off"
	// guardTelling: its own server is told first, the others once it knows.
	guardTelling guardState = "telling"
	guardOn      guardState = "on"
	// guardClosing: it is being ended; whether it was taken over is not known.
	guardClosing guardState = "closing"
)

// guard is an epoch of a service. It stays when it is over: the next one has to
// have a higher number.
type guard struct {
	ID        string     `json:"id"`
	ClusterID string     `json:"cluster_id"`
	Epoch     int64      `json:"epoch"`
	State     guardState `json:"state"`
	Owner     string     `json:"owner"`
	Standby   string     `json:"standby"`
	Voters    []string   `json:"voters"`
	Loss      int        `json:"loss_seconds,omitempty"`
	StorePath string     `json:"store_path"`
	// Voted: Galactus told the standby that the owner is gone, and does not
	// speak for the owner any more.
	Voted bool `json:"voted,omitempty"`
}

func (g guard) ref() clusteragent.Ref { return clusteragent.Ref{ID: g.ID, Epoch: g.Epoch} }
func (g guard) live() bool            { return g.State != "" && g.State != guardOff }

// spare is a package that is ready where the service would go on.
type spare struct {
	MachineID string `json:"machine_id"`
	Commit    string `json:"commit"`
	StorePath string `json:"store_path"`
}

// agentSeen is what is known of the agent of a machine.
type agentSeen struct {
	status clusteragent.Status
	heard  time.Time // the last answer; the first time it was asked before that
	err    error     // of the last attempt; errNoAgent: there is none
	// told is the configuration it has, without its number.
	told string
	seq  int64
}

// errNoAgent: the servers of this instance get no agent, or not this one.
var errNoAgent = errors.New("this server has no failover agent")

// ------------------------------------------------------------- the records

func (s *Service) guards(ctx context.Context, clusterID string) (map[string]guard, error) {
	all, err := kvListJSON[guard](ctx, s.store, nsGuards)
	out := map[string]guard{}
	for _, g := range all {
		if clusterID == "" || g.ClusterID == clusterID {
			out[g.ID] = g
		}
	}
	return out, err
}

// setGuard changes the record of a service if it is still in this epoch. f says
// whether there is anything to change.
func (s *Service) setGuard(id string, epoch int64, f func(g *guard) bool) (guard, error) {
	s.guardLock.Lock()
	defer s.guardLock.Unlock()
	var g guard
	if err := kvGetJSON(context.WithoutCancel(s.ctx), s.store, nsGuards, id, &g); err != nil && !errors.Is(err, core.ErrNotFound) {
		return g, err
	}
	if g.Epoch != epoch || !f(&g) {
		return g, nil
	}
	return g, kvPutJSON(context.WithoutCancel(s.ctx), s.store, nsGuards, id, g)
}

// agentCert is the certificate by which the agents of a cluster know each other.
func (s *Service) agentCert(clusterID string) (string, error) {
	s.guardLock.Lock()
	defer s.guardLock.Unlock()
	path := filepath.Join(s.certsDir(), "agents", clusterID+".pem")
	if b, err := os.ReadFile(path); err == nil {
		return string(b), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	t := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Galactus cluster agents"},
		NotBefore: s.now().Add(-24 * time.Hour), NotAfter: s.now().AddDate(100, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
	if err != nil {
		return "", err
	}
	k, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	_ = pem.Encode(&b, &pem.Block{Type: "PRIVATE KEY", Bytes: k})
	if err := mkPrivateDir(filepath.Dir(path)); err != nil {
		return "", err
	}
	return b.String(), writePrivate(path, b.Bytes())
}

// ------------------------------------------------------------- the agents

// tell says something to the agent of a machine, which can be nothing, and
// notes its answer.
func (s *Service) tell(ctx context.Context, m clusterMachine, t clusteragent.Tell) (clusteragent.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, s.tm.probe)
	defer cancel()
	st, err := s.rem.clusterTell(ctx, m, t)
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.agents[m.ID]
	if a.heard.IsZero() {
		a.heard = s.now()
	}
	if a.err = err; err == nil {
		a.status, a.heard = st, s.now()
	}
	s.agents[m.ID] = a
	return st, err
}

func (s *Service) agent(machineID string) agentSeen {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agents[machineID]
}

// hear asks all agents how things are.
func (s *Service) hear(ctx context.Context, ms []clusterMachine) {
	var wg sync.WaitGroup
	for _, m := range ms {
		wg.Go(func() { _, _ = s.tell(ctx, m, clusteragent.Tell{}) })
	}
	wg.Wait()
}

// agentConfig is what the agent of m is told, without its number.
func (s *Service) agentConfig(m clusterMachine, ms []clusterMachine, svcs []clusterService, guards map[string]guard, cert string) clusteragent.Config {
	c := clusteragent.Config{Me: m.ID, MemoryMB: m.MemoryMB, UsedMB: m.MemoryMB - room(m, svcs), Placed: map[string]string{}, Cert: cert}
	for _, o := range ms {
		c.Machines = append(c.Machines, clusteragent.Machine{ID: o.ID, Name: o.Name, Addr: o.Address, Public: s.publicOf(o.ID)})
	}
	for i, v := range svcs {
		c.Placed[v.ID] = v.MachineID
		g, ok := guards[v.ID]
		if !ok {
			continue
		}
		if v.Spec.Persistent && g.Standby == m.ID && v.MachineID != m.ID {
			c.Copies = append(c.Copies, v.ID)
		}
		if g.State != guardOn && (g.State != guardTelling || g.Owner != m.ID) {
			continue
		}
		a := clusteragent.Service{ID: v.ID, Epoch: g.Epoch, Owner: g.Owner, Standby: g.Standby, Voters: g.Voters, Port: v.Port, MemoryMB: v.Spec.MemoryMB,
			Data: v.Spec.Persistent, LossSeconds: g.Loss, AfterSeconds: int(s.tm.clusterGone / time.Second)}
		if g.Standby == m.ID {
			then := slices.Clone(svcs)
			then[i].MachineID, then[i].StorePath = m.ID, g.StorePath
			a.Env = s.secretEnv(v)
			a.Unit, a.StorePath = serviceUnit(then[i], m, ms, then, a.Env != ""), g.StorePath
		}
		c.Services = append(c.Services, a)
	}
	c.DNS = s.agentDNS(m.ClusterID, svcs)
	return c
}

// deliver brings the agents of ms what they should know and do not yet.
func (s *Service) deliver(ctx context.Context, ms, all []clusterMachine, svcs []clusterService) map[string]error {
	errs := map[string]error{}
	fail := func(err error) map[string]error {
		for _, m := range ms {
			errs[m.ID] = err
		}
		return errs
	}
	if len(ms) == 0 {
		return errs
	}
	guards, err := s.guards(ctx, ms[0].ClusterID)
	if err != nil {
		return fail(err)
	}
	cert, err := s.agentCert(ms[0].ClusterID)
	if err != nil {
		return fail(err)
	}
	// One number for all, higher than any they have seen: also after a galactusd
	// with older records was brought back.
	seq := s.now().UnixMilli()
	s.mu.Lock()
	for _, m := range all {
		seq = max(seq, s.agents[m.ID].status.Seq+1, s.agents[m.ID].seq+1)
	}
	s.mu.Unlock()
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, m := range ms {
		a := s.agent(m.ID)
		conf := s.agentConfig(m, all, svcs, guards, cert)
		b, err := json.Marshal(conf)
		if err != nil {
			return fail(err)
		}
		if a.err == nil && a.told == string(b) && a.seq == a.status.Seq {
			continue
		}
		conf.Seq = seq
		wg.Go(func() {
			st, err := s.tell(ctx, m, clusteragent.Tell{Config: &conf})
			if err == nil && st.Seq != seq {
				err = fmt.Errorf("%s has a newer configuration", m.Name)
			}
			if err == nil {
				s.mu.Lock()
				a := s.agents[m.ID]
				a.told, a.seq = string(b), seq
				s.agents[m.ID] = a
				s.mu.Unlock()
			}
			mu.Lock()
			errs[m.ID] = err
			mu.Unlock()
		})
	}
	wg.Wait()
	return errs
}

// ---------------------------------------------------------------- adopting

// adopt records what the agents took over, and returns the services as they are
// placed then. The caller holds the cluster lock and has just heard the agents.
func (s *Service) adopt(ctx context.Context, clusterID string, ms []clusterMachine, svcs []clusterService) ([]clusterService, error) {
	guards, err := s.guards(ctx, clusterID)
	if err != nil {
		return svcs, err
	}
	svcs = slices.Clone(svcs)
	for i, v := range svcs {
		g := guards[v.ID]
		at := slices.IndexFunc(ms, func(m clusterMachine) bool { return m.ID == g.Standby })
		if !g.live() || at < 0 {
			continue
		}
		a := s.agent(g.Standby)
		t := a.status.Services[v.ID].Taken
		// Not before it was started there: until then its data may not be in place.
		if a.err != nil || t == nil || t.Epoch != g.Epoch || !t.Done {
			continue
		}
		to := ms[at]
		if v.MachineID != g.Standby {
			from := cmp.Or(machineByID(ms, g.Owner), "a removed server")
			detail := fmt.Sprintf("%s from %s to %s: %s did not answer, and the servers did it by themselves", v.Name, from, to.Name, from)
			v.Restored = nil
			if v.Spec.Persistent {
				v.Restored = &core.ServiceRestored{MachineID: g.Owner, Machine: from, Backup: t.Data, At: t.At, Copy: true}
				detail += ", with the copy of its data of " + t.Data.UTC().Format(time.RFC3339)
			}
			v.MachineID, v.StorePath, v.MoveError, v.PlacedAt, v.UpdatedAt = g.Standby, g.StorePath, "", t.At, s.now()
			_, done := s.audit(core.AuditEntry{ClusterID: v.ClusterID, ProjectID: v.ProjectID, Action: "move", Detail: detail})
			if err := kvPutJSON(ctx, s.store, nsClusterServices, v.ID, v); err != nil {
				done("could not be recorded: " + err.Error())
				return svcs, err
			}
			done("moved")
			svcs[i] = v
		}
		_ = s.store.KVDelete(ctx, nsSpares, v.ID)
		if _, err := s.setGuard(v.ID, g.Epoch, func(g *guard) bool { g.State = guardOff; return true }); err != nil {
			return svcs, err
		}
		if v.Spec.Persistent {
			s.background(func() {
				if s.awaitBegin(s.ctx) {
					s.scheduleBackup(s.ctx, v, to, &tailBuffer{max: 2000})
				}
			})
		}
	}
	return svcs, nil
}

// --------------------------------------------------------------- suspending

// takenError: the servers did something that Galactus does not know yet.
func (s *Service) takenError(name, machine string) error {
	return fmt.Errorf("%w: %s went on on %s by itself; try again in a minute", core.ErrConflict, name, machine)
}

// suspend ends the epochs of services before Galactus changes something about
// them: no server takes them over or starts them from then on. It fails when that
// is not certain. The caller holds the cluster lock.
func (s *Service) suspend(ctx context.Context, ms []clusterMachine, svcs []clusterService, ids ...string) error {
	guards, err := s.guards(ctx, "")
	if err != nil {
		return err
	}
	owners := map[string]bool{}
	for _, id := range ids {
		g := guards[id]
		if !g.live() {
			continue
		}
		name := id
		if i := slices.IndexFunc(svcs, func(v clusterService) bool { return v.ID == id }); i >= 0 {
			name = svcs[i].Name
		}
		if err := s.closeEpoch(ctx, ms, g, name); err != nil {
			return err
		}
		owners[g.Owner] = true
	}
	if len(owners) == 0 {
		return nil
	}
	errs := s.deliver(ctx, ms, ms, svcs)
	for _, m := range ms {
		// One that does not answer runs nothing it was not allowed to, and
		// hears of it when it is back.
		if _, _, down := s.machineDown(m.ID); owners[m.ID] && errs[m.ID] != nil && !down && !errors.Is(errs[m.ID], errNoAgent) {
			return fmt.Errorf("telling %s: %w", m.Name, errs[m.ID])
		}
	}
	return nil
}

// closeEpoch makes sure that the standby neither has taken a service over nor
// can any more.
func (s *Service) closeEpoch(ctx context.Context, ms []clusterMachine, g guard, name string) error {
	g, err := s.setGuard(g.ID, g.Epoch, func(g *guard) bool { g.State = guardClosing; return true })
	if err != nil {
		return err
	}
	at := func(id string) (clusterMachine, bool) {
		i := slices.IndexFunc(ms, func(m clusterMachine) bool { return m.ID == id })
		if i < 0 {
			return clusterMachine{}, false
		}
		return ms[i], true
	}
	closed := func(m clusterMachine) (st clusteragent.ServiceStatus, ok bool) {
		all, err := s.tell(ctx, m, clusteragent.Tell{Close: []clusteragent.Ref{g.ref()}})
		if err != nil {
			return st, false
		}
		st = all.Services[g.ID]
		return st, st.Closed >= g.Epoch
	}
	off := func() error {
		_, err := s.setGuard(g.ID, g.Epoch, func(g *guard) bool { g.State = guardOff; return true })
		return err
	}
	standby, there := at(g.Standby)
	if !there {
		return off() // the user removed that server
	}
	if st, ok := closed(standby); ok {
		if st.Taken != nil && st.Taken.Epoch >= g.Epoch {
			return s.takenError(name, standby.Name)
		}
		return off()
	}
	// It cannot be asked. It cannot win either when most others refuse it. Its
	// own server never votes for it.
	can := 0
	for _, id := range g.Voters {
		switch id {
		case g.Owner:
		case g.Standby:
			can++
		case clusteragent.Control:
			if g.Voted {
				can++
			}
		default:
			m, there := at(id)
			if !there {
				can++
				continue
			}
			if st, ok := closed(m); !ok || st.Voted >= g.Epoch {
				if ok && st.Taken != nil && st.Taken.Epoch >= g.Epoch {
					return s.takenError(name, standby.Name)
				}
				can++
			}
		}
	}
	if can <= len(g.Voters)/2 {
		return off()
	}
	return fmt.Errorf("%w: %s would go on with %s if its server died, and cannot be asked whether it has. Try again when it answers; if it is gone for good, remove it from the cluster", core.ErrConflict, standby.Name, name)
}

// ------------------------------------------------------------------ arming

// armMost bounds what a Galactus that ends still waits for.
const armMost = 30 * time.Second

// arm chooses for every service where it would go on, and tells the agents. The
// caller holds the cluster lock; synced are the machines that run what is
// recorded.
func (s *Service) arm(ctx context.Context, clusterID string, ms, synced []clusterMachine, svcs []clusterService) {
	if ctx.Err() != nil {
		return // what was cut off looks like servers that are away
	}
	// Galactus is about to be away when it ends: that is no time to leave a
	// service between two epochs, in which nobody would take it over.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), armMost)
	defer cancel()
	guards, err := s.guards(ctx, clusterID)
	if err != nil {
		return
	}
	var up []clusterMachine // with an agent that answers
	member := map[string]bool{}
	for _, m := range ms {
		a := s.agent(m.ID)
		ok := a.err == nil && !a.heard.IsZero()
		if ok && slices.ContainsFunc(synced, func(o clusterMachine) bool { return o.ID == m.ID }) {
			up = append(up, m)
		}
		member[m.ID] = ok || (!errors.Is(a.err, errNoAgent) && s.now().Sub(a.heard) < s.tm.clusterGone)
	}
	voters := []string{}
	for _, m := range up {
		voters = append(voters, m.ID)
	}
	if len(voters) == 2 {
		voters = append(voters, clusteragent.Control)
	}
	why := map[string]string{}
	wants := map[string]guard{}
	for _, m := range up {
		then := slices.Clone(svcs)
		here := placedOn(m, svcs)
		// Those that only a copy can save come first, then the big ones.
		slices.SortStableFunc(here, func(a, b clusterService) int {
			return cmp.Or(cmp.Compare(b.FailoverLossMinutes, a.FailoverLossMinutes), b.Spec.MemoryMB-a.Spec.MemoryMB)
		})
		for _, v := range here {
			if v.Spec.Persistent && v.FailoverLossMinutes == 0 {
				continue
			}
			g := guards[v.ID]
			// One that is silent for a moment stays what it is.
			if stays := g.live() && g.Owner == m.ID && g.Standby != m.ID && member[g.Standby]; len(up) < 2 && !stays {
				why[v.ID] = "no other server is there that could take it"
				continue
			}
			to, err := clusterMachine{}, error(nil)
			if i := slices.IndexFunc(ms, func(o clusterMachine) bool {
				return g.Owner == m.ID && o.ID == g.Standby && o.ID != m.ID && member[o.ID] && !o.Drained && room(o, then) >= v.Spec.MemoryMB
			}); i >= 0 {
				to = ms[i]
			} else if to, err = s.place(up, then, v.Name, v.Spec.MemoryMB, m.ID); err != nil {
				why[v.ID] = strings.TrimPrefix(err.Error(), core.ErrInvalid.Error()+": ")
				continue
			}
			then[slices.IndexFunc(then, func(o clusterService) bool { return o.ID == v.ID })].MachineID = to.ID
			wants[v.ID] = guard{ID: v.ID, ClusterID: clusterID, Owner: m.ID, Standby: to.ID, Voters: voters, Loss: v.FailoverLossMinutes * 60}
		}
	}
	keeps := func(g, w guard) bool {
		// A server that is silent for a moment changes nothing; one that has
		// joined, or is back, votes from now on.
		for _, id := range g.Voters {
			if id != clusteragent.Control && !member[id] {
				return false
			}
		}
		for _, id := range w.Voters {
			if id != clusteragent.Control && !slices.Contains(g.Voters, id) {
				return false
			}
		}
		return g.Owner == w.Owner && g.Standby == w.Standby && g.Loss == w.Loss && g.StorePath == w.StorePath && !g.Voted && (g.State == guardOn || g.State == guardTelling)
	}
	for _, v := range svcs {
		g, w := guards[v.ID], wants[v.ID]
		if w.ID == "" {
			// If its server is gone, that is what the epoch is for. It can have
			// died since it was asked, so an answer to the last question is not enough.
			there := slices.ContainsFunc(up, func(m clusterMachine) bool { return m.ID == v.MachineID })
			if g.live() && (there || errors.Is(s.agent(v.MachineID).err, errNoAgent)) {
				_ = s.suspend(ctx, ms, svcs, v.ID)
			}
			continue
		}
		path, building := s.spareFor(v, w.Standby, ms)
		if path == "" {
			why[v.ID] = building
			if g.live() && g.Standby != w.Standby {
				continue // better the old place than none meanwhile
			}
			if g.live() {
				_ = s.suspend(ctx, ms, svcs, v.ID)
			}
			continue
		}
		if w.StorePath = path; g.live() && keeps(g, w) {
			continue
		}
		if !slices.ContainsFunc(up, func(m clusterMachine) bool { return m.ID == w.Standby }) {
			continue // a moment ago it was there
		}
		if err := s.suspend(ctx, ms, svcs, v.ID); err != nil {
			why[v.ID] = err.Error()
			continue
		}
		// Also higher than any an older record does not know of.
		w.Epoch, w.State = max(g.Epoch+1, s.now().Unix()), guardTelling
		for _, m := range ms {
			st := s.agent(m.ID).status.Services[v.ID]
			w.Epoch = max(w.Epoch, st.Epoch+1, st.Closed+1, st.Voted+1)
		}
		if _, err := s.setGuard(v.ID, g.Epoch, func(g *guard) bool { *g = w; return true }); err != nil {
			why[v.ID] = err.Error()
		}
	}
	errs := s.deliver(ctx, up, ms, svcs)
	if guards, err = s.guards(ctx, clusterID); err != nil {
		return
	}
	more := false
	for _, g := range guards {
		if g.State == guardTelling && errs[g.Owner] == nil && s.agent(g.Owner).status.Services[g.ID].Epoch == g.Epoch {
			_, err := s.setGuard(g.ID, g.Epoch, func(g *guard) bool { g.State = guardOn; return true })
			more = more || err == nil
		}
	}
	if more {
		s.deliver(ctx, up, ms, svcs)
	}
	s.mu.Lock()
	for _, v := range svcs {
		if why[v.ID] == "" {
			delete(s.unarmed, v.ID)
		} else {
			s.unarmed[v.ID] = why[v.ID]
		}
	}
	s.mu.Unlock()
}

// spareFor returns the package of v on the server where it would go on. While
// there is none it says why, and builds it.
func (s *Service) spareFor(v clusterService, machineID string, ms []clusterMachine) (path, why string) {
	var have spare
	if kvGetJSON(context.WithoutCancel(s.ctx), s.store, nsSpares, v.ID, &have) == nil && have.MachineID == machineID && have.Commit == v.Commit {
		return have.StorePath, ""
	}
	i := slices.IndexFunc(ms, func(m clusterMachine) bool { return m.ID == machineID })
	to := ms[i]
	key := v.ID + "/" + machineID + "/" + v.Commit
	s.mu.Lock()
	defer s.mu.Unlock()
	if at, ok := s.spareTries[key]; ok && s.now().Before(at.next) {
		return "", at.why
	}
	try := spareTry{why: "its package is still to be built on " + to.Name, next: s.now().Add(s.tm.clusterTick)}
	if s.spareBusy[v.ClusterID] {
		return "", try.why
	}
	s.spareBusy[v.ClusterID] = true
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		log := &tailBuffer{max: 2000}
		path, err := s.buildService(s.ctx, v, to, log)
		if err == nil {
			err = kvPutJSON(s.ctx, s.store, nsSpares, v.ID, spare{to.ID, v.Commit, path})
		}
		if err == nil {
			s.rem.clusterTidy(s.ctx, to, v.ID, v.Commit)
			s.rem.cleanup(s.ctx, to, v.ProjectID, v.Commit)
			defer s.wakeLook(v.ClusterID)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.spareBusy, v.ClusterID)
		delete(s.spareTries, key)
		if err != nil && s.ctx.Err() == nil {
			s.spareTries[key] = spareTry{why: "its package cannot be built on " + to.Name + ": " + lastLine(err.Error()), next: s.now().Add(clusterRetry)}
		}
	}()
	return "", try.why
}

type spareTry struct {
	why  string
	next time.Time
}

// ----------------------------------------------------------------- vouching

// vouch is the vote of Galactus in clusters where only two servers are there. It
// does not wait for the cluster lock: a restore holds that for hours, and a
// service whose server hears of nobody stops.
func (s *Service) vouch() {
	guards, err := s.guards(s.ctx, "")
	if err != nil {
		return
	}
	ms, err := s.clusterMachines(s.ctx, "")
	if err != nil {
		return
	}
	machine := map[string]clusterMachine{}
	for _, m := range ms {
		machine[m.ID] = m
	}
	grants := map[string][]clusteragent.Ref{}
	votes := map[string][]clusteragent.Ref{}
	for _, g := range guards {
		if !g.live() || !slices.Contains(g.Voters, clusteragent.Control) {
			continue
		}
		if g.Voted {
			votes[g.Standby] = append(votes[g.Standby], g.ref())
		} else {
			grants[g.Owner] = append(grants[g.Owner], g.ref())
		}
	}
	var wg sync.WaitGroup
	for id, refs := range grants {
		m, ok := machine[id]
		if !ok {
			continue
		}
		wg.Go(func() {
			a := s.agent(id)
			if _, err := s.tell(s.ctx, m, clusteragent.Tell{Grants: refs, Boot: a.status.Boot, Clock: a.status.Clock}); err == nil || s.ctx.Err() != nil {
				return
			}
			// What it was told last counts from before its last answer.
			if s.now().Sub(s.agent(id).heard) < max(s.tm.clusterGone, s.tm.agent.Floor()) {
				return
			}
			for _, r := range refs {
				g, err := s.setGuard(r.ID, r.Epoch, func(g *guard) bool {
					was := g.Voted
					g.Voted = g.Voted || g.State == guardOn
					return g.Voted != was
				})
				if to, ok := machine[g.Standby]; ok && err == nil && g.Voted && g.Epoch == r.Epoch {
					_, _ = s.tell(s.ctx, to, clusteragent.Tell{Votes: []clusteragent.Ref{r}})
				}
			}
		})
	}
	for id, refs := range votes {
		if m, ok := machine[id]; ok {
			wg.Go(func() { _, _ = s.tell(s.ctx, m, clusteragent.Tell{Votes: refs}) })
		}
	}
	wg.Wait()
}

func (s *Service) startVouching() {
	if s.tm.vouch <= 0 {
		return
	}
	s.background(func() {
		for s.sleep(s.ctx, s.tm.vouch) {
			s.vouch()
		}
	})
}

// known is knownEpochs of a cluster.
func (s *Service) known(ctx context.Context, clusterID string) map[string]int64 {
	guards, err := s.guards(ctx, clusterID)
	if err != nil {
		return nil
	}
	return knownEpochs(guards)
}

// wakeLook has a cluster looked at as soon as nothing changes it.
func (s *Service) wakeLook(clusterID string) {
	if s.tm.clusterTick <= 0 {
		return
	}
	s.background(func() {
		if unlock, err := s.lockCluster(s.ctx, clusterID); err == nil {
			unlock()
			s.lookAt(clusterID)
			s.publishClusters()
		}
	})
}

// guardedLocked: another server may still go on with v by itself, so nobody has
// to decide yet.
func (s *Service) guardedLocked(g guard, v clusterService) bool {
	if g.State != guardOn || g.Owner != v.MachineID || s.agents[g.Standby].err != nil {
		return false
	}
	return s.now().Sub(s.clusterSeen[v.MachineID].ok) < s.tm.clusterGone+s.tm.takeover
}

// guarded: another server goes on with v by itself, so Galactus need not hurry.
func (s *Service) guarded(v clusterService) bool {
	guards, err := s.guards(s.ctx, v.ClusterID)
	g := guards[v.ID]
	return err == nil && g.State == guardOn && g.Owner == v.MachineID && s.agent(g.Standby).err == nil
}

// ------------------------------------------------------- if its server died

// ifLost says what would become of v if its server died now. all are the
// machines and services of its cluster.
func (s *Service) ifLost(v clusterService, ms []clusterMachine, svcs []clusterService, guards map[string]guard, lastBackup time.Time) *core.IfLost {
	var from clusterMachine
	for _, m := range ms {
		if m.ID == v.MachineID {
			from = m
		}
	}
	if _, _, down := s.machineDown(from.ID); down {
		return nil // it has happened
	}
	after := max(1, int(s.tm.clusterGone.Minutes()))
	s.mu.Lock()
	why := s.unarmed[v.ID]
	s.mu.Unlock()
	g := guards[v.ID]
	standby := machineByID(ms, g.Standby)
	on := g.State == guardOn && g.Owner == v.MachineID && standby != ""
	a := s.agent(g.Standby)
	if on && a.err != nil {
		on, why = false, standby+", which would take it, does not answer"
	}
	st := a.status.Services[v.ID]
	alone := !slices.Contains(g.Voters, clusteragent.Control)
	stays := func(why string) *core.IfLost {
		return &core.IfLost{Does: core.LostWaits, Why: why, Text: "It would be down until the server is back or you decide: " + why + "."}
	}
	needs := " This works without Galactus too."
	if !alone {
		needs = " With only two servers there, this needs Galactus to be up."
	}
	switch {
	case len(ms) < 2:
		return stays("the cluster has no other server")
	case v.Spec.Persistent && v.FailoverLossMinutes > 0:
		loss := time.Duration(v.FailoverLossMinutes) * time.Minute
		switch old := s.now().Sub(st.CopyAt); {
		case !on:
			return stays("there is no copy of its data to go on with yet, " + cmp.Or(why, "the servers are being told"))
		case st.CopyAt.IsZero():
			err := s.agent(v.MachineID).status.Services[v.ID].CopyError
			if err != "" {
				return stays("its data could not be copied to " + standby + " yet: " + err)
			}
			return stays("its data is being copied to " + standby + " for the first time")
		case old > loss+s.tm.clusterTick+10*time.Second:
			said := "its copy on " + standby + " is from " + st.CopyAt.UTC().Format("2 Jan 15:04 UTC") + ", older than you allow"
			if err := s.agent(v.MachineID).status.Services[v.ID].CopyError; err != "" {
				said += " (" + err + ")"
			}
			return stays(said)
		}
		return &core.IfLost{Does: core.LostCopy, MachineID: g.Standby, AfterMinutes: after, LossMinutes: v.FailoverLossMinutes, NeedsGalactus: !alone,
			Text: fmt.Sprintf("After about %s it would go on on %s with a copy of its data. What was written in the last %s could be lost.%s", minutes(after+1), standby, minutes(v.FailoverLossMinutes), needs)}
	case v.Spec.Persistent && v.FailoverMinutes > 0:
		if lastBackup.IsZero() {
			return stays("there is no backup it could start from")
		}
		to, err := s.place(ms, svcs, v.Name, v.Spec.MemoryMB, v.MachineID)
		if err != nil {
			return stays(strings.TrimPrefix(err.Error(), core.ErrInvalid.Error()+": "))
		}
		return &core.IfLost{Does: core.LostBackup, MachineID: to.ID, AfterMinutes: v.FailoverMinutes, NeedsGalactus: true,
			Text: fmt.Sprintf("After %s Galactus would start it on another server from its latest backup. Everything written since that backup would be lost.", minutes(v.FailoverMinutes))}
	case v.Spec.Persistent:
		return stays("it has data and is set to wait for you")
	case on:
		return &core.IfLost{Does: core.LostMoves, MachineID: g.Standby, AfterMinutes: after, NeedsGalactus: !alone,
			Text: fmt.Sprintf("After about %s it would run on %s.%s", minutes(after+1), standby, needs)}
	}
	to, err := s.place(ms, svcs, v.Name, v.Spec.MemoryMB, v.MachineID)
	if err != nil {
		return stays(strings.TrimPrefix(err.Error(), core.ErrInvalid.Error()+": "))
	}
	return &core.IfLost{Does: core.LostMoves, MachineID: to.ID, AfterMinutes: after, NeedsGalactus: true, Why: why,
		Text: fmt.Sprintf("After about %s Galactus would build and start it on another server.", minutes(after))}
}

func minutes(n int) string {
	switch {
	case n == 1:
		return "1 minute"
	case n%60 == 0 && n > 60:
		return fmt.Sprintf("%d hours", n/60)
	case n == 60:
		return "1 hour"
	}
	return fmt.Sprintf("%d minutes", n)
}

// ----------------------------------------------------------- on the machine

// agentProgram is the agent for one kind of system.
type agentProgram struct {
	path string
	sum  string // of the file
	// name is what it is called on the machines. It changes also with the unit.
	name string
}

// agentPrograms reads what the configuration has for each system.
// Deployments work without, so one that is missing does not keep galactusd from
// starting.
func agentPrograms(paths map[string]string) map[string]agentProgram {
	out := map[string]agentProgram{}
	for system, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			slog.Error("deploy: servers do not take over from each other without this", "system", system, "err", err)
			continue
		}
		sum := sha256.Sum256(b)
		all := sha256.Sum256([]byte(hex.EncodeToString(sum[:]) + agentService("", "") + expireScript))
		out[system] = agentProgram{path, hex.EncodeToString(sum[:]), hex.EncodeToString(all[:16])}
	}
	return out
}

const agentUnit = "galactus-cluster-agent.service"

// agentService is the unit of the agent. When the agent ends and does not come
// back in time, ExecStopPost stops what may not run without it: its lease is the
// file's content, in nanoseconds since the boot.
func agentService(program, run string) string {
	return `# Written by Galactus; changes are overwritten.
[Unit]
Description=Galactus: failover between the servers of the cluster
After=network-online.target galactus-cluster-net.service
Wants=network-online.target
StartLimitIntervalSec=0

[Service]
Type=notify
ExecStart=` + program + ` run
ExecStopPost=/bin/sh ` + filepath.Dir(program) + `/expire.sh
Environment=PATH=/run/current-system/sw/bin:/run/wrappers/bin:/usr/bin:/bin
Restart=always
RestartSec=1
WatchdogSec=60
TimeoutStopSec=30
RuntimeDirectory=` + filepath.Base(run) + `
RuntimeDirectoryPreserve=yes
UMask=0022

[Install]
WantedBy=multi-user.target
`
}

const expireScript = `read -r up _ </proc/uptime
for f in "${RUNTIME_DIRECTORY:-/run/galactus-cluster-agent}"/go-*; do
  [ -e "$f" ] || continue
  until=$(cat "$f")
  [ "$((until / 1000000000))" -le "${up%.*}" ] || continue
  rm -f "$f"
  u=` + clusterPrefix + `${f##*/go-}.service
  timeout 15 systemctl stop "$u" || systemctl kill -s KILL "$u"
done
`

func (r *sshRemote) clusterTell(ctx context.Context, t clusterMachine, tell clusteragent.Tell) (st clusteragent.Status, err error) {
	program := r.agents[t.System]
	in, err := json.Marshal(tell)
	if err != nil {
		return st, err
	}
	dir := r.cluster.base + "/agent/bin"
	say := func() (int, error) {
		file := shellQuote(dir + "/" + cmp.Or(program.name, "current"))
		script := "{\n[ -x " + file + " ] || exit 3\nexec " + file + " tell\n}\n"
		if program.name != "" {
			unit := r.cluster.units + "/" + agentUnit
			script = "{\n[ -x " + file + " ] && grep -qF " + shellQuote("ExecStart="+dir+"/"+program.name+" ") + " " + shellQuote(unit) + " || exit 3\n" +
				"systemctl -q is-active " + agentUnit + " || systemctl start " + agentUnit + " >&2\n" +
				"exec " + file + " tell\n}\n"
		}
		var out bytes.Buffer
		errs := &tailBuffer{max: 2000}
		err := r.script(ctx, t, "asking the failover agent", script, false, bytes.NewReader(in), &out, errs)
		if code := exitCode(err); code > 0 {
			return code, fmt.Errorf("%w: %s", err, lastLine(errs.String()))
		} else if err != nil {
			return -1, err
		}
		return 0, json.Unmarshal(out.Bytes(), &st)
	}
	code, err := say()
	if code != 3 {
		return st, err
	}
	if program.name == "" {
		return st, errNoAgent
	}
	if err := r.installAgent(ctx, t, program, dir); err != nil {
		return st, fmt.Errorf("bringing the failover agent to %s: %w", t.Name, err)
	}
	_, err = say()
	return st, err
}

// installAgent brings the agent to a machine, or a new version of it. What runs
// there is not touched: its lease goes on while the agent restarts.
func (r *sshRemote) installAgent(ctx context.Context, t clusterMachine, p agentProgram, dir string) error {
	f, err := os.Open(p.path)
	if err != nil {
		return err
	}
	defer f.Close()
	errs := &tailBuffer{max: 2000}
	fail := func(err error) error {
		if err != nil && errs.String() != "" {
			return fmt.Errorf("%w: %s", err, lastLine(errs.String()))
		}
		return err
	}
	file := dir + "/" + p.name
	if err := r.script(ctx, t, "copying the agent", `{
set -eu; umask 022
D=`+shellQuote(dir)+`
mkdir -p "$D"; chmod 755 "$D"
if [ -x `+shellQuote(file)+` ]; then cat >/dev/null; exit 0; fi
cat > "$D/new"
echo `+shellQuote(p.sum+"  "+dir+"/new")+` | sha256sum -c --quiet >&2
chmod 755 "$D/new"; mv "$D/new" `+shellQuote(file)+`
exit 0
}
`, false, f, io.Discard, errs); err != nil {
		return fail(err)
	}
	unit := agentService(file, r.cluster.run+"/galactus-cluster-agent")
	return fail(r.script(ctx, t, "starting the agent", `set -eu; umask 022
D=`+shellQuote(dir)+`
U=`+shellQuote(r.cluster.units)+`
put() { cat > "$1.new"; mv "$1.new" "$1"; }
`+put(dir+"/expire.sh", expireScript, "")+put(r.cluster.units+"/"+agentUnit, unit, "")+`
mkdir -p "$U/multi-user.target.wants"
ln -sfn ../`+agentUnit+` "$U/multi-user.target.wants/`+agentUnit+`"
systemctl daemon-reload
systemctl restart `+agentUnit+`
ln -sfn `+shellQuote(p.name)+` "$D/current"
for f in "$D"/*; do
  case "${f##*/}" in `+p.name+` | current | expire.sh) ;; *) rm -f "$f" ;; esac
done
`, false, nil, io.Discard, errs))
}

// knownEpochs are, for clusterSync, the takeovers that are in the records: what
// a machine took over since is not to be stopped.
func knownEpochs(guards map[string]guard) map[string]int64 {
	out := map[string]int64{}
	for id, g := range guards {
		if out[id] = g.Epoch; g.live() {
			out[id]--
		}
	}
	return out
}
