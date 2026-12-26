package clusteragent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// The copy of a service's data on its standby. The owner sends what has
// changed, in blocks, every few seconds. Most is read while the service runs;
// then it is frozen for a moment, and what changed in between is read again. So
// a copy is the data as it was at one moment, as after a power cut.
//
// The standby writes all of it into a journal first. Only a complete one is
// carried out, which can be done again after a crash, so what it has is always
// one whole copy or the next.

const (
	copyBlock = 64 << 10
	// freezeMost is how long a service may stand still for a copy.
	// It is not held at all when looking through what changes takes longer than
	// pauseMost while it runs.
	freezeMost = 2 * time.Second
	pauseMost  = time.Second
	copyEvery  = 20 * time.Second
	// tooBusyMin and tooBusyMax are the pauses after a copy that took too long
	// for that: each try reads and sends a lot for nothing.
	tooBusyMin = 10 * time.Minute
	tooBusyMax = 6 * time.Hour
	// failedMost is the longest pause after a copy that did not get there: a
	// disk that was full has room again some time.
	failedMost = 30 * time.Minute
	// racy is how close to a look a change may be for its time not to tell it
	// from a later one.
	racy = 2 * time.Second
)

type blockSum [16]byte

func sumOf(b []byte) blockSum {
	s := sha256.Sum256(b)
	return blockSum(s[:16])
}

// quickSeed is another one in every process, so quick sums mean nothing to
// others. They are ten times as fast, and tell which blocks did not change.
var quickSeed = maphash.MakeSeed()

// blocks are the sums of a file that was read.
type blocks struct {
	quick []uint64
	sums  []blockSum
}

// entry is a file, directory or link.
type entry struct {
	Path string // relative
	Mode uint32 // with the type, as in stat
	UID  uint32
	GID  uint32
	Size int64
	Time int64 // of the last change, in ns
	Link string
	Sums []blockSum
}

// An index travels as JSON, which has no way to write a name that is not UTF-8.
type entryJSON struct {
	plainEntry
	RawPath, RawLink []byte `json:",omitempty"`
}

type plainEntry entry

func (e entry) MarshalJSON() ([]byte, error) {
	j := entryJSON{plainEntry: plainEntry(e)}
	if !utf8.ValidString(e.Path) {
		j.RawPath = []byte(e.Path)
	}
	if !utf8.ValidString(e.Link) {
		j.RawLink = []byte(e.Link)
	}
	return json.Marshal(j)
}

func (e *entry) UnmarshalJSON(b []byte) error {
	var j entryJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	*e = entry(j.plainEntry)
	if len(j.RawPath) > 0 {
		e.Path = string(j.RawPath)
	}
	if len(j.RawLink) > 0 {
		e.Link = string(j.RawLink)
	}
	return nil
}

func (e entry) file() bool { return e.Mode&unix.S_IFMT == unix.S_IFREG }
func (e entry) dir() bool  { return e.Mode&unix.S_IFMT == unix.S_IFDIR }

// sameMeta: nothing but the content could differ.
func (e entry) sameMeta(o entry) bool {
	return e.Mode == o.Mode && e.UID == o.UID && e.GID == o.GID && e.Size == o.Size && e.Link == o.Link && (e.dir() || e.Time == o.Time)
}

// record is one step of a journal.
type record struct {
	Begin *begin
	Put   *entry // without Sums
	Block *block
	Drop  string
	End   *end
}

type begin struct {
	// Base is the copy this one changes, "" for a new one.
	Base string
}

type block struct {
	Path string
	At   int64
	Data []byte
}

type end struct {
	ID string
	// Age is how long before the end was sent the data was like this.
	Age time.Duration
}

// copyMeta is what a machine knows of a copy it has.
type copyMeta struct {
	ID string    `json:"id"`
	At time.Time `json:"at"` // by the clock of this machine
}

type index struct {
	ID      string  `json:"id"`
	Entries []entry `json:"entries"`
}

func (n *Node) dataDir(id string) string { return filepath.Join(n.dirs.State, unitPrefix+id) }
func (n *Node) copyDir(id string, name ...string) string {
	return filepath.Join(append([]string{n.dataDir(id) + ".copy"}, name...)...)
}

