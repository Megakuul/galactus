package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/core"
)

// ---------------------------------------------------------------------- SSE

const (
	// topicSessionDelta carries core.Event values of kind delta: streaming
	// pieces of the message an agent is writing. core.go names the topic in
	// the comment of EventDelta.
	topicSessionDelta = "session.delta"
	// topicPreviewRemoved is published by internal/preview with the ID.
	topicPreviewRemoved = "preview.removed"

	// maxPendingDelta bounds the streaming text held for one client between
	// two flushes. Beyond it pieces are dropped: the complete message
	// follows as a session.event and replaces what the UI accumulated.
	maxPendingDelta = 256 << 10
)

// streamTopics are the bus topics a browser may subscribe to, which is also
// what a stream without ?topics= delivers. Anything else on the bus is
// internal and stays there.
var streamTopics = []string{
	core.TopicSessionEvent,
	core.TopicSessionState,
	core.TopicQuestion,
	core.TopicIdea,
	core.TopicIdeaRemoved,
	core.TopicNode,
	core.TopicNodeRemoved,
	core.TopicJob,
	core.TopicAccount,
	core.TopicAccountRemoved,
	core.TopicAccountLogin,
	core.TopicPullRequest,
	core.TopicDelivery,
	core.TopicProject,
	core.TopicProjectRemoved,
	core.TopicPreview,
	topicPreviewRemoved,
	core.TopicDeployment,
	core.TopicClusters,
	core.TopicMachines,
	core.TopicDisk,
	core.TopicTrouble, // administrators and maintainers only, see visible
	core.TopicGuard,   // administrators only, see visible
	core.TopicSeen,    // the user's own only, see visible
	topicSessionDelta,
}

func isStreamTopic(t string) bool {
	for _, known := range streamTopics {
		if t == known {
			return true
		}
	}
	return false
}

const streamWriteTimeout = 15 * time.Second

// deltaSegment is a run of streaming pieces of one session that are all
// answer text or all thinking.
type deltaSegment struct {
	session  string
	thinking bool
	// tool and parent mark pieces that are not the agent's own answer: the
	// input of a tool call being written (JSON text) and the writing of a
	// sub-agent. They must reach the browser with these marks, or it shows
	// them as answer text.
	tool   json.RawMessage
	toolID string
	parent string
	text   []byte
	time   time.Time
}

// deltaBuffer collects streaming pieces for one client. Agents emit them a
// few characters at a time, many times a second and for several sessions at
// once; sending each as its own event would cost a write and a flush per
// piece. Pieces are joined per session, in order, and sent as one event per
// flush interval.
type deltaBuffer struct {
	segs    []*deltaSegment
	size    int
	dropped int
}

type deltaData struct {
	Text     string          `json:"text"`
	Thinking bool            `json:"thinking"`
	Tool     json.RawMessage `json:"tool,omitempty"`
	Parent   string          `json:"parent_tool_use_id,omitempty"`
}

// toolID reads the id of the tool call a piece belongs to; "" for none.
func (d deltaData) toolID() string {
	if len(d.Tool) == 0 || string(d.Tool) == "null" {
		return ""
	}
	var t struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(d.Tool, &t)
	if t.ID == "" {
		return "?"
	}
	return t.ID
}

func asEvent(payload any) (core.Event, bool) {
	switch v := payload.(type) {
	case core.Event:
		return v, true
	case *core.Event:
		if v != nil {
			return *v, true
		}
	}
	return core.Event{}, false
}

