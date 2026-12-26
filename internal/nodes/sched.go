package nodes

// Scheduling rule.
//
// Eligibility. A job can run on a node when the node's reported capabilities
// satisfy the job's needs and its cores and memory fit within the limits the
// user set for the node (or the default of half the machine), which never cover
// what the machine keeps for itself (proto.Reserve). A request no
// enrolled node is eligible for is refused with core.NoCapacityError; whether
// a node is online, paused or busy never refuses a job, it only makes it wait.
//
// Admission. A job is placed on an eligible node that is online and not
// paused when both hold:
//   - reservation: the cores and memory reserved by the jobs already placed
//     there plus this job's do not exceed the limits. A job that asks for no
//     cores reserves defaultJobCores; one that asks for no memory reserves
//     none.
//   - job cap: the node has fewer than maxJobs(limit) = max(1,
//     ceil(Tunables.MaxJobsFactor x core limit)) open jobs. The cap is what
//     bounds jobs with small fractional core requests, which the reservation
//     alone would let pile up.
//   - the machine is not short of memory or disk space (core.Node.Short): it
//     has more memory available than the reserve it keeps for itself plus what
//     the job reserves. This is the one place where live load decides, because
//     the programs of the machine's user are in no reservation.
//   - its helper is not about to restart as a newer version, for which it
//     waits until the running jobs have ended (proto.Load.Updating).
//   - the node is not kept free for another job (see Aging) and no earlier
//     attempt to start this job there was interrupted (see Run).
//
// Jobs of a node that lost its connection keep their reservation while they
// wait for it to reconnect. When the user lowers the limits below what the
// placed jobs reserve, those jobs keep running (the helper squeezes them) and
// nothing new is placed there until enough of them have ended.
//
// Order. Whenever something changes (job queued or ended, node connected or
// gone, limits, load or capabilities changed) the queue is walked in this
// order and every job that is admitted somewhere is placed:
//  1. Age class, oldest first. The class is the waiting time divided by
//     Service.ageClass (15 s), capped at maxAgeClass, so jobs that arrived
//     about together are equals and no job is overtaken forever by newer ones.
//  2. Within a class, round-robin over sessions: every session's first job,
//     then every session's second, and so on. A session that queues twenty
//     jobs gets one slot per round like a session that queues one.
//  3. Within a round, the session that was served longest ago goes first.
//  4. Creation order.
//
// A job that is not admitted anywhere right now does not hold back the jobs
// behind it: smaller jobs may pass a large one.
//
// Aging. Passing alone would starve a large job for as long as smaller ones
// keep arriving. So a job that has waited for Tunables.StarvationAfter (5
// minutes) gets one node kept free for it:
//   - The node is chosen once, among the nodes that are online, not paused,
//     eligible for the job and not kept free for an older job: the one with
//     the fewest open jobs, then the most free cores, then the name. Nodes
//     on which the detached jobs alone leave too little room are skipped,
//     because detached jobs (dev servers) may never end and nothing is
//     evicted; if that leaves no node, the job has no reservation and keeps
//     waiting like before.
//   - While a node is kept free, no other job is admitted to it, detached or
//     not: job durations are unknown, so the only thing that lets the
//     waiting job fit for certain is to let the node drain. The jobs running
//     there finish normally.
//   - The waiting job is still placed on any other node that admits it first.
//   - The node is released when the job is placed or ends, or when the node
//     goes offline, is paused, removed or stops being eligible; the job then
//     gets another node on the next pass.
//   - Jobs are considered oldest first and each node is kept free for one
//     job, so with n nodes at most n old jobs hold a node and every waiting
//     job eventually becomes the oldest.
//
// The cost is idle capacity on the kept node while it drains, which is why
// the bound is minutes and not seconds.
//
// Among the nodes that admit a job the best is chosen: a platform the
// project's toolchain is declared for before one it is not (JobRequest.
// Unprepared), mains power before battery, then the one that gets most of this
// job done per second (measured speed times what is idle there, see
// proto.CPU.Power; other programs on the machine count as busy), then the most
// free cores and memory, then the name. A node that already holds the
// workspace counts as faster than it is, by what a move costs (moveFactor):
// the session moves only to a machine that is clearly faster.

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const (
	// defaultJobCores is what a job without an explicit core request counts
	// for when deciding how many jobs fit on a node. The job itself is still
	// started with "whatever is free" (JobSpec.Cores zero).
	defaultJobCores = 1.0
	// maxAgeClass caps the age classes: beyond it all waiting jobs are equals
	// and only the round-robin orders them.
	maxAgeClass = 4
	// capacityEps absorbs float rounding when fractional cores are summed.
	capacityEps = 1e-9
)

