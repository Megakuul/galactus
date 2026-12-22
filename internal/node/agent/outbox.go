package agent

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/megakuul/galactus/internal/proto"
)

// How job messages reach the control plane
//
// Every job has an outbox: the ordered list of its state updates, output
// chunks and finally its exit. An entry moves through three stages:
//
//	unsent  -> written on a connection -> acknowledged (dropped)
//
// The protocol has no acknowledgements, and a successful WebSocket write
// only means the bytes reached the kernel. So the helper uses a WebSocket
// ping as a barrier: frames are processed in order, hence a pong proves that
// everything written before the ping was read by the control plane. Until
// then entries are kept, and after a reconnect they are sent again with the
// JobOutput.Seq they had, which the receiver uses to drop what it has seen.
//
// Unsent entries wait in memory up to memLimit per job and beyond that in a
// per-job file on disk. What happens when a bound is reached depends on who
// is waiting for the output:
//
//   - a job that was not started detached has a caller waiting for it. While
//     connected, a full queue blocks the job on its pipe (back-pressure: a
//     200 MiB artifact streamed through stdout must not be buffered or lost
//     because the link is slower than the disk). While disconnected the
//     output spills to disk, so the job keeps running for the grace period.
//   - a detached job (a dev server) never blocks, connected or not. It
//     spills, and when the spill file is full its output is dropped and the
//     job's owner is told how much.

const (
	kindStdout = 1
	kindStderr = 2
	kindState  = 3
	kindExit   = 4

	// entryOverhead is what an entry is counted as on top of its data, so a
	// flood of tiny chunks is bounded too.
	entryOverhead = 64
	// spillBatch is how much is read back from a spill file at a time.
	spillBatch = 1 << 20
)

type entry struct {
	kind byte
	seq  uint64 // output only
	data []byte // raw output bytes, or the JSON payload of a state or exit
}

func (e *entry) size() int { return len(e.data) + entryOverhead }

// wire renders the entry as the JSON text of its envelope. Output is the
// bulk of what a helper sends, so its envelope is assembled by hand: going
// through json.Marshal twice (payload, then envelope) re-scans the base64
// text byte by byte and was the slowest step of an output stream.
func (e *entry) wire(idJSON []byte) []byte {
	switch e.kind {
	case kindStdout, kindStderr:
		stream := "stdout"
		if e.kind == kindStderr {
			stream = "stderr"
		}
		b := make([]byte, 0, 96+len(idJSON)+base64.StdEncoding.EncodedLen(len(e.data)))
		b = append(b, `{"type":"`+string(proto.MsgJobOutput)+`","id":`...)
		b = append(b, idJSON...)
		b = append(b, `,"payload":{"stream":"`+stream+`","seq":`...)
		b = strconv.AppendUint(b, e.seq, 10)
		b = append(b, `,"data":"`...)
		b = base64.StdEncoding.AppendEncode(b, e.data)
		return append(b, `"}}`...)
	}
	t := proto.MsgJobState
	if e.kind == kindExit {
		t = proto.MsgJobExit
	}
	b := make([]byte, 0, 48+len(idJSON)+len(e.data))
	b = append(b, `{"type":"`+string(t)+`","id":`...)
	b = append(b, idJSON...)
	b = append(b, `,"payload":`...)
	b = append(b, e.data...)
	return append(b, '}')
}

// spill is the on-disk part of an outbox: a file of records that is written
// at one end and read at the other, and truncated when it has been read
// completely.
type spill struct {
	path       string
	f          *os.File
	wOff, rOff int64
}

const spillHeader = 13 // kind, seq, length

