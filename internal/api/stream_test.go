package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/core"
)

type sseEvent struct{ event, data string }

// readSSE parses the stream into events and comment lines.
func readSSE(body io.Reader) (<-chan sseEvent, <-chan string) {
	events := make(chan sseEvent, 64)
	comments := make(chan string, 64)
	go func() {
		defer close(events)
		defer close(comments)
		sc := bufio.NewScanner(body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if ev.event != "" || ev.data != "" {
					events <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, ":"):
				select {
				case comments <- strings.TrimSpace(line[1:]):
				default:
				}
			case strings.HasPrefix(line, "event: "):
				ev.event = line[len("event: "):]
			case strings.HasPrefix(line, "data: "):
				ev.data = line[len("data: "):]
			}
		}
	}()
	return events, comments
}

func recv[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v, ok := <-ch:
		if !ok {
			t.Fatalf("%s: stream ended", what)
		}
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
	panic("unreachable")
}

func openSSE(t *testing.T, e *env, query string) (*http.Response, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", e.base+"/api/v1/events"+query, nil)
	req.AddCookie(e.cookie)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); res.Body.Close() })
	return res, cancel
}

func TestSSE(t *testing.T) {
	e := newEnv(t).login()
	before := e.bus.subscribers()

	res, cancel := openSSE(t, e, "")
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("content type %q", ct)
	}
	// What keeps reverse proxies from holding events back.
	if res.Header.Get("X-Accel-Buffering") != "no" || !strings.Contains(res.Header.Get("Cache-Control"), "no-transform") || !strings.Contains(res.Header.Get("Cache-Control"), "no-cache") {
		t.Errorf("proxy headers: %v", res.Header)
	}
	if res.Header.Get("Content-Encoding") != "" || res.Header.Get("Content-Length") != "" {
		t.Errorf("stream is encoded or has a length: %v", res.Header)
	}
	events, comments := readSSE(res.Body)
	if c := recv(t, comments, "opening comment"); c != "connected" {
		t.Errorf("first comment %q", c)
	}
	// Two subscriptions: one for events, one for streaming pieces.
	eventually(t, "subscription", func() bool { return e.bus.subscribers() == before+2 })

	e.bus.Publish(core.TopicSessionState, core.Session{ID: "s1", State: core.SessionRunning, Title: "line1\nline2"})
	ev := recv(t, events, "session.state event")
	if ev.event != "session.state" || !strings.Contains(ev.data, `"id":"s1"`) || !strings.Contains(ev.data, `"state":"running"`) || !strings.Contains(ev.data, `line1\nline2`) {
		t.Errorf("event %+v", ev)
	}
	e.bus.Publish(core.TopicNode, core.Node{ID: "n1"})
	if ev := recv(t, events, "node event"); ev.event != "node" {
		t.Errorf("event %+v", ev)
	}

	// Disconnecting releases the subscription.
	cancel()
	eventually(t, "unsubscribe after disconnect", func() bool { return e.bus.subscribers() == before })
}

func TestSSEFilterAndHeartbeat(t *testing.T) {
	e := newEnv(t).login()
	e.srv.heartbeat = 20 * time.Millisecond
	res, _ := openSSE(t, e, "?topics=question,%20job")
	events, comments := readSSE(res.Body)
	recv(t, comments, "opening comment")
	eventually(t, "subscription", func() bool { return e.bus.subscribers() == 2 })

	e.bus.Publish(core.TopicSessionState, core.Session{ID: "s1"})
	e.bus.Publish(core.TopicNode, core.Node{ID: "n1"})
	e.bus.Publish(core.TopicJob, core.Job{ID: "j1"})
	e.bus.Publish(core.TopicQuestion, core.Question{ID: "q1", Answered: true})
	if ev := recv(t, events, "job event"); ev.event != "job" {
		t.Errorf("filtered stream delivered %+v first", ev)
	}
	if ev := recv(t, events, "question event"); ev.event != "question" {
		t.Errorf("filtered stream delivered %+v", ev)
	}
	if c := recv(t, comments, "heartbeat"); c != "ping" {
		t.Errorf("heartbeat comment %q", c)
	}
}

