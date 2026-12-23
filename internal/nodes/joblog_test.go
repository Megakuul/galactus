package nodes

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func (r *rig) output(id string, follow bool) <-chan core.JobMessage {
	r.t.Helper()
	ch, err := r.svc.Output(context.Background(), id, follow)
	if err != nil {
		r.t.Fatalf("Output(%s): %v", id, err)
	}
	return ch
}

func logDirSize(t *testing.T, dir string) (total int64, files []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		total += info.Size()
		files = append(files, e.Name())
	}
	return total, files
}

func TestOutputReplayAndFollow(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	id := n.expectStart().JobID
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	n.out(id, 1, "one")
	n.send(proto.MsgJobOutput, id, proto.JobOutput{Stream: "stderr", Seq: 2, Data: []byte("two")})
	eventually(t, func() bool { return lastSeq(h) == 2 })

	// Open job, no follow: what there is so far, and no exit.
	if got := strings.Join(collect(t, r.output(id, false)), "|"); got != "state:running|stdout:one|stderr:two" {
		t.Fatalf("replay of an open job: %s", got)
	}

	// Follow: the same replay, then what comes after, then the exit.
	early := r.output(id, true)
	for i, want := range []string{"state:running", "stdout:one", "stderr:two"} {
		select {
		case m := <-early:
			if render(m) != want {
				t.Fatalf("follower message %d: %s, want %s", i, render(m), want)
			}
		case <-time.After(wait):
			t.Fatalf("follower did not get message %d", i)
		}
	}
	select {
	case m, ok := <-early:
		t.Fatalf("follower got %v (open=%v) while the job is silent", m, ok)
	case <-time.After(50 * time.Millisecond):
	}
	n.out(id, 3, "three")
	eventually(t, func() bool { return lastSeq(h) == 3 })
	late := r.output(id, true) // joins after chunk three
	n.out(id, 4, "four")
	n.send(proto.MsgJobExit, id, proto.JobExit{ExitCode: 2})
	waitExit(t, h)

	if got := strings.Join(collect(t, early), "|"); got != "stdout:three|stdout:four|exit:2" {
		t.Fatalf("rest of the early follower: %s", got)
	}
	const all = "state:running|stdout:one|stderr:two|stdout:three|stdout:four|exit:2"
	if got := strings.Join(collect(t, late), "|"); got != all {
		t.Fatalf("late follower: %s", got)
	}
	// Chunks keep their sequence numbers.
	var seqs []uint64
	for m := range r.output(id, false) {
		if m.Output != nil {
			seqs = append(seqs, m.Output.Seq)
		}
	}
	if fmt.Sprint(seqs) != "[1 2 3 4]" {
		t.Fatalf("replayed sequence numbers %v", seqs)
	}

	// Ended job: with or without follow, everything and the exit.
	for _, follow := range []bool{false, true} {
		if got := strings.Join(collect(t, r.output(id, follow)), "|"); got != all {
			t.Fatalf("ended job, follow=%v: %s", follow, got)
		}
	}
	// The handle was not needed for any of this, and still has it all.
	if got := strings.Join(collect(t, h.Output()), "|"); got != all {
		t.Fatalf("handle: %s", got)
	}

	for _, bad := range []string{"nope", "", "../../etc/passwd", id + "/..", strings.Repeat("a", 65)} {
		if _, err := r.svc.Output(context.Background(), bad, false); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Output(%q): %v", bad, err)
		}
	}
	if _, err := r.svc.GetJob(context.Background(), "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("GetJob unknown: %v", err)
	}

	// The output is on disk: a new process serves it too.
	r.svc.Close()
	r2 := newRigOn(t, r.store, nil)
	if got := strings.Join(collect(t, r2.output(id, true)), "|"); got != all {
		t.Fatalf("after restart: %s", got)
	}
}