func (s *spill) append(e entry) error {
	if s.f == nil {
		if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(s.path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		s.f, s.wOff, s.rOff = f, 0, 0
	}
	buf := make([]byte, spillHeader+len(e.data))
	buf[0] = e.kind
	binary.LittleEndian.PutUint64(buf[1:], e.seq)
	binary.LittleEndian.PutUint32(buf[9:], uint32(len(e.data)))
	copy(buf[spillHeader:], e.data)
	if _, err := s.f.WriteAt(buf, s.wOff); err != nil {
		return err
	}
	s.wOff += int64(len(buf))
	return nil
}

func (s *spill) unread() int64 { return s.wOff - s.rOff }

// next reads the oldest unread record.
func (s *spill) next() (entry, error) {
	var h [spillHeader]byte
	if _, err := s.f.ReadAt(h[:], s.rOff); err != nil {
		return entry{}, err
	}
	n := int64(binary.LittleEndian.Uint32(h[9:]))
	if s.rOff+spillHeader+n > s.wOff {
		return entry{}, errors.New("truncated record")
	}
	e := entry{kind: h[0], seq: binary.LittleEndian.Uint64(h[1:]), data: make([]byte, n)}
	if _, err := s.f.ReadAt(e.data, s.rOff+spillHeader); err != nil && !(err == io.EOF && n == 0) {
		return entry{}, err
	}
	s.rOff += spillHeader + n
	if s.rOff == s.wOff {
		// Read completely: start over at the beginning, so the file's size
		// is bounded by the limit and not by the job's lifetime.
		s.f.Truncate(0)
		s.wOff, s.rOff = 0, 0
	}
	return e, nil
}

func (s *spill) remove() {
	if s.f != nil {
		s.f.Close()
		s.f = nil
		os.Remove(s.path)
	}
	s.wOff, s.rOff = 0, 0
}

// outbox holds the undelivered messages of one job. All fields are guarded
// by Agent.mu.
type outbox struct {
	id     string
	idJSON []byte
	// nonblocking: output that does not fit is dropped rather than waited
	// for. True for detached jobs from the start, for the others once
	// nobody will read the output in time (cancelled for a lost connection,
	// helper shutting down).
	nonblocking bool

	sent      []entry // written on a connection, not yet acknowledged
	sentBase  uint64  // number of entries acknowledged so far
	sentBytes int
	queue     []entry // unsent, in memory
	queueSize int
	spill     spill // unsent, on disk, newer than queue
	spilling  bool

	nextSeq uint64
	phase   proto.JobPhase
	detail  string // of the phase
	exited  bool   // the exit entry has been queued: nothing follows
	dropped uint64 // output bytes discarded since the last notice
}

func (o *outbox) unsent() int64 { return int64(o.queueSize) + o.spill.unread() }

func (o *outbox) idle() bool {
	return len(o.sent) == 0 && len(o.queue) == 0 && o.spill.unread() == 0
}

// spillPath keeps job IDs, which the control plane chooses, from naming
// anything outside the spool directory.
func spillPath(dir, id string) string {
	return filepath.Join(dir, fmt.Sprintf("%x.spill", id))
}

// outboxFor returns the job's outbox, creating it for a new job.
func (a *Agent) outboxFor(id string, detached bool) *outbox {
	o := a.jobs[id]
	if o == nil {
		idJSON, _ := json.Marshal(id)
		o = &outbox{id: id, idJSON: idJSON, nonblocking: detached || a.closed}
		if a.cfg.SpoolDir != "" {
			o.spill.path = spillPath(a.cfg.SpoolDir, id)
		}
		a.jobs[id] = o
		a.order = append(a.order, id)
	}
	return o
}

func (a *Agent) removeOutbox(o *outbox) {
	o.spill.remove()
	delete(a.jobs, o.id)
	for i, id := range a.order {
		if id == o.id {
			a.order = append(a.order[:i], a.order[i+1:]...)
			if a.rr > i {
				a.rr--
			}
			break
		}
	}
	a.space.Broadcast()
}

// add appends an entry in order: to memory while nothing is spilled, else
// behind what is on disk. It reports false when the entry had to go to disk
// and could not.
func (a *Agent) add(o *outbox, e entry, mustKeep bool) bool {
	if !o.spilling && (mustKeep || o.queueSize+e.size() <= a.cfg.MemLimit || len(o.queue) == 0) {
		o.queue = append(o.queue, e)
		o.queueSize += e.size()
		return true
	}
	if o.spill.path == "" {
		if mustKeep {
			o.queue = append(o.queue, e)
			o.queueSize += e.size()
			return true
		}
		return false
	}
	// The limit is on the file, not on its unread part: a file that is
	// read as fast as it is written would otherwise grow for ever.
	if !mustKeep && o.spill.wOff+int64(len(e.data))+spillHeader > a.cfg.SpillLimit {
		return false
	}
	if err := o.spill.append(e); err != nil {
		a.cfg.Logf("job %s: spilling output to disk: %v", o.id, err)
		if mustKeep && !o.spilling {
			o.queue = append(o.queue, e)
			o.queueSize += e.size()
			return true
		}
		return false
	}
	o.spilling = true
	return true
}

// fits reports whether add would take an output entry right now.
func (a *Agent) fits(o *outbox, e entry) bool {
	if !o.spilling && (o.queueSize+e.size() <= a.cfg.MemLimit || len(o.queue) == 0) {
		return true
	}
	return o.spill.path != "" && o.spill.wOff+int64(len(e.data))+spillHeader <= a.cfg.SpillLimit
}

func stateEntry(u proto.JobStateUpdate) entry {
	b, _ := json.Marshal(u)
	return entry{kind: kindState, data: b}
}

// flushDropped tells the job's owner about discarded output before anything
// newer is queued, so the gap is visible where it happened.
func (a *Agent) flushDropped(o *outbox) {
	if o.dropped == 0 {
		return
	}
	phase := o.phase
	if phase == "" {
		phase = proto.PhaseRunning
	}
	a.add(o, stateEntry(proto.JobStateUpdate{Phase: phase, Notice: true,
		Detail: fmt.Sprintf("%d bytes of the job's output were dropped on the node: its buffer (%d MiB on disk) was full and nothing read it in time", o.dropped, a.cfg.SpillLimit>>20)}), true)
	o.dropped = 0
}

// JobOutput queues a chunk of output. It is the runner's sink, called from
// the goroutine that reads the job's pipe, and blocks only as described at
// the top of this file.
func (a *Agent) JobOutput(id string, out proto.JobOutput) {
	if len(out.Data) == 0 {
		return
	}
	kind := byte(kindStdout)
	if out.Stream == "stderr" {
		kind = kindStderr
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for {
		o := a.jobs[id]
		if o == nil || o.exited || a.closed {
			return
		}
		size := int64(len(out.Data) + entryOverhead)
		// A job with a caller waiting for it is held back while the
		// control plane is there to read; everything else takes the disk.
		wait := !o.nonblocking && a.connected && o.unsent() > 0 && o.unsent()+size > int64(a.cfg.MemLimit)
		if !wait {
			e := entry{kind: kind, data: out.Data}
			// Once output is being dropped it stays dropped until the
			// backlog is gone: a small chunk that happens to fit between
			// lost ones would turn one gap into shreds.
			catchingUp := o.dropped > 0 && o.nonblocking && (o.spilling || len(o.queue) > 0)
			if !catchingUp && a.fits(o, e) {
				a.flushDropped(o)
				// The sequence number is given here, under the lock that
				// orders the queue: the two streams of a job are read by
				// separate goroutines, and numbers taken any earlier could
				// reach the wire out of order.
				e.seq = o.nextSeq + 1
				if a.add(o, e, false) {
					o.nextSeq++
					a.wakeWriter()
					return
				}
			}
			if o.nonblocking {
				o.dropped += uint64(len(out.Data))
				// The lost chunk keeps its number: the gap in Seq is what
				// shows the receiver where output is missing.
				o.nextSeq++
				return
			}
		}
		a.space.Wait()
	}
}

func (a *Agent) JobState(id string, u proto.JobStateUpdate) {
	a.mu.Lock()
	defer a.mu.Unlock()
	o := a.jobs[id]
	if o == nil || o.exited || a.closed {
		return
	}
	if !u.Notice {
		o.phase, o.detail = u.Phase, u.Detail
	}
	a.add(o, stateEntry(u), true)
	a.wakeWriter()
}

func (a *Agent) JobExit(id string, x proto.JobExit) {
	a.mu.Lock()
	defer a.mu.Unlock()
	o := a.jobs[id]
	if o == nil || o.exited || a.closed {
		return
	}
	a.flushDropped(o)
	b, _ := json.Marshal(x)
	a.add(o, entry{kind: kindExit, data: b}, true)
	o.exited = true
	a.wakeWriter()
	a.space.Broadcast()
}

// nextDurable hands the writer the next job message. Jobs that have ended
// go first: after a reconnect the control plane waits only a few seconds
// for a sign of a job the hello did not list before it gives it up as lost.
// Within each group the jobs take turns, so one chatty job cannot starve
// another. It returns nil when there is nothing to send or the
// unacknowledged window is full.
func (a *Agent) nextDurable() []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.unacked >= a.cfg.AckWindow {
		return nil
	}
	for _, ended := range []bool{true, false} {
		for n := len(a.order); n > 0; n-- {
			if a.rr >= len(a.order) {
				a.rr = 0
			}
			o := a.jobs[a.order[a.rr]]
			a.rr++
			if o.exited != ended {
				continue
			}
			if len(o.queue) == 0 && o.spilling {
				a.refill(o)
			}
			if len(o.queue) == 0 {
				continue
			}
			e := o.queue[0]
			o.queue[0] = entry{}
			o.queue = o.queue[1:]
			o.queueSize -= e.size()
			o.sent = append(o.sent, e)
			o.sentBytes += e.size()
			a.unacked += e.size()
			a.space.Broadcast()
			return e.wire(o.idJSON)
		}
	}
	return nil
}

// refill moves the oldest spilled entries back into memory.
func (a *Agent) refill(o *outbox) {
	for o.spill.unread() > 0 && o.queueSize < spillBatch {
		e, err := o.spill.next()
		if err != nil {
			// The file is unreadable from here on: what it held is lost.
			a.cfg.Logf("job %s: reading spilled output: %v", o.id, err)
			o.dropped += uint64(o.spill.unread())
			o.spill.remove()
			break
		}
		o.queue = append(o.queue, e)
		o.queueSize += e.size()
	}
	if o.spill.unread() == 0 {
		o.spilling = false
		if o.exited {
			o.spill.remove()
		}
	}
}

// ackMark records how far every outbox has been written.
func (a *Agent) ackMark() map[string]uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := make(map[string]uint64, len(a.jobs))
	for id, o := range a.jobs {
		if len(o.sent) > 0 {
			m[id] = o.sentBase + uint64(len(o.sent))
		}
	}
	return m
}