func TestSSEEndsOnLogout(t *testing.T) {
	e := newEnv(t).login()
	res, _ := openSSE(t, e, "")
	events, comments := readSSE(res.Body)
	recv(t, comments, "opening comment")
	wantStatus(t, e.do("POST", "/api/v1/auth/logout", ""), 200)
	select {
	case _, ok := <-events:
		if ok {
			t.Fatal("event after logout")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream still open after logout")
	}
	eventually(t, "unsubscribe after logout", func() bool { return e.bus.subscribers() == 1 })
}

func dialWS(t *testing.T, e *env, path string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h := http.Header{"Origin": {e.origin}}
	if e.cookie != nil {
		h.Set("Cookie", e.cookie.Name+"="+e.cookie.Value)
	}
	conn, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.base, "http")+path, &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		status := 0
		if res != nil {
			status = res.StatusCode
		}
		t.Fatalf("websocket dial %s: %v (status %d)", path, err, status)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return conn
}

func TestTerminalBridge(t *testing.T) {
	e := newEnv(t).login()
	conn := dialWS(t, e, "/api/v1/sessions/s1/terminal?cols=120&rows=40")
	if !e.rec.has("Sessions.Attach s1 120 40") {
		t.Fatalf("calls:\n%s", e.rec.all())
	}
	term := e.sessions.lastTerm()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Terminal output arrives as binary frames, bytes untouched.
	raw := []byte("\x1b[31mhi\x00\xff\r\n")
	term.out <- raw
	typ, data, err := conn.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || !bytes.Equal(data, raw) {
		t.Fatalf("read: %v %v %q", err, typ, data)
	}

	// Binary frames from the browser are keystrokes.
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("ls\r")); err != nil {
		t.Fatal(err)
	}
	if got := recv(t, term.in, "terminal input"); string(got) != "ls\r" {
		t.Fatalf("terminal got %q", got)
	}

	// Text frames are control messages and never reach the process.
	for _, msg := range []string{`{"type":"resize","cols":100,"rows":30}`, `{"type":"resize","cols":0,"rows":30}`, `{"type":"nope"}`, `not json`} {
		if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	if got := recv(t, term.resized, "resize"); got != [2]int{100, 30} {
		t.Fatalf("resize %v", got)
	}
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if got := recv(t, term.in, "terminal input"); string(got) != "x" {
		t.Fatalf("control message leaked into the terminal: %q", got)
	}
	select {
	case r := <-term.resized:
		t.Fatalf("invalid resize applied: %v", r)
	default:
	}

	// The socket going away closes the terminal.
	conn.Close(websocket.StatusNormalClosure, "")
	waitClosed(t, term.closed, "terminal close after socket close")
}

func TestTerminalEndClosesSocket(t *testing.T) {
	e := newEnv(t).login()
	conn := dialWS(t, e, "/api/v1/accounts/a1/login")
	if !e.rec.has("Sessions.Login a1 80 24") {
		t.Fatalf("calls:\n%s", e.rec.all())
	}
	term := e.sessions.lastTerm()
	term.out <- []byte("bye")
	close(term.out) // the process exits

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, data, err := conn.Read(ctx); err != nil || string(data) != "bye" {
		t.Fatalf("read: %v %q", err, data)
	}
	_, _, err := conn.Read(ctx)
	var ce websocket.CloseError
	if !errors.As(err, &ce) || ce.Code != websocket.StatusNormalClosure {
		t.Fatalf("socket not closed normally: %v", err)
	}
	waitClosed(t, term.closed, "terminal close")
}

func TestTerminalEndsOnLogoutAndRejectsBadSize(t *testing.T) {
	e := newEnv(t).login()
	wantStatus(t, e.do("GET", "/api/v1/sessions/s1/terminal?cols=0", "", wsHeaders(e)...), 400)
	wantStatus(t, e.do("GET", "/api/v1/sessions/s1/terminal?rows=100000", "", wsHeaders(e)...), 400)

	conn := dialWS(t, e, "/api/v1/sessions/s1/terminal")
	term := e.sessions.lastTerm()
	wantStatus(t, e.do("POST", "/api/v1/auth/logout", ""), 200)
	waitClosed(t, term.closed, "terminal close after logout")
	if !socketClosed(conn) {
		t.Fatal("socket still open after logout")
	}
}

