package nodes

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// Stored job output.
//
// Every job writes its output and state messages to files under
// cfg.JobLogsDir(), so output survives a handle nobody drains and a restart
// of galactusd. Per job the store is capped: the first half of the cap is
// kept in <id>.log (the head), everything after it goes to tail segments
// <id>.tail.<n> of a quarter of the cap each, of which the two newest are
// kept. A long output therefore keeps its beginning and its last quarter to
// half of the cap; replay puts a marker where the middle is missing.
//
// A file is a sequence of records: kind (1 byte), JobOutput.Seq (8 bytes, big
// endian), payload length (4 bytes, big endian), payload.
const (
	recStdout = 'o' // payload: output bytes
	recStderr = 'e' // payload: output bytes
	recState  = 's' // payload: JSON proto.JobStateUpdate
	// recSkipped starts every tail segment. Payload: 8 bytes, the number of
	// output bytes written to the tail before this segment. For the oldest
	// segment still on disk that is exactly what was dropped ahead of it.
	recSkipped = 'd'

	recHeaderLen = 13
	// maxRecordPayload bounds what replay believes a length field: a torn or
	// corrupt record must not make it allocate without limit.
	maxRecordPayload = maxMessageBytes
)

func encodeRecord(kind byte, seq uint64, payload []byte) []byte {
	return appendRecord(nil, kind, seq, payload)
}

func appendRecord(dst []byte, kind byte, seq uint64, payload []byte) []byte {
	var hdr [recHeaderLen]byte
	hdr[0] = kind
	binary.BigEndian.PutUint64(hdr[1:9], seq)
	binary.BigEndian.PutUint32(hdr[9:13], uint32(len(payload)))
	dst = append(dst, hdr[:]...)
	return append(dst, payload...)
}

func validJobID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

type logSeg struct {
	path string
	size int64
	data bool // holds at least one record besides its header
}

// jobLog is the stored output of one open job and the fan-out to followers
// (Nodes.Output with follow).
type jobLog struct {
	dir     string
	id      string
	headCap int64
	segCap  int64
	warn    func(err error)

	mu        sync.Mutex
	opened    bool
	err       error // sticky: why nothing more is stored
	w         *os.File
	headSize  int64
	headFull  bool
	segs      []*logSeg // tail segments on disk, oldest first, at most two
	nextSeg   int
	tailBytes uint64
	subs      map[*msgQueue]struct{}
	closed    bool
	// scratch is reused for every record, so storing a chunk allocates
	// nothing. It is dropped when a large chunk made it grow.
	scratch []byte
}

func newJobLog(dir, id string, capBytes int64, warn func(error)) *jobLog {
	return &jobLog{dir: dir, id: id, headCap: capBytes / 2, segCap: max(capBytes/4, 1), warn: warn, subs: map[*msgQueue]struct{}{}}
}

func (l *jobLog) headPath() string { return filepath.Join(l.dir, l.id+".log") }

func (l *jobLog) fail(err error) {
	if l.err == nil {
		l.err = err
		l.warn(err)
	}
	if l.w != nil {
		_ = l.w.Close()
		l.w = nil
	}
}

// openLocked creates the head file. An empty file is still created: it tells
// replay "this job wrote nothing" apart from "its output was evicted".
func (l *jobLog) openLocked() {
	if l.opened {
		return
	}
	l.opened = true
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		l.fail(err)
		return
	}
	f, err := os.OpenFile(l.headPath(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		l.fail(err)
		return
	}
	l.w = f
}

func (l *jobLog) rotateLocked() {
	if l.w != nil {
		_ = l.w.Close()
		l.w = nil
	}
	if len(l.segs) == 2 {
		_ = os.Remove(l.segs[0].path)
		l.segs = l.segs[1:]
	}
	seg := &logSeg{path: filepath.Join(l.dir, l.id+".tail."+strconv.Itoa(l.nextSeg))}
	l.nextSeg++
	f, err := os.OpenFile(seg.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		l.fail(err)
		return
	}
	var skipped [8]byte
	binary.BigEndian.PutUint64(skipped[:], l.tailBytes)
	hdr := encodeRecord(recSkipped, 0, skipped[:])
	if _, err := f.Write(hdr); err != nil {
		_ = f.Close()
		l.fail(err)
		return
	}
	seg.size = int64(len(hdr))
	l.w = f
	l.segs = append(l.segs, seg)
}