// add takes a piece. It reports false when the message is not a delta this
// buffer understands; the caller then forwards it unchanged.
func (b *deltaBuffer) add(m core.Message) bool {
	ev, ok := asEvent(m.Payload)
	if !ok || ev.SessionID == "" {
		return false
	}
	var d deltaData
	if json.Unmarshal(ev.Data, &d) != nil {
		return false
	}
	tid := d.toolID()
	if d.Text == "" && tid == "" {
		return true
	}
	if b.size+len(d.Text) > maxPendingDelta {
		// The client is not keeping up. Dropping here, not queueing, is
		// what keeps one slow phone from holding megabytes per session.
		b.dropped++
		return true
	}
	var last *deltaSegment
	for i := len(b.segs) - 1; i >= 0; i-- {
		if b.segs[i].session == ev.SessionID {
			last = b.segs[i]
			break
		}
	}
	if last == nil || last.thinking != d.Thinking || last.toolID != tid || last.parent != d.Parent {
		last = &deltaSegment{session: ev.SessionID, thinking: d.Thinking, toolID: tid, parent: d.Parent}
		if tid != "" {
			last.tool = d.Tool
		}
		b.segs = append(b.segs, last)
	}
	last.text = append(last.text, d.Text...)
	last.time = ev.Time
	b.size += len(d.Text)
	return true
}

// take removes and returns the pending segments, of one session or (with
// "") of all.
func (b *deltaBuffer) take(session string) []*deltaSegment {
	if session == "" {
		out := b.segs
		b.segs, b.size = nil, 0
		return out
	}
	var out, keep []*deltaSegment
	for _, seg := range b.segs {
		if seg.session == session {
			out = append(out, seg)
			b.size -= len(seg.text)
		} else {
			keep = append(keep, seg)
		}
	}
	b.segs = keep
	return out
}

