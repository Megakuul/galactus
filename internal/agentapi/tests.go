package agentapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// Tests that agents run on machines are remembered (Deps.Tests, internal/testlog),
// and what is known of them is said where it matters: before the command waits
// for a machine, and when it has ended.

const testOutputTail = 256 << 10

// testRun returns what jr is as a run of tests, nil if it is none. said: the
// agent says that it is.
func (ss *session) testRun(jr core.JobRequest, tree string, said bool) *core.TestRun {
	if ss.srv.deps.Tests == nil {
		return nil
	}
	command, ok := core.TestCommand(jr.Argv, jr.Subdir)
	if !ok && !said {
		return nil
	}
	if !gitName(tree) {
		tree = ""
	}
	return &core.TestRun{Session: ss.s.ID, Command: command, Variant: envKey(jr.Env), Tree: tree}
}

func gitName(s string) bool {
	return (len(s) == 40 || len(s) == 64) && strings.Trim(s, "0123456789abcdef") == ""
}

// envKey tells environments apart without keeping what is in them.
func envKey(env map[string]string) string {
	if len(env) == 0 {
		return ""
	}
	h := sha256.New()
	for _, k := range slices.Sorted(maps.Keys(env)) {
		fmt.Fprintf(h, "%q=%q\n", k, env[k])
	}
	return hex.EncodeToString(h.Sum(nil)[:4])
}

// contentWait is how long the end of a run waits for the client to say whether
// the content was still what it asked for: a short test is over before that.
const contentWait = 10 * time.Second

// testContent: the job got the content tree, or "" when nobody knows.
func (ss *session) testContent(entry *jobEntry, tree string) {
	entry.mu.Lock()
	id, said, again := entry.id, entry.content, entry.contentSaid
	entry.contentSaid = true
	entry.mu.Unlock()
	if said == nil || again {
		return // no tests, or it is said already
	}
	if gitName(tree) {
		ss.srv.deps.Tests.RanOn(ss.ctx, ss.s.ProjectID, id, tree)
	}
	close(said)
}

func (j *jobEntry) awaitContent(gone <-chan struct{}) {
	j.mu.Lock()
	said := j.content
	j.mu.Unlock()
	if said == nil {
		return
	}
	select {
	case <-said:
	case <-gone:
	case <-time.After(contentWait):
	}
}

func (ss *session) testBegan(entry *jobEntry, run core.TestRun, n core.Node) {
	run.Tree = "" // until the client confirms it (testContent)
	entry.mu.Lock()
	entry.content, entry.contentSaid = make(chan struct{}), false
	run.Job, run.NodeID, run.Node, run.At = entry.id, entry.job.NodeID, entry.nodeName, time.Now()
	entry.mu.Unlock()
	if n.ID != "" {
		run.Platform = platform(n)
	}
	ss.srv.deps.Tests.Began(ss.ctx, ss.s.ProjectID, run)
}

// testEnded records the end of a run of tests and returns what to say about it.
// The job keeps it for `galactus logs`: nobody may be listening now.
func (ss *session) testEnded(entry *jobEntry, exit proto.JobExit, output []byte) []string {
	entry.mu.Lock()
	id := entry.id
	if entry.canceled && exit.Reason == "" {
		exit.Reason = "canceled"
	}
	entry.mu.Unlock()
	delegate := strings.HasPrefix(ss.current().Title, delegateTitlePrefix)
	notes := ss.srv.deps.Tests.Ended(ss.ctx, ss.s.ProjectID, id, exit, string(output), !delegate)
	entry.mu.Lock()
	entry.notes = notes
	entry.mu.Unlock()
	return notes
}

// nodeID is the ID of the machine with the name, "" without one.
func (ss *session) nodeID(name string) string {
	n, err := ss.nodes().Get(ss.ctx, name)
	if err != nil {
		return ""
	}
	return n.ID
}

// keepTail appends to the end of an output that is kept.
func keepTail(tail, more []byte) []byte {
	if tail = append(tail, more...); len(tail) > 2*testOutputTail {
		tail = slices.Clone(tail[len(tail)-testOutputTail:])
	}
	return tail
}

// parentReader (Delegates): the session a delegate works for, "" for others.
type parentReader interface {
	DelegateParent(ctx context.Context, sessionID string) string
}

// readableJob is ownJob for reading: a delegate may also read the jobs of the
// session it works for, whose results a check goes by.
func (ss *session) readableJob(w http.ResponseWriter, r *http.Request, id string) bool {
	ss.srv.mu.Lock()
	d, ok := ss.srv.delegates.(parentReader)
	ss.srv.mu.Unlock()
	if ok {
		if parent := d.DelegateParent(r.Context(), ss.s.ID); parent != "" {
			j, err := ss.srv.deps.Nodes.GetJob(r.Context(), id)
			if err == nil && j.ProjectID == ss.s.ProjectID && ss.srv.continues(r.Context(), parent, j.SessionID) {
				return true
			}
		}
	}
	_, ok = ss.ownJob(w, r, id)
	return ok
}

// continues reports whether session id is earlier, or continues it after handoffs.
func (s *Server) continues(ctx context.Context, id, earlier string) bool {
	if id == earlier {
		return true
	}
	if s.deps.Session == nil {
		return false
	}
	sess, err := s.deps.Session(ctx, id)
	return err == nil && s.lineage(ctx, sess)[earlier]
}

func (ss *session) handleTests(w http.ResponseWriter, r *http.Request) {
	if ss.srv.deps.Tests == nil {
		writeUnavailable(w, "this control plane does not remember tests")
		return
	}
	o, err := ss.srv.deps.Tests.Overview(r.Context(), ss.s.ProjectID)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, o)
}

func (ss *session) handleTestNote(w http.ResponseWriter, r *http.Request) {
	var req wire.TestNote
	if !decodeBody(w, r, &req) {
		return
	}
	t := ss.srv.deps.Tests
	if t == nil {
		writeUnavailable(w, "this control plane does not remember tests")
		return
	}
	u := core.UnreliableTest{Name: req.Name, Why: req.Why}
	if req.Node != "" {
		n, err := ss.nodes().Get(r.Context(), req.Node)
		if err != nil {
			if errors.Is(err, core.ErrNotFound) {
				err = fmt.Errorf("%w: no machine %q (see galactus nodes)", core.ErrNotFound, req.Node)
			}
			writeCoreErr(w, err)
			return
		}
		u.NodeID, u.Node = n.ID, n.Name
	}
	var err error
	if req.Reliable {
		err = t.Reliable(r.Context(), ss.s.ProjectID, u.Name, u.NodeID)
	} else {
		err = t.Unreliable(r.Context(), ss.s.ProjectID, u)
	}
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, struct{}{})
}