// effectiveLimits is what the agent may use on a node.
func effectiveLimits(n core.Node) (cores float64, mem uint64) { return n.Granted() }

func pinned(n core.Node, pin string) bool {
	return pin == "" || n.ID == pin || strings.EqualFold(n.Name, pin)
}

// mismatches lists, in words the agent can act on, every reason a node can
// never run a job with these needs given its hardware, its user-set limits
// and what its owner allows. Empty means the node qualifies. Whether the node is online, paused
// or busy is not considered here: those pass.
func mismatches(n core.Node, needs core.JobNeeds) []string {
	caps := n.Capabilities
	if caps.OS == "" && caps.Arch == "" && caps.CPU.Threads == 0 {
		return []string{"has never connected, so its capabilities are unknown"}
	}
	var out []string
	if why := caps.Refusal(); why != "" {
		out = append(out, "refuses every job: "+why)
	}
	if needs.OS != "" && !strings.EqualFold(needs.OS, caps.OS) {
		out = append(out, fmt.Sprintf("os is %s, job needs %s", caps.OS, needs.OS))
	}
	if needs.Arch != "" && !strings.EqualFold(needs.Arch, caps.Arch) {
		out = append(out, fmt.Sprintf("arch is %s, job needs %s", caps.Arch, needs.Arch))
	}
	if wantsGPU(needs) {
		if r := gpuMismatch(caps.GPUs, needs); r != "" {
			out = append(out, r)
		}
	}
	if needs.Display || needs.RealDisplay {
		if why := caps.JobDisplayRefusal(needs.RealDisplay); why != "" {
			out = append(out, why)
		}
	}
	if needs.KVM && !caps.KVM {
		out = append(out, "KVM is not usable")
	} else if needs.KVM && !caps.KVMJobs {
		out = append(out, "its helper is too old to give jobs KVM; it can once the helper is updated")
	}
	if missing := missingFolded(needs.CPUFlags, caps.CPU.Flags); len(missing) > 0 {
		out = append(out, "CPU lacks "+strings.Join(missing, ", "))
	}
	cores, mem := effectiveLimits(n)
	if needs.Cores > cores {
		out = append(out, fmt.Sprintf("job needs %s cores, but only %s may be used here (%s; the machine has %d threads)",
			fmtCores(needs.Cores), fmtCores(cores), limitSource(n.Limits.Cores != 0, n.Limits.Cores > cores, "threads"), caps.CPU.Threads))
	}
	if needs.MemoryBytes > mem {
		out = append(out, fmt.Sprintf("job needs %s memory, but only %s may be used here (%s; the machine has %s)",
			fmtBytes(needs.MemoryBytes), fmtBytes(mem), limitSource(n.Limits.MemoryBytes != 0, n.Limits.MemoryBytes > mem, "memory"), fmtBytes(caps.MemoryBytes)))
	}
	return out
}

func limitSource(set, capped bool, what string) string {
	if capped {
		return "the rest is kept free for the system"
	}
	if set {
		return "limit set by the user"
	}
	return "default limit of half its " + what + ", the user can raise it"
}