func (n *Node) copyMeta(id string) copyMeta {
	var m copyMeta
	_ = readJSON(n.copyDir(id, "meta"), &m)
	return m
}

func (n *Node) copyLock(id string) *sync.Mutex {
	l, _ := n.copies.LoadOrStore(id, &sync.Mutex{})
	return l.(*sync.Mutex)
}

// ----------------------------------------------------------------- standby

// newJournal is a journal that is still arriving.
const newJournal = "journal.new-*"

var errStale = errors.New("the copy here is another one")

// refuses says why a copy from a machine is not taken. n.mu is held.
func (n *Node) refuses(from, id string, epoch int64) error {
	s, _, ok := n.service(id)
	switch {
	case !ok || s.Epoch != epoch || s.Owner != from || s.Standby != n.cfg.Me || !s.Data:
		return errors.New("this server is not the standby")
	case n.takenLocked(s) != nil || n.kept[id].Voted >= epoch:
		// Data of an owner that has been given up must not get into what
		// the service goes on with here.
		return errors.New("another server has taken the service over")
	}
	return nil
}

func (n *Node) mayReceive(from, id string, epoch int64) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.refuses(from, id, epoch)
}

// receive takes a copy from the owner.
func (n *Node) receive(from, id string, epoch int64, body io.Reader) error {
	if err := n.mayReceive(from, id, epoch); err != nil {
		return err
	}
	if err := os.MkdirAll(n.copyDir(id), 0o700); err != nil {
		return err
	}
	// Without the lock: an owner that dies while it sends must not hold up what
	// follows from that.
	f, err := os.CreateTemp(n.copyDir(id), newJournal)
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, err = io.Copy(&roomy{f: f, dir: n.copyDir(id), room: n.Room}, body)
	arrived := n.wall()
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return fmt.Errorf("writing the copy: %w", err)
	}
	var first *begin
	var last *end
	if err := readJournal(tmp, func(r record) error {
		if last != nil {
			return errors.New("something follows its end")
		}
		if first == nil && r.Begin == nil {
			return errors.New("it has no beginning")
		}
		if r.Begin != nil {
			first = r.Begin
		}
		if r.End != nil {
			last = r.End
		}
		return nil
	}); err != nil {
		return fmt.Errorf("the copy arrived damaged: %w", err)
	}
	if last == nil {
		return errors.New("the copy is not complete")
	}
	l := n.copyLock(id)
	l.Lock()
	defer l.Unlock()
	if err := n.redo(id); err != nil {
		return err
	}
	if first.Base != n.copyMeta(id).ID {
		return errStale
	}
	if err := writeJSON(n.copyDir(id, "meta.next"), copyMeta{ID: last.ID, At: arrived.Add(-last.Age).UTC()}); err != nil {
		return err
	}
	// It may have taken the service over while this arrived.
	n.mu.Lock()
	err = n.refuses(from, id, epoch)
	if err == nil {
		err = os.Rename(tmp, n.copyDir(id, "journal"))
	}
	n.mu.Unlock()
	if err != nil {
		return err
	}
	if err := syncDir(n.copyDir(id)); err != nil {
		return err
	}
	return n.redo(id)
}

// roomy is a journal that does not fill the disk: other services live on it.
type roomy struct {
	f        *os.File
	dir      string
	room     func(dir string) (free, total int64, err error)
	all, due int64
}

// Write leaves a twentieth of the disk free, also once what has arrived is
// carried out, which can take the same again.
func (r *roomy) Write(b []byte) (int, error) {
	if r.all >= r.due {
		free, total, err := r.room(r.dir)
		if err != nil {
			return 0, err
		}
		if free-r.all-16<<20 < total/20 {
			return 0, fmt.Errorf("its disk has not enough space: %d MB of %d are free", free>>20, total>>20)
		}
		r.due = r.all + 16<<20
	}
	n, err := r.f.Write(b)
	r.all += int64(n)
	return n, err
}

func diskRoom(dir string) (free, total int64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), int64(st.Blocks) * int64(st.Bsize), nil
}