func (l *jobLog) writeLocked(kind byte, seq uint64, payload []byte, outputBytes int) {
	l.openLocked()
	if l.err != nil {
		return
	}
	rec := appendRecord(l.scratch[:0], kind, seq, payload)
	if cap(rec) <= 256<<10 {
		l.scratch = rec
	} else {
		l.scratch = nil
	}
	n := int64(len(rec))
	if !l.headFull {
		if l.headSize+n <= l.headCap {
			if _, err := l.w.Write(rec); err != nil {
				l.fail(err)
				return
			}
			l.headSize += n
			return
		}
		l.headFull = true
	}
	if len(l.segs) == 0 || (l.segs[len(l.segs)-1].data && l.segs[len(l.segs)-1].size+n > l.segCap) {
		l.rotateLocked()
		if l.err != nil {
			return
		}
	}
	if _, err := l.w.Write(rec); err != nil {
		l.fail(err)
		return
	}
	cur := l.segs[len(l.segs)-1]
	cur.size += n
	cur.data = true
	l.tailBytes += uint64(outputBytes)
}

// append stores a message and hands it to the followers. Followers never make
// it wait: one that falls behind loses messages with a marker and can replay
// them from disk.
func (l *jobLog) append(m core.JobMessage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	size := 0
	switch {
	case m.Output != nil:
		data := m.Output.Data
		size = len(data)
		kind := byte(recStdout)
		if m.Output.Stream == "stderr" {
			kind = recStderr
		}
		// One chunk larger than a segment would defeat the cap.
		if keep := int(l.segCap / 2); len(data) > keep && keep > 0 {
			note := fmt.Appendf(nil, "\n[galactus: %d bytes of one oversized output chunk are not stored]\n", len(data)-keep)
			l.writeLocked(recStderr, 0, note, len(note))
			data = data[len(data)-keep:]
		}
		l.writeLocked(kind, m.Output.Seq, data, len(data))
	case m.State != nil:
		size = stateSize(*m.State)
		if payload, err := json.Marshal(m.State); err == nil {
			l.writeLocked(recState, 0, payload, 0)
		}
	}
	for q := range l.subs {
		q.put(m, size, 0)
	}
}

// finish closes the log and ends the followers with the exit message.
func (l *jobLog) finish(exit proto.JobExit) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	l.openLocked()
	l.closed = true
	l.scratch = nil
	if l.w != nil {
		_ = l.w.Close()
		l.w = nil
	}
	for q := range l.subs {
		e := exit
		q.put(core.JobMessage{Exit: &e}, 0, 0)
		q.close()
	}
	l.subs = nil
}

// suspend closes the log of a job that stays open over a restart of the
// control plane (resumeJobLog continues it). Followers end without an exit.
func (l *jobLog) suspend() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	l.openLocked()
	l.closed = true
	l.scratch = nil
	if l.w != nil {
		_ = l.w.Close()
		l.w = nil
	}
	for q := range l.subs {
		q.close()
	}
	l.subs = nil
}

// scanLog reads a log file of a previous process: how many bytes of it are
// whole records, the highest JobOutput.Seq, the count of its recSkipped
// header and the output bytes stored in it.
func scanLog(path string) (valid int64, maxSeq, skipped, outBytes uint64) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, 0
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		var hdr [recHeaderLen]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(hdr[9:13])
		if n > maxRecordPayload {
			return
		}
		if hdr[0] == recSkipped {
			var p [8]byte
			if n != 8 {
				return
			}
			if _, err := io.ReadFull(r, p[:]); err != nil {
				return
			}
			skipped = binary.BigEndian.Uint64(p[:])
		} else {
			if _, err := io.CopyN(io.Discard, r, int64(n)); err != nil {
				return
			}
			if hdr[0] == recStdout || hdr[0] == recStderr {
				outBytes += uint64(n)
				maxSeq = max(maxSeq, binary.BigEndian.Uint64(hdr[1:9]))
			}
		}
		valid += recHeaderLen + int64(n)
	}
}