func gpuMismatch(gpus []proto.GPU, needs core.JobNeeds) string {
	if len(gpus) == 0 {
		return "has no GPU"
	}
	for _, g := range gpus {
		if needs.GPUVendor != "" && !strings.EqualFold(needs.GPUVendor, g.Vendor) {
			continue
		}
		if g.VRAMBytes < needs.MinVRAM {
			continue
		}
		apis := make([]string, 0, len(g.APIs))
		for a := range g.APIs {
			apis = append(apis, a)
		}
		if len(missingFolded(needs.GPUAPIs, apis)) > 0 {
			continue
		}
		return ""
	}
	var want []string
	if needs.GPUVendor != "" {
		want = append(want, "vendor "+needs.GPUVendor)
	}
	if len(needs.GPUAPIs) > 0 {
		want = append(want, "APIs "+strings.Join(needs.GPUAPIs, "+"))
	}
	if needs.MinVRAM > 0 {
		want = append(want, "at least "+fmtBytes(needs.MinVRAM)+" VRAM")
	}
	have := make([]string, 0, len(gpus))
	for _, g := range gpus {
		apis := make([]string, 0, len(g.APIs))
		for a := range g.APIs {
			apis = append(apis, a)
		}
		sort.Strings(apis)
		have = append(have, fmt.Sprintf("%s %q with %s VRAM and APIs [%s]", g.Vendor, g.Model, fmtBytes(g.VRAMBytes), strings.Join(apis, " ")))
	}
	return fmt.Sprintf("no GPU with %s (it has %s)", strings.Join(want, ", "), strings.Join(have, "; "))
}

// missingFolded returns the wanted entries not present in have, ignoring case.
func missingFolded(want, have []string) []string {
	if len(want) == 0 {
		return nil
	}
	set := make(map[string]bool, len(have))
	for _, h := range have {
		set[strings.ToLower(h)] = true
	}
	var missing []string
	for _, w := range want {
		if !set[strings.ToLower(w)] {
			missing = append(missing, w)
		}
	}
	return missing
}

func fmtCores(c float64) string { return strings.TrimSuffix(fmt.Sprintf("%.1f", c), ".0") }

func fmtBytes(b uint64) string {
	const gib = 1 << 30
	if b < gib/10 {
		return fmt.Sprintf("%d MiB", b>>20)
	}
	return fmt.Sprintf("%.1f GiB", float64(b)/gib)
}

func describeNeeds(n core.JobNeeds) string {
	var p []string
	if n.Node != "" {
		p = append(p, "node="+n.Node)
	}
	if n.OS != "" {
		p = append(p, "os="+n.OS)
	}
	if n.Arch != "" {
		p = append(p, "arch="+n.Arch)
	}
	if wantsGPU(n) {
		g := "gpu"
		if n.GPUVendor != "" {
			g += " vendor=" + n.GPUVendor
		}
		if len(n.GPUAPIs) > 0 {
			g += " apis=" + strings.Join(n.GPUAPIs, "+")
		}
		if n.MinVRAM > 0 {
			g += " vram>=" + fmtBytes(n.MinVRAM)
		}
		p = append(p, g)
	}
	if n.RealDisplay {
		p = append(p, "the machine's own display")
	} else if n.Display {
		p = append(p, "display")
	}
	if n.KVM {
		p = append(p, "kvm")
	}
	if len(n.CPUFlags) > 0 {
		p = append(p, "cpu flags="+strings.Join(n.CPUFlags, "+"))
	}
	if n.Cores > 0 {
		p = append(p, "cores="+fmtCores(n.Cores))
	}
	if n.MemoryBytes > 0 {
		p = append(p, "memory="+fmtBytes(n.MemoryBytes))
	}
	if len(p) == 0 {
		return "no special requirements"
	}
	return strings.Join(p, ", ")
}