func readJournal(path string, f func(record) error) error {
	j, err := os.Open(path)
	if err != nil {
		return err
	}
	defer j.Close()
	dec := gob.NewDecoder(bufio.NewReaderSize(j, 1<<20))
	for {
		var r record
		if err := dec.Decode(&r); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if err := f(r); err != nil {
			return err
		}
	}
}

// redo carries out a journal that is complete. The caller has the copy's lock.
func (n *Node) redo(id string) error {
	journal := n.copyDir(id, "journal")
	if _, err := os.Stat(journal); err != nil {
		return nil
	}
	dir := n.copyDir(id, "data")
	fresh := false
	err := readJournal(journal, func(r record) error {
		if r.Begin != nil {
			fresh = r.Begin.Base == ""
			if fresh {
				if err := os.RemoveAll(dir); err != nil {
					return err
				}
			}
			return os.MkdirAll(dir, 0o700)
		}
		return apply(dir, r)
	})
	if err != nil {
		return fmt.Errorf("changing the copy: %w", err)
	}
	if err := syncFS(n.copyDir(id)); err != nil {
		return err
	}
	if err := os.Rename(n.copyDir(id, "meta.next"), n.copyDir(id, "meta")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := syncDir(n.copyDir(id)); err != nil {
		return err
	}
	return os.Remove(journal)
}

func syncFS(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return syncfs(int(d.Fd()))
}

// inside keeps a path within dir, also when a link in it leads elsewhere: the
// service chooses the names.
func inside(dir, path string) (string, error) {
	if path == "." {
		return dir, nil
	}
	if !filepath.IsLocal(path) {
		return "", fmt.Errorf("invalid path %q", path)
	}
	at := dir
	parts := strings.Split(path, "/")
	for _, p := range parts[:len(parts)-1] {
		at = filepath.Join(at, p)
		if st, err := os.Lstat(at); err != nil {
			return "", err
		} else if !st.IsDir() {
			return "", fmt.Errorf("%q leads through something that is not a directory: %w", path, fs.ErrNotExist)
		}
	}
	return filepath.Join(dir, path), nil
}

func apply(dir string, r record) error {
	switch {
	case r.Drop != "":
		p, err := inside(dir, r.Drop)
		if errors.Is(err, fs.ErrNotExist) {
			return nil // went with its directory
		}
		if err != nil {
			return err
		}
		return os.RemoveAll(p)
	case r.Block != nil:
		p, err := inside(dir, r.Block.Path)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		_, err = f.WriteAt(r.Block.Data, r.Block.At)
		return errors.Join(err, f.Close())
	case r.Put != nil:
		return put(dir, *r.Put)
	}
	return nil
}

func put(dir string, e entry) error {
	p, err := inside(dir, e.Path)
	if err != nil {
		return err
	}
	if st, err := os.Lstat(p); err == nil && uint32(st.Sys().(*syscall.Stat_t).Mode)&unix.S_IFMT != e.Mode&unix.S_IFMT {
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	switch {
	case e.dir():
		if err := os.Mkdir(p, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	case e.Link != "":
		_ = os.Remove(p)
		if err := os.Symlink(e.Link, p); err != nil {
			return err
		}
		return os.Lchown(p, int(e.UID), int(e.GID))
	default:
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return err
		}
		if err := errors.Join(f.Truncate(e.Size), f.Close()); err != nil {
			return err
		}
	}
	if err := os.Lchown(p, int(e.UID), int(e.GID)); err != nil {
		return err
	}
	return unix.Chmod(p, e.Mode&0o7777)
}

// indexOf reads the copy of a service that is here, for an owner that does not
// know what it has.
func (n *Node) indexOf(from, id string, epoch int64) (index, error) {
	if err := n.mayReceive(from, id, epoch); err != nil {
		return index{}, err
	}
	l := n.copyLock(id)
	l.Lock()
	defer l.Unlock()
	if err := n.redo(id); err != nil {
		return index{}, err
	}
	out := index{ID: n.copyMeta(id).ID}
	if out.ID == "" {
		return out, nil
	}
	err := walk(n.copyDir(id, "data"), func(root *os.Root, e entry) error {
		if e.file() {
			got, err := sums(root, e.Path, blocks{}, func(int, []byte, blockSum) error { return nil })
			if err != nil {
				return err
			}
			e.Sums = got.sums
			// Its time is that of the copying.
			e.Time = 0
		}
		out.Entries = append(out.Entries, e)
		return nil
	})
	return out, err
}

// useCopy makes the copy the data of the service. Data that an earlier turn of
// the service left on this machine is put aside.
func (n *Node) useCopy(id string) error {
	l := n.copyLock(id)
	l.Lock()
	defer l.Unlock()
	if err := n.redo(id); err != nil {
		return err
	}
	from, to := n.copyDir(id, "data"), n.dataDir(id)
	if _, err := os.Lstat(from); errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Lstat(to); err == nil {
			return nil // done before
		}
		return errors.New("there is none")
	}
	if _, err := os.Lstat(to); err == nil {
		if err := os.RemoveAll(to + ".replaced"); err != nil {
			return err
		}
		if err := os.Rename(to, to+".replaced"); err != nil {
			return err
		}
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	if err := syncDir(n.dirs.State); err != nil {
		return err
	}
	return os.RemoveAll(n.copyDir(id))
}

// dropCopies deletes copies this machine is not to have any more. n.mu is held.
func (n *Node) dropCopies() {
	dirs, _ := filepath.Glob(filepath.Join(n.dirs.State, unitPrefix+"*.copy"))
	for _, d := range dirs {
		id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(d), unitPrefix), ".copy")
		s, _, ok := n.service(id)
		if (ok && s.Standby == n.cfg.Me && s.Data) || slices.Contains(n.cfg.Copies, id) {
			continue
		}
		if err := os.RemoveAll(d); err != nil {
			n.log.Error("deleting a copy", "service", id, "err", err)
		}
	}
}