// resumeJobLog continues the stored output of a job that a previous process
// left open, in the same files. A record torn by a crash is cut off. It also
// returns the highest JobOutput.Seq stored, so what the helper sends again
// after the restart is not stored twice.
func resumeJobLog(dir, id string, capBytes int64, warn func(error)) (*jobLog, uint64) {
	l := newJobLog(dir, id, capBytes, warn)
	l.opened = true
	if err := os.MkdirAll(dir, 0o700); err != nil {
		l.fail(err)
		return l, 0
	}
	cur := l.headPath()
	size, maxSeq, _, _ := scanLog(cur)
	l.headSize = size

	names, _ := filepath.Glob(filepath.Join(dir, id+".tail.*"))
	byN := map[int]string{}
	var order []int
	for _, name := range names {
		if n, err := strconv.Atoi(name[strings.LastIndexByte(name, '.')+1:]); err == nil {
			byN[n] = name
			order = append(order, n)
		}
	}
	sort.Ints(order)
	for _, n := range order {
		l.nextSeg = n + 1
		segSize, seq, skipped, out := scanLog(byN[n])
		if segSize == 0 {
			_ = os.Remove(byN[n]) // not even its header was written
			continue
		}
		maxSeq = max(maxSeq, seq)
		l.segs = append(l.segs, &logSeg{path: byN[n], size: segSize, data: out > 0})
		l.tailBytes = skipped + out
		cur, size = byN[n], segSize
	}
	for len(l.segs) > 2 {
		_ = os.Remove(l.segs[0].path)
		l.segs = l.segs[1:]
	}
	l.headFull = len(l.segs) > 0

	f, err := os.OpenFile(cur, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		if err = f.Truncate(size); err != nil {
			_ = f.Close()
		}
	}
	if err != nil {
		l.fail(err)
		return l, maxSeq
	}
	l.w = f
	return l, maxSeq
}

// logPart is one file to replay, up to end bytes (-1: all of it).
type logPart struct {
	f    *os.File
	end  int64
	tail bool
}

func closeParts(parts []logPart) {
	for _, p := range parts {
		_ = p.f.Close()
	}
}

// subscribe returns what is stored right now and, with follow, a queue that
// receives everything appended after exactly that point. ended reports that
// the log is closed: the caller then reads the files like any finished job's.
func (l *jobLog) subscribe(follow bool, bufferBytes int) (parts []logPart, q *msgQueue, storeErr error, ended bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, nil, nil, true
	}
	// Opening under the lock pins the files: a segment rotated away while
	// the replay runs stays readable through its descriptor.
	if l.opened && l.headSize > 0 {
		if f, err := os.Open(l.headPath()); err == nil {
			parts = append(parts, logPart{f: f, end: l.headSize})
		}
	}
	for _, seg := range l.segs {
		if f, err := os.Open(seg.path); err == nil {
			parts = append(parts, logPart{f: f, end: seg.size, tail: true})
		}
	}
	if follow {
		q = newMsgQueue(bufferBytes, 0)
		l.subs[q] = struct{}{}
	}
	return parts, q, l.err, false
}

func (l *jobLog) unsubscribe(q *msgQueue) {
	l.mu.Lock()
	delete(l.subs, q)
	l.mu.Unlock()
}

// openStoredLog opens the files of a job that is no longer open. found is
// false when nothing is stored (never written, or evicted).
func openStoredLog(dir, id string) (parts []logPart, found bool) {
	if f, err := os.Open(filepath.Join(dir, id+".log")); err == nil {
		parts = append(parts, logPart{f: f, end: -1})
		found = true
	}
	names, _ := filepath.Glob(filepath.Join(dir, id+".tail.*"))
	type seg struct {
		n    int
		path string
	}
	var segs []seg
	for _, name := range names {
		n, err := strconv.Atoi(name[strings.LastIndexByte(name, '.')+1:])
		if err == nil {
			segs = append(segs, seg{n, name})
		}
	}
	sort.Slice(segs, func(a, b int) bool { return segs[a].n < segs[b].n })
	for _, s := range segs {
		if f, err := os.Open(s.path); err == nil {
			parts = append(parts, logPart{f: f, end: -1, tail: true})
			found = true
		}
	}
	return parts, found
}