func TestSSETopics(t *testing.T) {
	e := newEnv(t).login()
	// Every topic of docs/API.md can be asked for by name.
	all := "session.event,session.state,question,idea,node,job,account,pull_request,project,deployment,target,preview,preview.removed,node.removed,account.removed,session.delta"
	res, _ := openSSE(t, e, "?topics="+all)
	if res.StatusCode != 200 {
		t.Fatalf("status %d for %s", res.StatusCode, all)
	}
	events, comments := readSSE(res.Body)
	recv(t, comments, "opening comment")
	eventually(t, "subscription", func() bool { return e.bus.subscribers() == 3 })

	e.bus.Publish(core.TopicDeployment, core.Deployment{ID: "d1", State: core.DeployBuilding})
	e.bus.Publish(core.TopicNodeRemoved, "n1")
	e.bus.Publish(topicPreviewRemoved, "pv1")
	e.bus.Publish(core.TopicPreview, core.Preview{ID: "pv2", URL: "https://pv2.preview.test"})
	// Topics that exist on the bus for other parts of galactusd stay there,
	// also for a stream without a filter.
	e.bus.Publish("internal.secret", "do not show")
	e.bus.Publish(core.TopicTarget, core.DeployTarget{ID: "t1"})
	want := []sseEvent{
		{"deployment", ""}, {"node.removed", `"n1"`}, {"preview.removed", `"pv1"`}, {"preview", ""}, {"target", ""},
	}
	for _, w := range want {
		ev := recv(t, events, w.event)
		if ev.event != w.event || (w.data != "" && ev.data != w.data) {
			t.Fatalf("got %+v, want %+v", ev, w)
		}
	}

	res2, _ := openSSE(t, e, "")
	events2, comments2 := readSSE(res2.Body)
	recv(t, comments2, "opening comment")
	eventually(t, "second subscription", func() bool { return e.bus.subscribers() == 5 })
	e.bus.Publish("internal.secret", "do not show")
	e.bus.Publish(core.TopicProject, core.Project{ID: "p1"})
	if ev := recv(t, events2, "project"); ev.event != "project" {
		t.Fatalf("unfiltered stream delivered %+v", ev)
	}
}

func delta(session, text string, thinking bool) core.Event {
	data, _ := json.Marshal(map[string]any{"text": text, "thinking": thinking})
	return core.Event{SessionID: session, Kind: core.EventDelta, Time: time.Unix(1700000000, 0).UTC(), Data: data}
}

type gotDelta struct {
	session, text string
	thinking      bool
}

func parseDelta(t *testing.T, ev sseEvent) gotDelta {
	t.Helper()
	var e core.Event
	var d deltaData
	if err := json.Unmarshal([]byte(ev.data), &e); err != nil {
		t.Fatalf("%v: %s", err, ev.data)
	}
	if err := json.Unmarshal(e.Data, &d); err != nil {
		t.Fatalf("%v: %s", err, ev.data)
	}
	if e.Kind != core.EventDelta || e.Seq != 0 {
		t.Fatalf("delta event has kind %q seq %d: %s", e.Kind, e.Seq, ev.data)
	}
	return gotDelta{e.SessionID, d.Text, d.Thinking}
}

// Streaming pieces arrive a few characters at a time. A client gets them
// joined: far fewer events, the same text, in order, per session.
func TestSSEDeltaCoalescing(t *testing.T) {
	e := newEnv(t).login()
	e.srv.deltaFlush = 30 * time.Millisecond
	res, _ := openSSE(t, e, "")
	events, comments := readSSE(res.Body)
	recv(t, comments, "opening comment")
	eventually(t, "subscription", func() bool { return e.bus.subscribers() == 3 })

	const pieces = 200
	var wantA, wantB, wantThink string
	for i := 0; i < 20; i++ {
		piece := fmt.Sprintf("t%d ", i)
		wantThink += piece
		e.bus.Publish(topicSessionDelta, delta("sA", piece, true))
	}
	for i := 0; i < pieces; i++ {
		a, b := fmt.Sprintf("a%d ", i), fmt.Sprintf("b%d ", i)
		wantA += a
		wantB += b
		e.bus.Publish(topicSessionDelta, delta("sA", a, false))
		e.bus.Publish(topicSessionDelta, &core.Event{SessionID: "sB", Kind: core.EventDelta, Data: []byte(`{"text":"` + b + `"}`)})
		if i%50 == 49 {
			time.Sleep(time.Millisecond)
		}
	}
	// The complete message ends the stream of pieces: everything published
	// before it is delivered before it.
	e.bus.Publish(core.TopicSessionEvent, core.Event{SessionID: "sA", Seq: 9, Kind: core.EventAssistant, Data: []byte(`{"text":"full"}`)})

	var gotA, gotB, gotThink string
	n := 0
	for {
		ev := recv(t, events, "delta or final event")
		if ev.event == "session.event" {
			break
		}
		if ev.event != "session.delta" {
			t.Fatalf("unexpected event %+v", ev)
		}
		n++
		d := parseDelta(t, ev)
		switch {
		case d.session == "sA" && d.thinking:
			if gotA != "" {
				t.Fatal("thinking text delivered after answer text")
			}
			gotThink += d.text
		case d.session == "sA":
			gotA += d.text
		case d.session == "sB" && !d.thinking:
			gotB += d.text
		default:
			t.Fatalf("unexpected delta %+v", d)
		}
	}
	if gotA != wantA || gotThink != wantThink {
		t.Fatalf("session A text was not delivered completely and in order before its final event:\n got %q\nwant %q", gotA, wantA)
	}
	// Session B has no final event yet; the rest follows with the next flush.
	for gotB != wantB {
		ev := recv(t, events, "rest of session B")
		n++
		gotB += parseDelta(t, ev).text
		if len(gotB) > len(wantB) {
			t.Fatalf("session B got %q", gotB)
		}
	}
	if n > 60 {
		t.Fatalf("%d pieces were sent as %d events; they are not coalesced", 2*pieces+20, n)
	}
	t.Logf("%d pieces delivered as %d events", 2*pieces+20, n)
}