func TestOutputFollowStopsWithContext(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	id := n.expectStart().JobID
	n.out(id, 1, "x")
	eventually(t, func() bool { return lastSeq(h) == 1 })

	ctx, cancel := context.WithCancel(context.Background())
	ch, err := r.svc.Output(ctx, id, true)
	if err != nil {
		t.Fatal(err)
	}
	if m := <-ch; render(m) != "stdout:x" {
		t.Fatalf("first message %s", render(m))
	}
	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("message after cancel")
		}
	case <-time.After(wait):
		t.Fatal("channel not closed after the context ended")
	}
	// The follower is gone from the job, and the job is unharmed.
	j := h.(*job)
	eventually(t, func() bool {
		j.log.mu.Lock()
		defer j.log.mu.Unlock()
		return len(j.log.subs) == 0
	})
	n.out(id, 2, "y")
	n.send(proto.MsgJobExit, id, proto.JobExit{})
	if got := strings.Join(collect(t, h.Output()), "|"); got != "stdout:x|stdout:y|exit:0" {
		t.Fatalf("handle: %s", got)
	}
}

// A handle nobody drains loses output from its channel, with a marker, but
// the stored output has all of it.
func TestUndrainedHandleLosesNothingOnDisk(t *testing.T) {
	r := newRig(t, func(s *Service) {
		s.outputBufferBytes = 1024
		s.stallWait = 5 * time.Millisecond
	})
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	id := n.expectStart().JobID
	const chunks = 300
	for i := 1; i <= chunks; i++ {
		n.out(id, uint64(i), fmt.Sprintf("%04d%s", i, strings.Repeat(".", 508)))
	}
	n.send(proto.MsgJobExit, id, proto.JobExit{ExitCode: 9})
	waitExit(t, h)

	fromHandle := collect(t, h.Output())
	marker := false
	for _, m := range fromHandle {
		marker = marker || strings.Contains(m, "dropped here because the output was not read fast enough")
	}
	if !marker || len(fromHandle) >= chunks || fromHandle[len(fromHandle)-1] != "exit:9" {
		t.Fatalf("handle got %d messages, marker=%v, last %q", len(fromHandle), marker, fromHandle[len(fromHandle)-1])
	}

	stored := collect(t, r.output(id, false))
	if len(stored) != chunks+1 || stored[chunks] != "exit:9" {
		t.Fatalf("stored output has %d messages, want %d chunks and the exit", len(stored), chunks)
	}
	for i := 0; i < chunks; i++ {
		if want := fmt.Sprintf("stdout:%04d.", i+1); !strings.HasPrefix(stored[i], want) || len(stored[i]) != len("stdout:")+512 {
			t.Fatalf("stored chunk %d is %.20q", i+1, stored[i])
		}
	}
}

// Past the per-job cap the stored output keeps its beginning and its end and
// says what is missing in between.
func TestJobLogCap(t *testing.T) {
	const capBytes = 64 << 10
	r := newRig(t, func(s *Service) { s.JobLogBytes = capBytes })
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	id := n.expectStart().JobID
	go func() {
		for range h.Output() {
		}
	}()
	const chunks, chunkLen = 400, 1000
	for i := 1; i <= chunks; i++ {
		n.out(id, uint64(i), fmt.Sprintf("%04d%s", i, strings.Repeat("x", chunkLen-4)))
		if i == 300 {
			// Mid-way, an open job replays just the same.
			eventually(t, func() bool { return lastSeq(h) == 300 })
			got := collect(t, r.output(id, false))
			if !strings.HasPrefix(got[0], "stdout:0001") || !strings.HasPrefix(got[len(got)-1], "stdout:0300") {
				t.Fatalf("mid-way replay runs from %.12q to %.12q", got[0], got[len(got)-1])
			}
		}
	}
	n.send(proto.MsgJobExit, id, proto.JobExit{})
	waitExit(t, h)

	dir := r.svc.cfg.JobLogsDir()
	size, files := logDirSize(t, dir)
	if size > capBytes || size < capBytes/2 {
		t.Fatalf("stored %d bytes in %v, cap is %d", size, files, capBytes)
	}

	got := collect(t, r.output(id, false))
	var nums []int
	markerAt, missing := -1, 0
	for i, m := range got[:len(got)-1] {
		if strings.Contains(m, "bytes of output are missing here") {
			if markerAt >= 0 {
				t.Fatal("more than one marker")
			}
			markerAt = len(nums)
			fmt.Sscanf(m[strings.Index(m, "[galactus: ")+len("[galactus: "):], "%d", &missing)
			if !strings.HasPrefix(m, "stderr:") {
				t.Fatalf("marker on %.10q", m)
			}
			continue
		}
		var k int
		if _, err := fmt.Sscanf(m, "stdout:%04d", &k); err != nil || len(m) != len("stdout:")+chunkLen {
			t.Fatalf("message %d: %.30q", i, m)
		}
		nums = append(nums, k)
	}
	if got[len(got)-1] != "exit:0" {
		t.Fatalf("last message %q", got[len(got)-1])
	}
	if markerAt < 16 || markerAt >= len(nums) {
		t.Fatalf("marker after %d of %d stored chunks", markerAt, len(nums))
	}
	// Head: chunks 1.. without a gap. Tail: without a gap up to the last.
	for i, k := range nums[:markerAt] {
		if k != i+1 {
			t.Fatalf("head chunk %d is number %d", i, k)
		}
	}
	tail := nums[markerAt:]
	for i, k := range tail {
		if k != chunks-len(tail)+1+i {
			t.Fatalf("tail chunk %d is number %d, tail must end at %d without gaps", i, k, chunks)
		}
	}
	if len(tail) < 16 {
		t.Fatalf("tail keeps only %d chunks", len(tail))
	}
	// The marker accounts exactly for what is not there.
	if want := (chunks - len(nums)) * chunkLen; missing != want {
		t.Fatalf("marker says %d bytes are missing, %d are", missing, want)
	}
}