func noteMessage(format string, args ...any) core.JobMessage {
	return core.JobMessage{Output: &proto.JobOutput{Stream: "stderr", Data: fmt.Appendf(nil, "\n[galactus: "+format+"]\n", args...)}}
}

// replay turns stored records back into messages. It stops quietly at a torn
// record, which is what a crash in the middle of a write leaves behind.
func replay(parts []logPart, emit func(core.JobMessage) bool) bool {
	firstTail := true
	for _, p := range parts {
		var src io.Reader = p.f
		if p.end >= 0 {
			src = io.NewSectionReader(p.f, 0, p.end)
		}
		r := bufio.NewReaderSize(src, 64<<10)
		for {
			var hdr [recHeaderLen]byte
			if _, err := io.ReadFull(r, hdr[:]); err != nil {
				break
			}
			n := binary.BigEndian.Uint32(hdr[9:13])
			if n > maxRecordPayload {
				break
			}
			payload := make([]byte, n)
			if _, err := io.ReadFull(r, payload); err != nil {
				break
			}
			var m core.JobMessage
			switch hdr[0] {
			case recStdout, recStderr:
				stream := "stdout"
				if hdr[0] == recStderr {
					stream = "stderr"
				}
				m.Output = &proto.JobOutput{Stream: stream, Seq: binary.BigEndian.Uint64(hdr[1:9]), Data: payload}
			case recState:
				var u proto.JobStateUpdate
				if json.Unmarshal(payload, &u) != nil {
					continue
				}
				m.State = &u
			case recSkipped:
				if !firstTail || len(payload) != 8 {
					continue
				}
				firstTail = false
				skipped := binary.BigEndian.Uint64(payload)
				if skipped == 0 {
					continue
				}
				m = noteMessage("%d bytes of output are missing here: only the beginning and the end of a long output are stored", skipped)
			default:
				continue
			}
			if !emit(m) {
				return false
			}
		}
		if p.tail {
			firstTail = false
		}
	}
	return true
}

// Output replays the stored output of a job and, with follow, continues with
// what an open job still produces. The stream carries the job's state
// messages in their place, and ends with the exit message when the job has
// ended (for an open job without follow it just ends).
func (s *Service) Output(ctx context.Context, jobID string, follow bool) (<-chan core.JobMessage, error) {
	if !validJobID(jobID) {
		return nil, fmt.Errorf("job %q: %w", jobID, core.ErrNotFound)
	}
	s.mu.Lock()
	j := s.lookupLocked(jobID)
	s.mu.Unlock()

	var (
		parts    []logPart
		q        *msgQueue
		exit     *proto.JobExit
		storeErr error
		live     bool
	)
	if j != nil {
		var ended bool
		parts, q, storeErr, ended = j.log.subscribe(follow, s.outputBufferBytes)
		live = !ended
		if ended {
			exit = j.Job().Exit
		}
	} else {
		rec, err := s.store.GetJob(ctx, jobID)
		if err != nil {
			return nil, fmt.Errorf("job %q: %w", jobID, err)
		}
		if terminal(rec.State) {
			exit = rec.Exit
		}
	}
	missing := false
	if !live {
		var found bool
		parts, found = openStoredLog(s.cfg.JobLogsDir(), jobID)
		missing = !found
	}

	ch := make(chan core.JobMessage, 16)
	go func() {
		defer close(ch)
		defer closeParts(parts)
		if q != nil {
			// abort wakes the pop below when the caller goes away.
			stop := context.AfterFunc(ctx, q.abort)
			defer stop()
			defer q.abort()
			defer j.log.unsubscribe(q)
		}
		send := func(m core.JobMessage) bool {
			select {
			case ch <- m:
				return true
			case <-ctx.Done():
				return false
			}
		}
		if !replay(parts, send) {
			return
		}
		switch {
		case storeErr != nil:
			if !send(noteMessage("the output of this job could not be stored on the control plane: %v", storeErr)) {
				return
			}
		case missing:
			if !send(noteMessage("the stored output of this job is no longer available")) {
				return
			}
		}
		if q != nil {
			for {
				m, ok := q.pop()
				if !ok {
					return // the queue delivered the exit before it closed
				}
				if !send(m) {
					return
				}
			}
		}
		if exit != nil {
			e := *exit
			send(core.JobMessage{Exit: &e})
		}
	}()
	return ch, nil
}