// A filter without session.delta means no pieces at all, and one with only
// session.delta nothing else.
func TestSSEDeltaFilter(t *testing.T) {
	e := newEnv(t).login()
	e.srv.deltaFlush = 5 * time.Millisecond
	res, _ := openSSE(t, e, "?topics=session.event")
	events, comments := readSSE(res.Body)
	recv(t, comments, "opening comment")
	res2, _ := openSSE(t, e, "?topics=session.delta")
	events2, comments2 := readSSE(res2.Body)
	recv(t, comments2, "opening comment")
	eventually(t, "subscriptions", func() bool { return e.bus.subscribers() == 3 })

	e.bus.Publish(topicSessionDelta, delta("s1", "piece", false))
	e.bus.Publish(core.TopicSessionEvent, core.Event{SessionID: "s1", Seq: 1, Kind: core.EventAssistant})
	if ev := recv(t, events, "event"); ev.event != "session.event" {
		t.Fatalf("stream without session.delta got %+v", ev)
	}
	if ev := recv(t, events2, "delta"); ev.event != "session.delta" || parseDelta(t, ev).text != "piece" {
		t.Fatalf("delta stream got %+v", ev)
	}
	select {
	case ev := <-events2:
		t.Fatalf("delta-only stream got %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestDeltaBuffer(t *testing.T) {
	var b deltaBuffer
	msg := func(ev any) core.Message { return core.Message{Topic: topicSessionDelta, Payload: ev} }

	// Not a delta this buffer understands: the caller forwards it.
	for _, payload := range []any{"text", core.Session{ID: "s"}, (*core.Event)(nil), core.Event{Data: []byte(`{"text":"x"}`)}, core.Event{SessionID: "s", Data: []byte(`not json`)}} {
		if b.add(msg(payload)) {
			t.Errorf("payload %#v was swallowed", payload)
		}
	}
	// Runs of the same kind are joined, a change of kind starts a new run,
	// and sessions do not mix.
	b.add(msg(delta("s1", "think ", true)))
	b.add(msg(delta("s2", "other", false)))
	b.add(msg(delta("s1", "more", true)))
	b.add(msg(delta("s1", "", false))) // empty: nothing to say
	b.add(msg(delta("s1", "answer", false)))
	b.add(msg(delta("s1", " goes on", false)))
	if b.size != len("think moreotheranswer goes on") {
		t.Fatalf("size %d", b.size)
	}
	got := b.take("s1")
	if len(got) != 2 || string(got[0].text) != "think more" || !got[0].thinking || string(got[1].text) != "answer goes on" || got[1].thinking {
		t.Fatalf("segments of s1: %+v", got)
	}
	if b.size != len("other") || len(b.segs) != 1 {
		t.Fatalf("after taking s1: size %d, %d segments", b.size, len(b.segs))
	}
	if rest := b.take(""); len(rest) != 1 || string(rest[0].text) != "other" || b.size != 0 || len(b.segs) != 0 {
		t.Fatalf("rest: %+v, size %d", rest, b.size)
	}

	// A client that does not keep up: memory stays bounded, pieces are
	// dropped and counted.
	big := strings.Repeat("x", 1000)
	for i := 0; i < 5000; i++ {
		b.add(msg(delta(fmt.Sprintf("s%d", i%7), big, false)))
	}
	if b.size > maxPendingDelta || b.size < maxPendingDelta-len(big) {
		t.Fatalf("pending %d bytes, limit %d", b.size, maxPendingDelta)
	}
	if b.dropped != 5000-maxPendingDelta/len(big) {
		t.Fatalf("dropped %d", b.dropped)
	}
	total := 0
	for _, seg := range b.take("") {
		total += len(seg.text)
	}
	if total > maxPendingDelta {
		t.Fatalf("held %d bytes", total)
	}
}

// A client that stopped reading must not slow the publisher down, however
// many pieces are published, and other clients keep receiving.
func TestSSEDeltaBackpressureNeverBlocksTheBus(t *testing.T) {
	e := newEnv(t).login()
	e.srv.deltaFlush = time.Millisecond

	// The stuck client: connected, never reads.
	stuck, _ := openSSE(t, e, "")
	_ = stuck
	healthy, _ := openSSE(t, e, "?topics=question")
	events, comments := readSSE(healthy.Body)
	recv(t, comments, "opening comment")
	eventually(t, "subscriptions", func() bool { return e.bus.subscribers() == 4 })

	piece := delta("s1", strings.Repeat("x", 4096), false)
	done := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		for i := 0; i < 20000; i++ { // 80 MB, far more than any socket buffer
			e.bus.Publish(topicSessionDelta, piece)
		}
		done <- time.Since(start)
	}()
	select {
	case d := <-done:
		t.Logf("published 20000 pieces in %s with a stuck client", d)
	case <-time.After(10 * time.Second):
		t.Fatal("publishing blocked behind a client that does not read")
	}
	e.bus.Publish(core.TopicQuestion, core.Question{ID: "q1"})
	if ev := recv(t, events, "question on the healthy stream"); ev.event != "question" {
		t.Fatalf("healthy stream got %+v", ev)
	}
}

// The input of a tool call arrives as fragments of JSON, marked with the
// tool; a sub-agent's writing is marked with its parent. Without the marks
// the browser shows both as the agent's answer, which is how raw JSON
// reached the conversation.
func TestDeltaBufferKeepsToolAndParentMarks(t *testing.T) {
	var b deltaBuffer
	add := func(data string) {
		b.add(core.Message{Topic: topicSessionDelta, Payload: core.Event{SessionID: "s", Kind: core.EventDelta, Data: []byte(data)}})
	}
	add(`{"text":"Let me look. ","thinking":false}`)
	add(`{"text":"","thinking":false,"tool":{"id":"t1","name":"Bash"}}`)
	add(`{"text":"{\"command\":","thinking":false,"tool":{"id":"t1","name":"Bash"}}`)
	add(`{"text":"\"ls\"}","thinking":false,"tool":{"id":"t1","name":"Bash"}}`)
	add(`{"text":"sub says","thinking":false,"parent_tool_use_id":"t0"}`)
	add(`{"text":"Done.","thinking":false}`)

	segs := b.take("s")
	if len(segs) != 4 {
		t.Fatalf("%d segments, want answer, tool input, sub-agent, answer", len(segs))
	}
	if string(segs[0].text) != "Let me look. " || segs[0].toolID != "" || segs[0].parent != "" {
		t.Errorf("answer segment: %+v", segs[0])
	}
	if segs[1].toolID != "t1" || string(segs[1].text) != `{"command":"ls"}` || !strings.Contains(string(segs[1].tool), `"Bash"`) {
		t.Errorf("tool segment: id %q text %q tool %s", segs[1].toolID, segs[1].text, segs[1].tool)
	}
	if segs[2].parent != "t0" || segs[2].toolID != "" {
		t.Errorf("sub-agent segment: %+v", segs[2])
	}
	if string(segs[3].text) != "Done." || segs[3].toolID != "" || segs[3].parent != "" {
		t.Errorf("last segment: %+v", segs[3])
	}
	for _, seg := range segs {
		if seg.toolID == "" && seg.parent == "" && strings.Contains(string(seg.text), "command") {
			t.Errorf("tool input leaked into answer text: %q", seg.text)
		}
	}
}