func sseMessage(topic string, payload any) ([]byte, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	// encoding/json never emits a raw newline, so one data line.
	msg := make([]byte, 0, len(data)+len(topic)+16)
	msg = append(msg, "event: "...)
	msg = append(msg, topic...)
	msg = append(msg, "\ndata: "...)
	msg = append(msg, data...)
	msg = append(msg, "\n\n"...)
	return msg, nil
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	var topics []string
	wantDelta := false
	for _, t := range strings.Split(r.URL.Query().Get("topics"), ",") {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if !isStreamTopic(t) {
			httpError(w, http.StatusBadRequest, "unknown topic "+strconv.Quote(t))
			return
		}
		if t == topicSessionDelta {
			wantDelta = true
			continue
		}
		topics = append(topics, t)
	}
	if len(topics) == 0 && !wantDelta {
		// No filter: everything a browser may see. The topics are named,
		// because an unfiltered bus subscription would also deliver topics
		// that are not meant for the UI.
		wantDelta = true
		for _, t := range streamTopics {
			if t != topicSessionDelta {
				topics = append(topics, t)
			}
		}
	}

	// Streaming pieces get a subscription of their own. The bus drops
	// messages for a subscriber whose queue is full; in a shared queue a
	// burst of deltas would push out the events that matter.
	var ch, deltas <-chan core.Message
	if len(topics) > 0 {
		c, cancel := s.deps.Bus.Subscribe(topics...)
		defer cancel()
		ch = c
	}
	if wantDelta {
		c, cancel := s.deps.Bus.Subscribe(topicSessionDelta)
		defer cancel()
		deltas = c
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	// no-transform keeps proxies from compressing, which buffers; the
	// X-Accel-Buffering header turns nginx's response buffering off.
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(w)
	write := func(b []byte) error {
		// A deadline per write, so a client that stopped reading is dropped
		// instead of pinning the subscription; it also replaces a
		// server-wide WriteTimeout, which would cut the stream.
		_ = rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
		if _, err := w.Write(b); err != nil {
			return err
		}
		return rc.Flush()
	}
	send := func(topic string, payload any) error {
		if topic == core.TopicProject {
			payload = s.iconEvent(r.Context(), payload)
		}
		if sess, ok := deref(payload).(core.Session); ok {
			payload = s.withFor(r.Context(), sess)
		}
		msg, err := sseMessage(topic, payload)
		if err != nil {
			s.log.Error("api: event payload not encodable", "topic", topic, "err", err)
			return nil
		}
		return write(msg)
	}
	// Sent at once so the browser's EventSource fires "open" and proxies
	// forward the response head.
	if write([]byte("retry: 3000\n: connected\n\n")) != nil {
		return
	}

	// Each user gets their own cut of the bus: only what they may see.
	// The user is looked up each time: their role may change while this is open.
	id := currentUser(r).ID
	mine := func(m core.Message) bool {
		me, err := s.access.User(r.Context(), id)
		return err == nil && s.visible(r.Context(), me, m.Topic, m.Payload)
	}
	if !s.auth.lives(r.Context(), loginSession(r)) {
		return
	}

	var pending deltaBuffer
	flushTimer := time.NewTimer(time.Hour)
	flushTimer.Stop()
	defer flushTimer.Stop()
	var flushC <-chan time.Time
	// collect takes a delta and everything else that is already queued, so a
	// burst becomes one event even when the flush timer is about to fire.
	collect := func(m core.Message) error {
		for {
			if !mine(m) {
				// Dropped; the rest of the burst is still looked at.
			} else if !pending.add(m) {
				if err := send(m.Topic, m.Payload); err != nil {
					return err
				}
			}
			select {
			case next, ok := <-deltas:
				if !ok {
					deltas = nil
					return nil
				}
				m = next
				continue
			default:
			}
			return nil
		}
	}
	flush := func(session string) error {
		for _, seg := range pending.take(session) {
			data, _ := json.Marshal(deltaData{Text: string(seg.text), Thinking: seg.thinking, Tool: seg.tool, Parent: seg.parent})
			ev := core.Event{SessionID: seg.session, Time: seg.time, Kind: core.EventDelta, Data: data}
			if err := send(topicSessionDelta, ev); err != nil {
				return err
			}
		}
		if len(pending.segs) == 0 {
			flushC = nil
		}
		return nil
	}

	beat := time.NewTicker(s.heartbeat)
	defer beat.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.ctx.Done():
			return
		case <-beat.C:
			// Comment line: keeps idle connections alive through proxies and
			// is how a vanished client is noticed.
			if write([]byte(": ping\n\n")) != nil {
				return
			}
		case m, ok := <-deltas:
			if !ok {
				return
			}
			if collect(m) != nil {
				return
			}
			if flushC == nil && len(pending.segs) > 0 {
				flushTimer.Reset(s.deltaFlush)
				flushC = flushTimer.C
			}
		case <-flushC:
			if flush("") != nil {
				return
			}
		case m, ok := <-ch:
			if !ok {
				return
			}
			if !mine(m) {
				continue
			}
			// An event of a session ends the pieces that came before it:
			// the complete message replaces them in the UI. Pieces that
			// were published earlier must therefore reach the client
			// earlier, including those still queued on the bus.
			if ev, isEvent := asEvent(m.Payload); isEvent && m.Topic == core.TopicSessionEvent && deltas != nil {
			drain:
				for {
					select {
					case d, ok := <-deltas:
						if !ok {
							deltas = nil
							break drain
						}
						if mine(d) && !pending.add(d) && send(d.Topic, d.Payload) != nil {
							return
						}
					default:
						break drain
					}
				}
				if flush(ev.SessionID) != nil {
					return
				}
			}
			if send(m.Topic, m.Payload) != nil {
				return
			}
		}
	}
}

// ---------------------------------------------------------------- terminals

const (
	maxTerminalFrame = 1 << 20
	maxTerminalSize  = 1000
	wsPingInterval   = 30 * time.Second
)

func (s *Server) sessionTerminal(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.serveTerminal(w, r, func(ctx context.Context, cols, rows int) (core.Terminal, error) {
		return s.deps.Sessions.Attach(ctx, id, cols, rows)
	})
}

func (s *Server) accountLogin(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.serveTerminal(w, r, func(ctx context.Context, cols, rows int) (core.Terminal, error) {
		return s.deps.Sessions.Login(ctx, id, cols, rows)
	})
}

