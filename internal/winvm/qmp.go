package winvm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
)

// QMP is a client for the QEMU Machine Protocol: newline-delimited JSON over
// a unix socket. Commands are answered in order of their id; events arrive
// in between.
type QMP struct {
	conn net.Conn

	wmu sync.Mutex // serialises writes

	mu      sync.Mutex
	nextID  uint64
	pending map[string]chan qmpReply
	err     error // set once the reader has stopped

	events chan QMPEvent
	done   chan struct{}
}

// QMPEvent is an asynchronous notification such as SHUTDOWN or RESET.
type QMPEvent struct {
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
}

// QMPError is an error QEMU returned for a command.
type QMPError struct {
	Class string `json:"class"`
	Desc  string `json:"desc"`
}

func (e *QMPError) Error() string { return "qmp: " + e.Class + ": " + e.Desc }

type qmpReply struct {
	Return json.RawMessage `json:"return"`
	Error  *QMPError       `json:"error"`
}

type qmpMessage struct {
	qmpReply
	QMPEvent
	ID       string          `json:"id"`
	Greeting json.RawMessage `json:"QMP"`
}

// DialQMP connects to QEMU's monitor socket and negotiates capabilities.
func DialQMP(ctx context.Context, path string) (*QMP, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	q := &QMP{
		conn:    conn,
		pending: map[string]chan qmpReply{},
		events:  make(chan QMPEvent, 64),
		done:    make(chan struct{}),
	}
	r := bufio.NewReaderSize(conn, 64<<10)

	// The greeting comes first and unprompted. A context that ends while
	// waiting for it must not leave the caller hanging on a dead QEMU.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	line, err := r.ReadBytes('\n')
	if !stop() {
		conn.Close()
		return nil, ctx.Err()
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("qmp: read greeting: %w", err)
	}
	var greeting qmpMessage
	if err := json.Unmarshal(line, &greeting); err != nil || greeting.Greeting == nil {
		conn.Close()
		return nil, fmt.Errorf("qmp: unexpected greeting %q", line)
	}

	go q.read(r)
	if err := q.Execute(ctx, "qmp_capabilities", nil, nil); err != nil {
		q.Close()
		return nil, err
	}
	return q, nil
}

func (q *QMP) read(r *bufio.Reader) {
	var err error
	for {
		var line []byte
		if line, err = r.ReadBytes('\n'); err != nil {
			break
		}
		var m qmpMessage
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		if m.Event != "" {
			select {
			case q.events <- m.QMPEvent:
			default:
				// Nobody is listening; events are advisory and state can
				// always be queried, so dropping beats blocking replies.
			}
			continue
		}
		q.mu.Lock()
		ch := q.pending[m.ID]
		delete(q.pending, m.ID)
		q.mu.Unlock()
		if ch != nil {
			ch <- m.qmpReply
		}
	}
	q.mu.Lock()
	q.err = fmt.Errorf("qmp: connection closed: %w", err)
	q.mu.Unlock()
	close(q.done)
}

// Close closes the connection. QEMU keeps running.
func (q *QMP) Close() error { return q.conn.Close() }

// Events delivers asynchronous events. Events are dropped when the channel
// is full.
func (q *QMP) Events() <-chan QMPEvent { return q.events }

// Done is closed when the connection has ended, which also happens when
// QEMU exits.
func (q *QMP) Done() <-chan struct{} { return q.done }

// Execute runs one command. args and result may be nil.
func (q *QMP) Execute(ctx context.Context, command string, args, result any) error {
	q.mu.Lock()
	if q.err != nil {
		q.mu.Unlock()
		return q.err
	}
	q.nextID++
	id := strconv.FormatUint(q.nextID, 10)
	ch := make(chan qmpReply, 1)
	q.pending[id] = ch
	q.mu.Unlock()

	req := struct {
		Execute   string `json:"execute"`
		Arguments any    `json:"arguments,omitempty"`
		ID        string `json:"id"`
	}{command, args, id}
	buf, err := json.Marshal(req)
	if err != nil {
		return err
	}
	q.wmu.Lock()
	_, err = q.conn.Write(append(buf, '\n'))
	q.wmu.Unlock()
	if err != nil {
		q.forget(id)
		return fmt.Errorf("qmp: %s: %w", command, err)
	}

	select {
	case rep := <-ch:
		if rep.Error != nil {
			return fmt.Errorf("%s: %w", command, rep.Error)
		}
		if result != nil {
			if err := json.Unmarshal(rep.Return, result); err != nil {
				return fmt.Errorf("qmp: %s: decode reply: %w", command, err)
			}
		}
		return nil
	case <-q.done:
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.err
	case <-ctx.Done():
		q.forget(id)
		return ctx.Err()
	}
}