// -------------------------------------------------------------------- owner

// sender copies the data of one service to its standby.
type sender struct {
	n    *Node
	id   string
	next time.Duration
	// there is what the standby has, nil when that is not known; base is the
	// name of it.
	there map[string]entry
	base  string
	// read is what was read last: a file that looks the same has the same
	// content.
	read map[string]seenFile
	// hot is the biggest file that the last scan had to read, and hotSize the size of all.
	hot     string
	hotSize int64
	// paused is how long the service was held the last time.
	paused time.Duration
	// busy is how many copies in a row took too long, failed how many did not
	// get there for another reason, in failedIn.
	busy, failed int
	failedIn     int64
	// whole: the last copy had to read or send all of it, which says nothing
	// about how long the next one takes.
	whole bool
}

// nextCopy is how long after the beginning of a copy the next one begins:
// three times in what may be lost, but not all the time, and with the service
// still for a fiftieth of it. All of that ends where the copy would get older
// than what may be lost, or a slow disk would make it useless for a failover.
func nextCopy(loss, took, paused time.Duration, whole bool) time.Duration {
	if whole {
		return max(copyEvery, loss/3, took+copyEvery)
	}
	wait := max(copyEvery, loss/3, 4*took, min(50*paused, loss*2/3))
	// The next one may take twice as long, but half of the time is free.
	return min(wait, max(copyEvery, 2*took, loss-2*took))
}

// errTooBusy: the service would have to stand still for too long.
var errTooBusy = errors.New("too much of its data is in files that change all the time")

func (c *sender) tooBusy(took time.Duration) error {
	return fmt.Errorf("%w: %d MB, the biggest is %s. Every copy would hold the service still for about %s, and %s are allowed", errTooBusy, c.hotSize>>20, c.hot, took.Round(100*time.Millisecond), pauseMost)
}

type seenFile struct {
	size, mtime, ctime int64
	ino                uint64
	blocks
	racy bool
}

// transfer is a copy under way.
type transfer struct {
	epoch int64
	end   context.CancelCauseFunc
}