// requestPrune asks for pruneJobLogs to run. Jobs ending are what makes the
// directory grow for good, so every job end asks; but one scan lists and
// stats every file in the directory, so scans are coalesced: one at a time,
// at most one more pending, and no more often than Service.pruneEvery. With
// a goroutine and a scan per job end, a burst of short jobs spent more time
// listing the directory than doing anything else. In return the directory
// can exceed its cap by what the jobs ending within pruneEvery have stored.
func (s *Service) requestPrune() {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed, s.pruneScheduled:
	case s.pruneRunning:
		s.pruneAgain = true
	default:
		s.pruneScheduled = true
		time.AfterFunc(max(0, s.pruneEvery-time.Since(s.pruneLast)), s.runPrune)
	}
}

func (s *Service) runPrune() {
	s.mu.Lock()
	s.pruneScheduled, s.pruneRunning = false, true
	s.mu.Unlock()
	s.pruneJobLogs()
	s.mu.Lock()
	s.pruneRunning, s.pruneLast = false, time.Now()
	again := s.pruneAgain
	s.pruneAgain = false
	s.mu.Unlock()
	if again {
		s.requestPrune()
	}
}

// PruneJobLogs applies the limits on stored output now. The age limit needs
// it to run now and then without a job ending.
func (s *Service) PruneJobLogs() { s.pruneJobLogs() }

// pruneJobLogs deletes stored output older than JobLogMaxAge and keeps the
// log directory under its total cap by deleting that of the jobs written to
// longest ago. Open jobs are never touched.
func (s *Service) pruneJobLogs() {
	s.pruneMu.Lock()
	defer s.pruneMu.Unlock()
	dir := s.cfg.JobLogsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.log.Warn("could not read the job log directory", "dir", dir, "err", err)
		}
		return
	}
	type stored struct {
		id    string
		files []string
		size  int64
		mod   time.Time
	}
	byID := map[string]*stored{}
	var total int64
	for _, e := range entries {
		id, _, ok := strings.Cut(e.Name(), ".")
		if !ok || !validJobID(id) {
			continue // not ours
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		st := byID[id]
		if st == nil {
			st = &stored{id: id}
			byID[id] = st
		}
		st.files = append(st.files, filepath.Join(dir, e.Name()))
		st.size += info.Size()
		if info.ModTime().After(st.mod) {
			st.mod = info.ModTime()
		}
		total += info.Size()
	}
	// The open set is read after the listing: every listed file of a job
	// that is open now is therefore protected.
	s.mu.Lock()
	open := make(map[string]bool, len(s.jobs)+len(s.recent))
	for id := range s.jobs {
		open[id] = true
	}
	for id := range s.recent {
		open[id] = true
	}
	s.mu.Unlock()
	list := make([]*stored, 0, len(byID))
	for _, st := range byID {
		if !open[st.id] {
			list = append(list, st)
		}
	}
	sort.Slice(list, func(a, b int) bool {
		if !list[a].mod.Equal(list[b].mod) {
			return list[a].mod.Before(list[b].mod)
		}
		return list[a].id < list[b].id
	})
	oldest := s.now().Add(-s.JobLogMaxAge)
	for _, st := range list {
		if total <= s.JobLogDirBytes && !st.mod.Before(oldest) {
			return
		}
		for _, f := range st.files {
			_ = os.Remove(f)
		}
		total -= st.size
	}
}