func termSize(v string, def int) (int, bool) {
	if v == "" {
		return def, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > maxTerminalSize {
		return 0, false
	}
	return n, true
}

func (s *Server) serveTerminal(w http.ResponseWriter, r *http.Request, open func(ctx context.Context, cols, rows int) (core.Terminal, error)) {
	if !isWebSocketUpgrade(r) {
		w.Header().Set("Upgrade", "websocket")
		httpError(w, http.StatusUpgradeRequired, "this endpoint is a WebSocket")
		return
	}
	q := r.URL.Query()
	cols, ok1 := termSize(q.Get("cols"), 80)
	rows, ok2 := termSize(q.Get("rows"), 24)
	if !ok1 || !ok2 {
		httpError(w, http.StatusBadRequest, "cols and rows must be between 1 and 1000")
		return
	}

	if !s.auth.lives(r.Context(), loginSession(r)) {
		httpError(w, http.StatusUnauthorized, "login required")
		return
	}
	// The terminal is opened before the upgrade so that a missing session or
	// account is an ordinary HTTP error the UI can show.
	term, err := open(r.Context(), cols, rows)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// The Origin header was already compared with public_url in
		// checkAPIRequest; this repeats it inside the library rather than
		// switching its own check off.
		OriginPatterns:  []string{s.originURL.Host},
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		_ = term.Close()
		return
	}
	s.bridgeTerminal(r.Context(), conn, term)
}

type termControl struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// bridgeTerminal copies bytes between the socket and the terminal until
// either side ends, then closes both.
func (s *Server) bridgeTerminal(ctx context.Context, conn *websocket.Conn, term core.Terminal) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	conn.SetReadLimit(maxTerminalFrame)

	type result struct {
		err      error
		fromTerm bool
	}
	results := make(chan result, 3)
	var wg sync.WaitGroup

	wg.Add(1)
	go func() { // terminal -> browser
		defer wg.Done()
		buf := make([]byte, 32<<10)
		for {
			n, err := term.Read(buf)
			if n > 0 {
				wctx, wcancel := context.WithTimeout(ctx, streamWriteTimeout)
				werr := conn.Write(wctx, websocket.MessageBinary, buf[:n])
				wcancel()
				if werr != nil {
					results <- result{err: werr}
					return
				}
			}
			if err != nil {
				results <- result{err: err, fromTerm: true}
				return
			}
		}
	}()

	wg.Add(1)
	go func() { // browser -> terminal
		defer wg.Done()
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				results <- result{err: err}
				return
			}
			if typ == websocket.MessageBinary {
				if _, err := term.Write(data); err != nil {
					results <- result{err: err, fromTerm: true}
					return
				}
				continue
			}
			var c termControl
			if json.Unmarshal(data, &c) != nil {
				continue
			}
			if c.Type == "resize" && c.Cols >= 1 && c.Cols <= maxTerminalSize && c.Rows >= 1 && c.Rows <= maxTerminalSize {
				if err := term.Resize(c.Cols, c.Rows); err != nil {
					s.log.Warn("api: terminal resize failed", "err", err)
				}
			}
		}
	}()

	wg.Add(1)
	go func() { // keep-alive through proxies, and detection of dead peers
		defer wg.Done()
		t := time.NewTicker(wsPingInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pctx, pcancel := context.WithTimeout(ctx, streamWriteTimeout)
				err := conn.Ping(pctx)
				pcancel()
				if err != nil {
					results <- result{err: err}
					return
				}
			}
		}
	}()

	var res result
	select {
	case res = <-results:
	case <-ctx.Done(): // logout, session end or server shutdown
	case <-s.ctx.Done():
	}

	// Closing the terminal unblocks its reader; closing the socket unblocks
	// the socket reader.
	_ = term.Close()
	if s.stopping.Load() {
		// The browser connects again by itself.
		_ = conn.Close(websocket.StatusServiceRestart, "Galactus is restarting")
	} else if res.fromTerm {
		// A PTY whose process exited reports EOF or EIO depending on the
		// platform; for the browser both mean "the terminal is over".
		_ = conn.Close(websocket.StatusNormalClosure, "terminal closed")
	} else {
		_ = conn.Close(websocket.StatusGoingAway, "")
	}
	cancel()

	// A terminal whose Read ignores Close must not pin the handler forever.
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		s.log.Warn("api: terminal did not stop reading after close")
	}
}