// explainNoCapacity builds the error for needs no node in the list satisfies.
// It returns nil if at least one does. The text is read by the agent, which
// has to decide from it how to change its request.
func explainNoCapacity(nodes []core.Node, needs core.JobNeeds) error {
	e := &core.NoCapacityError{Needs: describeNeeds(needs), Excluded: map[string][]string{}}
	if len(nodes) == 0 {
		return e // Error() says that no nodes are enrolled
	}
	names := make([]string, 0, len(nodes))
	considered := 0
	for _, n := range nodes {
		names = append(names, n.Name)
		if !pinned(n, needs.Node) {
			continue
		}
		considered++
		why := mismatches(n, needs)
		if len(why) == 0 {
			return nil
		}
		e.Excluded[n.Name] = why
	}
	if considered == 0 {
		e.Excluded[needs.Node] = []string{fmt.Sprintf("there is no node with this name or ID (enrolled nodes: %s)", strings.Join(names, ", "))}
	}
	return e
}

func (s *Service) eligibilityLocked(needs core.JobNeeds) error {
	return explainNoCapacity(s.listLocked(), needs)
}

// candidate is a node that could start the job right now.
type candidate struct {
	ns         *nodeState
	unprepared bool
	onBattery  bool
	power      float64 // raised by moveFactor where the workspace is
	freeCores  float64
	freeMem    uint64
}

// better orders candidates by the last part of the scheduling rule. The name
// makes the order total, so placement is deterministic.
func (a candidate) better(b candidate) bool {
	if a.unprepared != b.unprepared {
		return !a.unprepared
	}
	if a.onBattery != b.onBattery {
		return !a.onBattery
	}
	if a.power != b.power {
		return a.power > b.power
	}
	if a.freeCores != b.freeCores {
		return a.freeCores > b.freeCores
	}
	if a.freeMem != b.freeMem {
		return a.freeMem > b.freeMem
	}
	return a.ns.node.Name < b.ns.node.Name
}

// moveFactor is how many times as fast another node must be before a session
// leaves the one that holds its workspace, a tree of size bytes (0: unknown).
// The half on top of the speed is for the build caches that stay behind; every
// GiB to copy adds as much as the whole speed, because a home connection takes
// minutes for it.
func moveFactor(size int64) float64 {
	return min(1.5+float64(size)/(1<<30), 4)
}

// jobCores is what a job counts for on a node whose limit is limit.
func jobCores(j *job, limit float64) float64 {
	if j.reserveCores > 0 {
		return j.reserveCores
	}
	return min(defaultJobCores, limit)
}

// usedLocked sums what the jobs placed on a node reserve; with detachedOnly
// only what its detached jobs do.
func usedLocked(ns *nodeState, limCores float64, detachedOnly bool) (cores float64, mem uint64) {
	for _, o := range ns.jobs {
		if detachedOnly && !o.rec.Detach {
			continue
		}
		cores += jobCores(o, limCores)
		mem += o.reserveMem
	}
	return cores, mem
}

// scoped reports whether the job is somebody's, who may not use every node.
func (j *job) scoped() bool { return j.scope != "" || len(j.writers) > 0 }

// denied reports whether the user the job's session works for, or who wrote
// what it was working on, may not use the node. The answer can change while the job waits: a node is shared or
// withdrawn at any time.
func (j *job) denied(n core.Node) bool {
	if !j.scoped() || j.s.Access == nil {
		return false
	}
	for _, user := range append([]string{j.scope}, j.writers...) {
		if !j.s.Access.MayUse(j.s.bg, user, core.KindNode, n.ID) {
			return true
		}
	}
	return false
}

// nodeFit says why a node can or cannot start a job right now.
type nodeFit int

const (
	fitNever    nodeFit = iota // not eligible: pinned elsewhere or capabilities do not match
	fitBarred                  // an earlier start of this job there was interrupted
	fitOffline                 //
	fitPaused                  //
	fitReserved                // kept free for an older job
	fitBusy                    // reservation or job cap
	fitShort                   // the machine itself is short of memory or disk space
	fitUpdating                // its helper is about to restart as a newer version
	fitOK
)