// endCopies gives up what nobody waits for any more: the other server would
// refuse it at the end, or is silent. The next copy could not begin meanwhile.
// n.mu is held.
func (n *Node) endCopies() {
	for id, t := range n.copying {
		s, _, ok := n.service(id)
		switch {
		case !ok || s.Epoch != t.epoch || s.Owner != n.cfg.Me:
			t.end(errors.New("Galactus has changed something meanwhile"))
		case n.clock()-n.seen[s.Standby] > n.tm.Lease:
			t.end(errors.New("the other server stopped answering"))
		}
	}
}

// Copy sends what is due. It returns when that has arrived.
func (n *Node) Copy(ctx context.Context) { n.startCopies(ctx).Wait() }

// startCopies sends what is due, each service by itself: a big one takes
// minutes, and the others must not get old meanwhile.
func (n *Node) startCopies(ctx context.Context) *sync.WaitGroup {
	n.mu.Lock()
	cfg := n.cfg
	n.endCopies()
	type job struct {
		*sender
		ctx context.Context
	}
	var due []job
	for _, s := range cfg.Services {
		k := n.now[s.ID]
		// Two senders of one service would hold and release it in each other's
		// copy.
		if s.Owner != cfg.Me || !s.Data || k.stopped || n.takenLocked(s) != nil || n.copying[s.ID].end != nil {
			continue
		}
		snd := n.senders[s.ID]
		if snd == nil {
			snd = &sender{n: n, id: s.ID}
			n.senders[s.ID] = snd
		}
		if n.clock() >= snd.next {
			ctx, end := context.WithCancelCause(ctx)
			n.copying[s.ID] = transfer{s.Epoch, end}
			due = append(due, job{snd, ctx})
		}
	}
	n.mu.Unlock()
	var wg sync.WaitGroup
	for _, snd := range due {
		wg.Go(func() {
			snd.copy(snd.ctx)
			n.mu.Lock()
			n.copying[snd.id].end(nil)
			delete(n.copying, snd.id)
			n.mu.Unlock()
		})
	}
	return &wg
}

func (c *sender) copy(ctx context.Context) {
	n := c.n
	n.mu.Lock()
	s, _, ok := n.service(c.id)
	to, found := n.machine(s.Standby)
	n.mu.Unlock()
	if !ok || !found {
		return
	}
	began := n.clock()
	c.paused = 0
	at, err := c.once(ctx, s, to)
	n.mu.Lock()
	defer n.mu.Unlock()
	if cur, k, ok := n.service(c.id); ok && cur.Epoch == s.Epoch {
		k.copyError = ""
		if err != nil {
			k.copyError = err.Error()
		} else {
			k.copyAt = at.UTC()
		}
	}
	c.next = began + nextCopy(time.Duration(s.LossSeconds)*time.Second, n.clock()-began, c.paused, c.whole && err == nil)
	if errors.Is(err, errTooBusy) {
		c.next = n.clock() + min(tooBusyMin<<min(c.busy, 10), tooBusyMax)
		c.busy++
	} else if err == nil {
		c.busy = 0
	}
	// What fails after a second is tried again soon. What reads and sends for
	// minutes before that is a load, and comes back less and less often, but
	// soon enough once the cause is gone.
	if err == nil || errors.Is(err, errTooBusy) || c.failedIn != s.Epoch {
		c.failed, c.failedIn = 0, s.Epoch
	}
	if err != nil && !errors.Is(err, errTooBusy) {
		c.failed++
		took := n.clock() - began
		c.next = max(c.next, n.clock()+min(took<<min(c.failed, 10), max(took, failedMost)))
	}
}

var errEnded = errors.New("the other server ended it")

func (c *sender) once(ctx context.Context, s Service, to Machine) (at time.Time, err error) {
	defer func() {
		if err != nil {
			c.there = nil // ask what arrived
		}
	}()
	if c.there == nil {
		var ix index
		if err := c.n.peers.Call(ctx, to, "index", ballot{Ref{s.ID, s.Epoch}, s.Owner}, &ix); err != nil {
			return at, fmt.Errorf("%s: %w", to.Name, err)
		}
		c.base, c.there = ix.ID, map[string]entry{}
		for _, e := range ix.Entries {
			c.there[e.Path] = e
		}
	}
	id := randomID()
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		var w error
		at, w = c.write(ctx, pw, id)
		pw.CloseWithError(w)
		done <- w
	}()
	err = c.n.peers.Send(ctx, to, s.Owner, s.ID, s.Epoch, pr)
	pr.CloseWithError(errEnded)
	werr := <-done
	if err == nil {
		err = werr
	} else if werr != nil && !errors.Is(werr, errEnded) {
		err = werr
	} else {
		err = fmt.Errorf("%s: %w", to.Name, err)
	}
	if err == nil {
		c.base = id
	}
	return at, err
}