func TestJobLogOversizedChunk(t *testing.T) {
	dir := t.TempDir()
	l := newJobLog(dir, "j1", 4096, func(err error) { t.Errorf("log: %v", err) })
	big := []byte(strings.Repeat("a", 9000) + "END")
	l.append(core.JobMessage{Output: &proto.JobOutput{Stream: "stdout", Seq: 1, Data: big}})
	l.finish(proto.JobExit{})
	parts, found := openStoredLog(dir, "j1")
	if !found {
		t.Fatal("nothing stored")
	}
	defer closeParts(parts)
	var got []string
	replay(parts, func(m core.JobMessage) bool { got = append(got, render(m)); return true })
	if len(got) != 2 || !strings.Contains(got[0], "8491 bytes of one oversized output chunk are not stored") ||
		!strings.HasSuffix(got[1], "aEND") || len(got[1]) != len("stdout:")+512 {
		t.Fatalf("replay: %.80q", got)
	}
	if size, _ := logDirSize(t, dir); size > 4096 {
		t.Fatalf("stored %d bytes with a cap of 4096", size)
	}
}

// A torn last record (crash in the middle of a write) ends the replay
// quietly instead of failing it.
func TestJobLogTornRecord(t *testing.T) {
	dir := t.TempDir()
	l := newJobLog(dir, "j1", 1<<20, func(err error) { t.Errorf("log: %v", err) })
	l.append(core.JobMessage{Output: &proto.JobOutput{Stream: "stdout", Seq: 1, Data: []byte("whole")}})
	l.append(core.JobMessage{Output: &proto.JobOutput{Stream: "stdout", Seq: 2, Data: []byte("torn off")}})
	l.finish(proto.JobExit{})
	path := filepath.Join(dir, "j1.log")
	info, _ := os.Stat(path)
	os.Truncate(path, info.Size()-3)
	parts, _ := openStoredLog(dir, "j1")
	defer closeParts(parts)
	var got []string
	replay(parts, func(m core.JobMessage) bool { got = append(got, render(m)); return true })
	if strings.Join(got, "|") != "stdout:whole" {
		t.Fatalf("replay: %q", got)
	}
}