// wrongScreenLocked reports whether a job that asks for a display would open
// its windows on the desktop of whoever uses n, although a machine is up that
// gives it a display of its own. Naming a system or a machine overrules it.
func (s *Service) wrongScreenLocked(j *job, n core.Node) bool {
	needs := j.req.Needs
	if !needs.Display || needs.RealDisplay || needs.OS != "" || needs.Node != "" || n.Capabilities.VirtualDisplay {
		return false
	}
	for _, o := range s.nodes {
		if o.conn != nil && !o.node.Limits.Paused && o.node.Capabilities.VirtualDisplay && !j.denied(o.node) && !j.barred[o.node.ID] && len(mismatches(o.node, needs)) == 0 {
			return true
		}
	}
	return false
}

// fitLocked classifies a node for a job. The candidate is only filled for
// fitOK.
func (s *Service) fitLocked(j *job, ns *nodeState) (nodeFit, candidate) {
	n := ns.node
	switch {
	case j.denied(n) || !pinned(n, j.req.Needs.Node) || len(mismatches(n, j.req.Needs)) > 0 || s.wrongScreenLocked(j, n):
		return fitNever, candidate{}
	case j.barred[n.ID]:
		return fitBarred, candidate{}
	case ns.conn == nil:
		return fitOffline, candidate{}
	case n.Limits.Paused:
		// A paused node starts no new jobs; the job waits for another node
		// or for the user to resume this one.
		return fitPaused, candidate{}
	case ns.reservedFor != nil && ns.reservedFor != j:
		return fitReserved, candidate{}
	}
	limCores, limMem := effectiveLimits(n)
	if len(ns.jobs) >= s.maxJobs(limCores) {
		return fitBusy, candidate{}
	}
	usedCores, usedMem := usedLocked(ns, limCores, false)
	if usedCores+jobCores(j, limCores) > limCores+capacityEps || usedMem+j.reserveMem > limMem {
		return fitBusy, candidate{}
	}
	if n.Short(j.reserveMem) != "" {
		return fitShort, candidate{}
	}
	if n.Load.Updating {
		return fitUpdating, candidate{}
	}
	cpu := n.Capabilities.CPU
	freeCores := limCores - max(usedCores, n.Load.JobCores)
	idle := min(freeCores, n.Load.FreeThreads(cpu, limCores))
	want := j.reserveCores
	if want == 0 {
		want = idle // it takes whatever is free
	}
	power := cpu.Power(want, idle)
	if ns.hasSynced(j.spec.WorkspaceID) {
		power *= moveFactor(s.treeSize[j.spec.WorkspaceID])
	}
	return fitOK, candidate{
		ns:         ns,
		unprepared: slices.Contains(j.req.Unprepared, n.Capabilities.OS+"/"+n.Capabilities.Arch),
		onBattery:  n.Load.OnBattery,
		power:      power,
		freeCores:  freeCores,
		freeMem:    limMem - min(limMem, max(usedMem, n.Load.JobMemoryBytes)),
	}
}

// pickLocked returns the best node that can start j now, or nil together
// with a short phrase saying what the job waits for.
//
// Admission is by reservation: the cores and memory of the jobs placed on a
// node may not exceed its limits. Live load is deliberately only used to rank
// nodes, not to admit, because it lags and would make placement erratic; a
// machine that is short of memory or disk space is the exception.
func (s *Service) pickLocked(j *job) (*nodeState, string) {
	if ns := s.bestLocked(j); ns != nil {
		return ns, ""
	}
	var why [fitOK][]string
	for _, ns := range s.nodes {
		if fit, _ := s.fitLocked(j, ns); fit != fitOK {
			why[fit] = append(why[fit], ns.node.Name)
		}
	}
	return nil, waitDetail(why)
}

// bestLocked is pickLocked without the explanation.
func (s *Service) bestLocked(j *job) *nodeState {
	var best candidate
	for _, ns := range s.nodes {
		fit, c := s.fitLocked(j, ns)
		if fit == fitOK && (best.ns == nil || c.better(best)) {
			best = c
		}
	}
	return best.ns
}