// write puts a journal together that brings the standby from what it has to
// what is here now.
func (c *sender) write(ctx context.Context, w io.Writer, id string) (time.Time, error) {
	dir := c.n.dataDir(c.id)
	enc := gob.NewEncoder(w)
	if err := enc.Encode(record{Begin: &begin{Base: c.base}}); err != nil {
		return time.Time{}, err
	}
	c.whole = c.base == "" || len(c.read) == 0
	at, wall := c.n.clock(), c.n.wall()
	changed := false
	for try := 1; ; try++ {
		start := time.Now()
		more, err := c.scan(ctx, dir, false, func(r record) error { return enc.Encode(r) })
		if err != nil {
			return time.Time{}, err
		}
		changed = changed || more
		took := time.Since(start)
		if !changed || took <= c.n.pause || !c.n.host.Active(c.id) {
			break
		}
		// While it is held the same is done again, so it has to be quick. The
		// first time all is read and sent; what is left then shows in the next.
		if try == 4 {
			return time.Time{}, c.tooBusy(took)
		}
	}
	if changed && c.n.host.Active(c.id) {
		// What is written while it stands still goes out afterwards.
		spool, err := os.CreateTemp(c.n.dirs.Agent, "copy-*")
		if err != nil {
			return time.Time{}, err
		}
		defer os.Remove(spool.Name())
		defer spool.Close()
		buf := bufio.NewWriterSize(spool, 1<<20)
		type step struct {
			record
			size int // of the block's data
		}
		var steps []step
		if at, wall, err = c.frozen(ctx, dir, func(r record) error {
			size := 0
			if r.Block != nil {
				size = len(r.Block.Data)
				if _, err := buf.Write(r.Block.Data); err != nil {
					return err
				}
				r.Block.Data = nil // read back below
			}
			steps = append(steps, step{r, size})
			return nil
		}); err != nil {
			return time.Time{}, err
		}
		if err := buf.Flush(); err != nil {
			return time.Time{}, err
		}
		if _, err := spool.Seek(0, io.SeekStart); err != nil {
			return time.Time{}, err
		}
		in := bufio.NewReaderSize(spool, 1<<20)
		for _, r := range steps {
			if r.Block != nil {
				r.Block.Data = make([]byte, r.size)
				if _, err := io.ReadFull(in, r.Block.Data); err != nil {
					return time.Time{}, err
				}
			}
			if err := enc.Encode(r.record); err != nil {
				return time.Time{}, err
			}
		}
	} else if changed {
		// It does not run, so nothing writes: a second look sees the end.
		at, wall = c.n.clock(), c.n.wall()
		if _, err := c.scan(ctx, dir, true, func(r record) error { return enc.Encode(r) }); err != nil {
			return time.Time{}, err
		}
	}
	return wall, enc.Encode(record{End: &end{ID: id, Age: c.n.clock() - at}})
}

// frozen scans while the service stands still.
func (c *sender) frozen(ctx context.Context, dir string, emit func(record) error) (at time.Duration, wall time.Time, err error) {
	ctx, cancel := context.WithTimeout(ctx, freezeMost)
	defer cancel()
	// Whatever happens to the reading, it goes on after that time.
	guard := time.AfterFunc(freezeMost+time.Second, func() { _ = c.n.host.Thaw(c.id) })
	defer guard.Stop()
	defer func() {
		if terr := c.n.host.Thaw(c.id); terr != nil && err == nil {
			err = terr
		}
	}()
	if err := c.n.host.Freeze(c.id); err != nil {
		return 0, wall, fmt.Errorf("holding the service for a moment: %w", err)
	}
	at, wall = c.n.clock(), c.n.wall()
	start := time.Now()
	_, err = c.scan(ctx, dir, true, emit)
	c.paused = time.Since(start)
	if errors.Is(err, context.DeadlineExceeded) || err == nil && ctx.Err() != nil {
		err = c.tooBusy(c.paused)
	}
	return at, wall, err
}