// acked drops what the control plane has provably read.
func (a *Agent) acked(mark map[string]uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, upTo := range mark {
		o := a.jobs[id]
		if o == nil || upTo <= o.sentBase {
			continue
		}
		n := int(upTo - o.sentBase)
		if n > len(o.sent) {
			n = len(o.sent)
		}
		for i := 0; i < n; i++ {
			a.unacked -= o.sent[i].size()
			o.sentBytes -= o.sent[i].size()
			o.sent[i] = entry{}
		}
		o.sent = o.sent[n:]
		o.sentBase += uint64(n)
		if o.exited && o.idle() {
			a.removeOutbox(o)
		}
	}
	a.wakeWriter()
	a.space.Broadcast()
}

// requeue makes everything unacknowledged unsent again, after a connection
// was lost with it possibly still in flight.
func (a *Agent) requeue() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, o := range a.jobs {
		if len(o.sent) == 0 {
			continue
		}
		o.queue = append(o.sent, o.queue...)
		o.queueSize += o.sentBytes
		o.sent, o.sentBytes = nil, 0
	}
	a.unacked = 0
}

// running lists the jobs that have not ended, for proto.Hello.Jobs. A job
// that ended while disconnected is not among them: the control plane
// re-attaches it when its buffered output and exit arrive, which nextDurable
// therefore sends first.
func (a *Agent) running() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := []string{}
	for _, id := range a.order {
		if !a.jobs[id].exited {
			out = append(out, id)
		}
	}
	return out
}

// phases returns the current state of every running job that is not in
// phase "running". After a reconnect the control plane takes a listed job
// to be running; these are sent again to correct that.
func (a *Agent) phases() map[string]proto.JobStateUpdate {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string]proto.JobStateUpdate{}
	for id, o := range a.jobs {
		if !o.exited && o.phase != "" && o.phase != proto.PhaseRunning {
			out[id] = proto.JobStateUpdate{Phase: o.phase, Detail: o.detail}
		}
	}
	return out
}

// pending lists every job the helper still holds something for: running,
// or ended with messages the control plane has not provably read.
func (a *Agent) pending() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.order...)
}

// undelivered reports whether any job message is still unsent or unacknowledged.
func (a *Agent) undelivered() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, o := range a.jobs {
		if !o.idle() {
			return true
		}
	}
	return false
}