// waitDetail renders what a queued job waits for, e.g. "waiting for a node:
// atlas, forge busy; mac paused". It becomes core.Job.Detail.
func waitDetail(why [fitOK][]string) string {
	var parts []string
	for _, k := range []struct {
		fit  nodeFit
		what string
	}{
		{fitBusy, "busy"},
		{fitShort, "short of memory or disk space"},
		{fitUpdating, "about to update its helper"},
		{fitReserved, "kept free for an older job"},
		{fitPaused, "paused"},
		{fitOffline, "offline"},
		{fitBarred, "skipped after an interrupted start"},
	} {
		names := why[k.fit]
		if len(names) == 0 {
			continue
		}
		sort.Strings(names)
		const show = 3
		list := strings.Join(names[:min(len(names), show)], ", ")
		if len(names) > show {
			list += fmt.Sprintf(" and %d more", len(names)-show)
		}
		parts = append(parts, list+" "+k.what)
	}
	if len(parts) == 0 {
		return "waiting for a node"
	}
	return "waiting for a node: " + strings.Join(parts, "; ")
}

// explainJobLocked is explainNoCapacity for a queued job: it also leaves out
// the nodes the job is barred from.
func (s *Service) explainJobLocked(nodes []core.Node, j *job) error {
	if j.scoped() {
		// Nodes the session's user may not use do not exist for the job, and
		// are not named in what it is told.
		mine := make([]core.Node, 0, len(nodes))
		for _, n := range nodes {
			if !j.denied(n) {
				mine = append(mine, n)
			}
		}
		nodes = mine
	}
	if len(j.barred) == 0 {
		return explainNoCapacity(nodes, j.req.Needs)
	}
	rest := make([]core.Node, 0, len(nodes))
	var barred []core.Node
	for _, n := range nodes {
		if j.barred[n.ID] {
			barred = append(barred, n)
		} else {
			rest = append(rest, n)
		}
	}
	err := explainNoCapacity(rest, j.req.Needs)
	var nc *core.NoCapacityError
	if errors.As(err, &nc) {
		for _, n := range barred {
			if pinned(n, j.req.Needs.Node) {
				nc.Excluded[n.Name] = []string{"an earlier attempt to start this job there was interrupted, and the node may still hold a copy of it"}
			}
		}
	}
	return err
}

// reservableLocked reports whether keeping ns free can ever let j start
// there: the node must be usable now, and its detached jobs, which may never
// end, must leave enough room.
func (s *Service) reservableLocked(j *job, ns *nodeState) bool {
	n := ns.node
	if ns.conn == nil || n.Limits.Paused || j.barred[n.ID] || j.denied(n) || !pinned(n, j.req.Needs.Node) || len(mismatches(n, j.req.Needs)) > 0 || s.wrongScreenLocked(j, n) {
		return false
	}
	// What the machine will have once its jobs are gone.
	drained := n
	if drained.Load.MemoryAvailableBytes > 0 {
		drained.Load.MemoryAvailableBytes += n.Load.JobMemoryBytes
	}
	if drained.Short(j.reserveMem) != "" {
		return false
	}
	limCores, limMem := effectiveLimits(n)
	detached := 0
	for _, o := range ns.jobs {
		if o.rec.Detach {
			detached++
		}
	}
	cores, mem := usedLocked(ns, limCores, true)
	return detached < s.maxJobs(limCores) && cores+jobCores(j, limCores) <= limCores+capacityEps && mem+j.reserveMem <= limMem
}