// scan emits what differs from what the standby has, and notes it as there.
// last: nothing changes meanwhile, so what is gone can be dropped.
func (c *sender) scan(ctx context.Context, dir string, last bool, emit func(record) error) (changed bool, err error) {
	if c.read == nil {
		c.read = map[string]seenFile{}
	}
	found := map[string]bool{}
	started := time.Now()
	c.hot, c.hotSize = "", 0
	most := int64(-1)
	tell := func(r record) error {
		changed = true
		return emit(r)
	}
	err = walk(dir, func(root *os.Root, e entry) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		found[e.Path] = true
		has, ok := c.there[e.Path]
		if !e.file() {
			if ok && has.sameMeta(e) {
				return nil
			}
			c.there[e.Path] = e
			return tell(record{Put: &e})
		}
		st, err := root.Lstat(e.Path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		sys := st.Sys().(*syscall.Stat_t)
		f := seenFile{size: st.Size(), mtime: st.ModTime().UnixNano(), ctime: changedAt(sys), ino: sys.Ino}
		r, known := c.read[e.Path]
		if known && ok && !r.racy && r.size == f.size && r.mtime == f.mtime && r.ctime == f.ctime && r.ino == f.ino && slices.Equal(has.Sums, r.sums) && has.metaOfFile(e) {
			return nil
		}
		c.hotSize += f.size
		if f.size > most {
			c.hot, most = e.Path, f.size
		}
		if !ok || !has.file() {
			has = entry{}
		}
		// The file comes before its blocks, with the size it has now.
		began := false
		start := func() error {
			if began {
				return nil
			}
			began = true
			head := e
			return tell(record{Put: &head})
		}
		if !ok || !has.metaOfFile(e) {
			if err := start(); err != nil {
				return err
			}
		}
		at := int64(0)
		got, err := sums(root, e.Path, r.blocks, func(i int, b []byte, sum blockSum) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			at += int64(len(b))
			if i < len(has.Sums) && has.Sums[i] == sum {
				return nil
			}
			if i >= len(has.Sums) && int64(i)*copyBlock >= has.Size && at <= e.Size && zero(b) {
				return nil // a hole
			}
			if err := start(); err != nil {
				return err
			}
			return tell(record{Block: &block{Path: e.Path, At: int64(i) * copyBlock, Data: bytes.Clone(b)}})
		})
		if errors.Is(err, fs.ErrNotExist) {
			return nil // the next look drops it
		} else if err != nil {
			return err
		}
		// It grew or shrank while it was read: the next look sees it again.
		moved := at != e.Size
		e.Sums = got.sums
		if moved {
			// What the standby has now is as long as the longer of both.
			e.Time, e.Size = -1, max(at, e.Size)
		}
		c.there[e.Path] = e
		f.blocks = got
		f.racy = moved || started.Sub(st.ModTime()) < racy || started.Sub(time.Unix(0, f.ctime)) < racy
		c.read[e.Path] = f
		if moved {
			changed = true
		}
		return nil
	})
	if err != nil {
		return changed, err
	}
	for p := range c.read {
		if !found[p] {
			delete(c.read, p)
		}
	}
	var gone []string
	for p := range maps.Keys(c.there) {
		if !found[p] {
			gone = append(gone, p)
		}
	}
	if len(gone) > 0 && !last {
		return true, nil
	}
	slices.Sort(gone)
	for _, p := range gone {
		delete(c.there, p)
		if err := tell(record{Drop: p}); err != nil {
			return changed, err
		}
	}
	return changed, nil
}

// metaOfFile compares all but the content and its time, which the standby does
// not keep.
func (e entry) metaOfFile(o entry) bool {
	return e.Mode == o.Mode && e.UID == o.UID && e.GID == o.GID && e.Size == o.Size && e.Time != -1
}