// The directory as a whole is capped: the output of the jobs written longest
// ago goes first, and never that of an open job.
func TestJobLogDirCap(t *testing.T) {
	r := newRig(t, func(s *Service) { s.JobLogDirBytes = 10_000 })
	n := r.enrol("laptop")
	n.connect(testCaps())
	dir := r.svc.cfg.JobLogsDir()

	var ids []string
	for i := 0; i < 5; i++ {
		h := r.run(basicReq())
		id := n.expectStart().JobID
		n.out(id, 1, strings.Repeat(fmt.Sprint(i), 4000))
		eventually(t, func() bool { return lastSeq(h) == 1 })
		// Give every job its own modification time, oldest first, before
		// its end triggers the pruning.
		when := time.Now().Add(time.Duration(i-10) * time.Minute)
		if err := os.Chtimes(filepath.Join(dir, id+".log"), when, when); err != nil {
			t.Fatal(err)
		}
		n.send(proto.MsgJobExit, id, proto.JobExit{})
		waitExit(t, h)
		ids = append(ids, id)
	}
	r.svc.pruneJobLogs()
	size, files := logDirSize(t, dir)
	if size > 10_000 || len(files) != 2 {
		t.Fatalf("after pruning: %d bytes in %v", size, files)
	}
	for i, id := range ids {
		got := collect(t, r.output(id, false))
		if i < 3 {
			if len(got) != 2 || !strings.Contains(got[0], "stored output of this job is no longer available") || got[1] != "exit:0" {
				t.Fatalf("evicted job %d replays as %.80q", i, got)
			}
			// The job itself is still known.
			if j, err := r.svc.GetJob(context.Background(), id); err != nil || j.State != core.JobDone {
				t.Fatalf("evicted job %d: %+v, %v", i, j, err)
			}
			continue
		}
		if len(got) != 2 || len(got[0]) != len("stdout:")+4000 {
			t.Fatalf("kept job %d replays as %.40q", i, got)
		}
	}

	// An open job is far over the cap by itself and stays.
	h := r.run(basicReq())
	id := n.expectStart().JobID
	for i := 1; i <= 5; i++ {
		n.out(id, uint64(i), strings.Repeat("o", 4000))
	}
	eventually(t, func() bool { return lastSeq(h) == 5 })
	r.svc.pruneJobLogs()
	if _, err := os.Stat(filepath.Join(dir, id+".log")); err != nil {
		t.Fatalf("the open job's output was evicted: %v", err)
	}
	if _, files := logDirSize(t, dir); len(files) != 1 {
		t.Fatalf("files left next to the open job: %v", files)
	}
	if got := collect(t, r.output(id, false)); len(got) != 5 {
		t.Fatalf("open job's output after pruning: %d messages", len(got))
	}
	n.send(proto.MsgJobExit, id, proto.JobExit{})
	waitExit(t, h)
}

// Output older than the age limit goes even with room to spare; that of an
// open job stays.
func TestJobLogMaxAge(t *testing.T) {
	r := newRig(t, func(s *Service) { s.JobLogMaxAge = time.Hour })
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	open := n.expectStart().JobID
	n.out(open, 1, "still running")
	eventually(t, func() bool { return lastSeq(h) == 1 })
	dir := r.svc.cfg.JobLogsDir()
	for name, age := range map[string]time.Duration{
		open + ".log": 2 * time.Hour, "old.log": 2 * time.Hour, "old.tail.3": 2 * time.Hour,
		"long.log": 2 * time.Hour, "long.tail.0": time.Minute, "new.log": 59 * time.Minute,
	} {
		p, when := filepath.Join(dir, name), time.Now().Add(-age)
		if name != open+".log" {
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	r.svc.PruneJobLogs()
	_, files := logDirSize(t, dir)
	slices.Sort(files)
	want := []string{open + ".log", "long.log", "long.tail.0", "new.log"}
	slices.Sort(want)
	if !slices.Equal(files, want) {
		t.Errorf("left %v, want %v", files, want)
	}
	n.send(proto.MsgJobExit, open, proto.JobExit{})
	waitExit(t, h)
}

// When the output cannot be stored the job still runs and the replay says so.
func TestJobLogDirUnusable(t *testing.T) {
	r := newRig(t, nil)
	// A file where the directory should be.
	if err := os.WriteFile(r.svc.cfg.JobLogsDir(), []byte("in the way"), 0o600); err != nil {
		t.Fatal(err)
	}
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	id := n.expectStart().JobID
	n.out(id, 1, "live")
	eventually(t, func() bool { return lastSeq(h) == 1 })
	got := collect(t, r.output(id, false))
	if len(got) != 1 || !strings.Contains(got[0], "could not be stored on the control plane") {
		t.Fatalf("replay without a store: %q", got)
	}
	n.send(proto.MsgJobExit, id, proto.JobExit{})
	if got := strings.Join(collect(t, h.Output()), "|"); got != "stdout:live|exit:0" {
		t.Fatalf("handle: %s", got)
	}
}