// reserveLocked maintains the reservations of the Aging rule.
func (s *Service) reserveLocked(now time.Time) {
	for _, ns := range s.nodes {
		j := ns.reservedFor
		if j == nil {
			continue
		}
		if j.ended || j.ns != nil || s.StarvationAfter <= 0 || s.nodes[ns.node.ID] != ns || !s.reservableLocked(j, ns) {
			ns.reservedFor = nil
			j.reservedOn = nil
		}
	}
	if s.StarvationAfter <= 0 {
		return
	}
	// s.queue is in creation order: older jobs choose first.
	for _, j := range s.queue {
		if j.reservedOn != nil || now.Sub(j.rec.CreatedAt) < s.StarvationAfter {
			continue
		}
		var best *nodeState
		var bestFree float64
		for _, ns := range s.nodes {
			if ns.reservedFor != nil || !s.reservableLocked(j, ns) {
				continue
			}
			limCores, _ := effectiveLimits(ns.node)
			used, _ := usedLocked(ns, limCores, false)
			free := limCores - used
			switch {
			case best == nil:
			case len(ns.jobs) != len(best.jobs):
				if len(ns.jobs) > len(best.jobs) {
					continue
				}
			case free != bestFree:
				if free < bestFree {
					continue
				}
			case ns.node.Name >= best.node.Name:
				continue
			}
			best, bestFree = ns, free
		}
		if best != nil {
			best.reservedFor = j
			j.reservedOn = best
			s.log.Info("keeping a node free for a job that waited too long", "job", j.id, "node", best.node.Name,
				"waited", now.Sub(j.rec.CreatedAt).Round(time.Second))
		}
	}
}

// queueOrderLocked returns the queue in the order of the scheduling rule at
// the top of this file.
func (s *Service) queueOrderLocked(now time.Time) []*job {
	type slot struct {
		j      *job
		class  int
		round  int
		served uint64
	}
	type key struct {
		class   int
		session string
	}
	rounds := map[key]int{}
	slots := make([]slot, 0, len(s.queue))
	// s.queue is in creation order, so a session's jobs get their rounds in
	// the order they were queued.
	for _, j := range s.queue {
		class := 0
		if s.ageClass > 0 {
			class = int(min(now.Sub(j.rec.CreatedAt)/s.ageClass, maxAgeClass))
		}
		k := key{class, j.req.SessionID}
		slots = append(slots, slot{j, class, rounds[k], s.served[j.req.SessionID]})
		rounds[k]++
	}
	sort.SliceStable(slots, func(a, b int) bool {
		x, y := slots[a], slots[b]
		switch {
		case x.class != y.class:
			return x.class > y.class
		case x.round != y.round:
			return x.round < y.round
		case x.served != y.served:
			return x.served < y.served
		}
		return x.j.seq < y.j.seq
	})
	out := make([]*job, len(slots))
	for i, sl := range slots {
		out[i] = sl.j
	}
	return out
}

// classKey identifies the jobs that are interchangeable for the question
// "which nodes can run this": same needs, no node barred, no node kept free
// for it. The second result is false for a job that is a class of its own.
// One pass over a long queue then asks each question once per class instead
// of once per job, which is what keeps a queue of thousands cheap.
func (j *job) classKey() (string, bool) {
	if len(j.barred) > 0 || j.reservedOn != nil {
		return "", false
	}
	if j.needsKey == "" {
		j.needsKey = fmt.Sprintf("%+v|%s|%q", j.req.Needs, j.scope, j.writers)
	}
	return j.needsKey, true
}

// anyRoomLocked reports whether some node could admit a job at all. It errs
// on the side of yes.
func (s *Service) anyRoomLocked() bool {
	for _, ns := range s.nodes {
		if ns.conn == nil || ns.node.Limits.Paused {
			continue
		}
		limCores, _ := effectiveLimits(ns.node)
		if len(ns.jobs) >= s.maxJobs(limCores) {
			continue
		}
		if used, _ := usedLocked(ns, limCores, false); used < limCores-capacityEps {
			return true
		}
	}
	return false
}