func zero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}
	return true
}

// sums reads a file block by block. What is as in was, when it was read before,
// is not summed up again.
func sums(root *os.Root, path string, was blocks, f func(i int, b []byte, sum blockSum) error) (blocks, error) {
	in, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return blocks{}, err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return blocks{}, err
	}
	const most = 64 // blocks at a time
	buf := make([]byte, min(st.Size()/copyBlock+1, most)*copyBlock)
	quick := make([]uint64, len(buf)/copyBlock)
	var out blocks
	for {
		k, err := readQuick(in, int64(len(out.sums))*copyBlock, buf, quick)
		if err != nil {
			return blocks{}, err
		}
		for at := 0; at < k; at += copyBlock {
			b, q, i := buf[at:min(at+copyBlock, k)], quick[at/copyBlock], len(out.sums)
			var sum blockSum
			if i < len(was.sums) && was.quick[i] == q {
				sum = was.sums[i]
			} else {
				sum = sumOf(b)
			}
			if err := f(i, b, sum); err != nil {
				return blocks{}, err
			}
			out.quick, out.sums = append(out.quick, q), append(out.sums, sum)
		}
		if k < len(buf) {
			return out, nil
		}
	}
}

// readQuick fills buf from a file at off, a part per processor, and sums up its
// blocks. Less than len(buf) is the end of the file.
func readQuick(in *os.File, off int64, buf []byte, quick []uint64) (int, error) {
	part := max((len(quick)+3)/4, 8) * copyBlock
	type result struct {
		n   int
		err error
	}
	results := make([]result, (len(buf)+part-1)/part)
	read := func(i int) {
		b := buf[i*part : min((i+1)*part, len(buf))]
		n, err := in.ReadAt(b, off+int64(i*part))
		if errors.Is(err, io.EOF) {
			err = nil
		}
		for at := 0; at < n; at += copyBlock {
			quick[(i*part+at)/copyBlock] = maphash.Bytes(quickSeed, b[at:min(at+copyBlock, n)])
		}
		results[i] = result{n, err}
	}
	var wg sync.WaitGroup
	for i := 1; i < len(results); i++ {
		wg.Go(func() { read(i) })
	}
	read(0)
	wg.Wait()
	all := 0
	for i, r := range results {
		if r.err != nil {
			return 0, r.err
		}
		all += r.n
		if all < min((i+1)*part, len(buf)) {
			break // it got shorter while it was read
		}
	}
	return all, nil
}

// walk visits what is in dir, a directory before what is in it, and dir itself
// as ".". Sockets, pipes and devices are nothing that could be copied. f opens
// what it is told of through root: the service can replace a directory by a link
// at any time, and this program may read everything.
func walk(dir string, f func(root *os.Root, e entry) error) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return visit(root, ".", f)
}

// visit is walk from p on. It is not fs.WalkDir, which refuses names that are
// not UTF-8.
func visit(root *os.Root, p string, f func(root *os.Root, e entry) error) error {
	gone := func(err error) bool { return errors.Is(err, fs.ErrNotExist) && p != "." }
	st, err := root.Lstat(p)
	if gone(err) {
		return nil
	} else if err != nil {
		return err
	}
	sys := st.Sys().(*syscall.Stat_t)
	e := entry{Path: p, Mode: uint32(sys.Mode), UID: sys.Uid, GID: sys.Gid}
	switch e.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		e.Size = st.Size()
	case unix.S_IFLNK:
		if e.Link, err = root.Readlink(p); err != nil {
			return nil
		}
	case unix.S_IFDIR:
	default:
		return nil
	}
	if err := f(root, e); err != nil || !e.dir() {
		return err
	}
	d, err := root.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_DIRECTORY, 0)
	if gone(err) || errors.Is(err, syscall.ENOTDIR) {
		return nil // removed or replaced meanwhile
	} else if err != nil {
		return err
	}
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil && !gone(err) {
		return err
	}
	slices.Sort(names)
	for _, n := range names {
		if err := visit(root, filepath.Join(p, n), f); err != nil {
			return err
		}
	}
	return nil
}