func (q *QMP) forget(id string) {
	q.mu.Lock()
	delete(q.pending, id)
	q.mu.Unlock()
}

// RunState reports QEMU's run state: "running", "paused", "shutdown", ...
func (q *QMP) RunState(ctx context.Context) (string, error) {
	var r struct {
		Status string `json:"status"`
	}
	err := q.Execute(ctx, "query-status", nil, &r)
	return r.Status, err
}

// Powerdown presses the virtual power button. The guest decides whether and
// when to shut down.
func (q *QMP) Powerdown(ctx context.Context) error {
	return q.Execute(ctx, "system_powerdown", nil, nil)
}

// Quit makes QEMU exit at once, like pulling the plug on the guest.
func (q *QMP) Quit(ctx context.Context) error {
	err := q.Execute(ctx, "quit", nil, nil)
	select {
	case <-q.done:
		// QEMU may close the socket before the reply is out.
		return nil
	default:
		return err
	}
}

// SendKey presses and releases one key, named by its QKeyCode ("ret").
func (q *QMP) SendKey(ctx context.Context, qcode string) error {
	type key struct {
		Type string `json:"type"`
		Data string `json:"data"`
	}
	return q.Execute(ctx, "send-key", map[string]any{"keys": []key{{"qcode", qcode}}}, nil)
}

// SetBalloon asks the guest to shrink or grow to the given amount of
// memory. It returns at once; BalloonActual shows what the guest did.
func (q *QMP) SetBalloon(ctx context.Context, bytes uint64) error {
	return q.Execute(ctx, "balloon", map[string]any{"value": bytes}, nil)
}

// BalloonActual reports the memory currently left to the guest.
func (q *QMP) BalloonActual(ctx context.Context) (uint64, error) {
	var r struct {
		Actual uint64 `json:"actual"`
	}
	err := q.Execute(ctx, "query-balloon", nil, &r)
	return r.Actual, err
}

// CPUCount reports the number of vCPUs currently plugged in.
func (q *QMP) CPUCount(ctx context.Context) (int, error) {
	var r []json.RawMessage
	err := q.Execute(ctx, "query-cpus-fast", nil, &r)
	return len(r), err
}

// ErrNoFreeCPUSlot is returned when the VM already has its maximum of vCPUs.
var ErrNoFreeCPUSlot = errors.New("no free vCPU slot: the VM was started with a lower max_cpus")

// AddCPU plugs one more vCPU into the running machine.
func (q *QMP) AddCPU(ctx context.Context) error {
	var slots []struct {
		Type    string         `json:"type"`
		Props   map[string]any `json:"props"`
		QOMPath string         `json:"qom-path"`
	}
	if err := q.Execute(ctx, "query-hotpluggable-cpus", nil, &slots); err != nil {
		return err
	}
	// QEMU lists the slots from the highest core id down; fill from the
	// lowest so the guest's CPU numbering stays dense.
	for i := len(slots) - 1; i >= 0; i-- {
		s := slots[i]
		if s.QOMPath != "" {
			continue
		}
		args := map[string]any{"driver": s.Type}
		id := "cpu"
		for _, k := range []string{"socket-id", "die-id", "cluster-id", "module-id", "core-id", "thread-id"} {
			if v, ok := s.Props[k]; ok {
				args[k] = v
				id += fmt.Sprintf("-%v", v)
			}
		}
		args["id"] = id
		return q.Execute(ctx, "device_add", args, nil)
	}
	return ErrNoFreeCPUSlot
}