// waitDetailLocked says what a queued job waits for.
func (s *Service) waitDetailLocked(j *job) string {
	ns, why := s.pickLocked(j)
	if ns != nil {
		return "waiting for a node" // it fits: the next pass places it
	}
	if j.reservedOn != nil {
		why += fmt.Sprintf("; %s is kept free for this job until it fits", j.reservedOn.node.Name)
	}
	return why
}

// refreshDetailsLocked brings core.Job.Detail of every queued job up to
// date. It is called at most once per Tunables.DetailInterval, not with every
// scheduling pass: the text is for people.
func (s *Service) refreshDetailsLocked() {
	byClass := map[string]string{}
	for _, j := range s.queue {
		key, shared := j.classKey()
		detail, ok := byClass[key]
		if !shared || !ok {
			detail = s.waitDetailLocked(j)
			if shared {
				byClass[key] = detail
			}
		}
		s.setDetailLocked(j, detail)
	}
}

// scheduleLocked places every queued job that is admitted somewhere now, in
// the order of the scheduling rule. Jobs that no enrolled node can satisfy
// any more (node removed, limits lowered, capabilities changed) fail with
// ErrNoCapacity. It returns the jobs whose record changed; the caller saves
// them after unlocking.
func (s *Service) scheduleLocked() []*job {
	if len(s.queue) == 0 {
		return nil
	}
	var changed []*job
	nodes := s.listLocked()
	now := s.now()

	// Jobs nothing can run any more. finishLocked edits s.queue, hence the copy.
	eligible := map[string]error{}
	for _, j := range slices.Clone(s.queue) {
		key, shared := j.classKey()
		err, ok := eligible[key]
		if !shared || !ok {
			err = s.explainJobLocked(nodes, j)
			if shared {
				eligible[key] = err
			}
		}
		if err != nil {
			j.placeErr = err
			s.finishLocked(j, core.JobFailed, failedExit(reasonStartFailed, err.Error()))
			changed = append(changed, j)
		}
	}

	s.reserveLocked(now)
	// Capacity only shrinks during one pass, so a job (or a whole class of
	// jobs) that found no node is not looked at again.
	waiting := map[*job]bool{}
	noFit := map[string]bool{}
	// Most passes are triggered by something that frees no capacity (a
	// load report, a job queued behind hundreds of others): they end here.
	for len(s.queue) > 0 && s.anyRoomLocked() {
		var placed *job
		for _, j := range s.queueOrderLocked(now) {
			if waiting[j] {
				continue
			}
			key, shared := j.classKey()
			if shared && noFit[key] {
				continue
			}
			ns := s.bestLocked(j)
			if ns == nil {
				waiting[j] = true
				if shared {
					noFit[key] = true
				}
				continue
			}
			for i, q := range s.queue {
				if q == j {
					s.queue = append(s.queue[:i], s.queue[i+1:]...)
					break
				}
			}
			j.ns = ns
			j.attempts++
			j.rec.NodeID = ns.node.ID
			j.rec.Detail = ""
			if j.reservedOn != nil {
				// The node kept free for this job is open to others
				// again, so what found no node before may fit now.
				j.reservedOn.reservedFor = nil
				j.reservedOn = nil
				clear(waiting)
				clear(noFit)
			}
			ns.jobs[j.id] = j
			close(j.placed)
			changed = append(changed, j)
			placed = j
			break
		}
		if placed == nil {
			break
		}
		// The order depends on who was served last, so it is computed
		// again after every placement.
		if len(s.served) > 4096 {
			s.served = map[string]uint64{}
		}
		s.serveSeq++
		s.served[placed.req.SessionID] = s.serveSeq
	}
	if len(s.queue) > 0 {
		s.detailStale = true
		s.armDetailLocked(s.DetailInterval - time.Since(s.detailRefreshed))
	}
	return changed
}

// kick re-runs placement after anything that can change it: a node coming or
// going, a job ending, limits, load or capabilities changing.
func (s *Service) kick() {
	s.mu.Lock()
	changed := s.scheduleLocked()
	s.mu.Unlock()
	s.saveJobs(changed)
}
