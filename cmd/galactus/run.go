package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const runUsage = `usage: galactus run [NEEDS] [FLAGS] -- CMD [ARGS...]

Syncs your working tree (including uncommitted changes) to one of the user's
machines and runs CMD there, in the project's Nix devShell when the project
has a flake.nix. CMD is executed directly, without a shell; to use pipes or
&& on the remote side, run: galactus run -- sh -c 'make && make test'.

stdout and stderr stream back to your stdout and stderr byte for byte, piped
stdin is forwarded, SIGINT/SIGTERM cancel the remote job, and galactus exits
with CMD's exit code. Progress lines go to stderr ("galactus: running on
X"); -q hides them.

Files CMD writes stay in the workspace on that machine, so the next run
there finds build outputs and caches. They are not copied back. To get one:
  galactus fetch build/app             a file or a directory
  galactus run -q -- cat build/app > app
The machine is chosen per run. To build and then use the result in a second
run, pin both to one machine with --on, or do both in one sh -c.

WHICH MACHINE
Without needs the job goes where it gets done fastest right now, on any
system: among the platforms flake.nix lists, the machine with the most idle
computing power (SPEED in galactus nodes). The one that already has your
working tree is preferred until another is clearly faster. A job counts as
using every core it can get: for work that keeps one core busy (a linker, a
small script) say --cores 1, which picks the machine with the fastest core.
So give --os, --arch or --on only when the command depends on
it, not because your own shell is Linux. When a much faster machine is free
outside the limits you gave, galactus says so once.

WAITING FOR A MACHINE
If no machine can ever satisfy the needs, galactus prints which need
excluded which machine and exits 75. If machines fit but are busy, paused
or offline, the job waits in the queue; galactus says on stderr which
machines it waits for and why, and again when that changes. If all
that fit your --os, --arch or --on are offline or paused for ten minutes
while other machines are up, galactus gives up with exit 75 and names those:
run the job there if it does not depend on the choice. --queue-timeout sets
another bound (exit 75 when it passes). A machine that is off is no reason
to ask the user; do what does not need it and try again later.

A LOST MACHINE, OR TOO LITTLE MEMORY
A machine that drops off the network keeps the job alive for a minute and
the job carries on when it is back in that time; nothing is lost. If it
stays away (switched off, crashed), the job is run again from the start, up
to two more times, on whichever machine fits then, and galactus says so on
stderr. Output of the interrupted run has already been printed. A command
killed at its memory limit runs again the same way with twice the memory
reserved, if a machine that is online may give it that; use --memory to
reserve enough from the start. So does one that was ended because the machine
itself was running out of memory. A job with
-t, --detach or piped input is not run again, and neither is one started
with --no-rerun: use that for commands that must not happen twice.

DETACHED JOBS
With --detach (servers, long jobs) galactus prints the job ID on stdout once
the command started and returns; the job keeps running after you return and
after the session ends. A session may have 32 run, matrix cells, fetch or
exec streams open at once (exit 12 beyond that). See "galactus logs"
and "galactus cancel".

TERMINAL
-t gives CMD a pseudo terminal, for programs that refuse to run without one.
You do not need a terminal yourself: without one, CMD gets a terminal of the
default size and your stdin. With one, it is put in raw mode and its size
follows yours. stdout and stderr arrive merged on stdout.

Examples:
  galactus run -- go test ./...
  galactus run --os darwin --arch arm64 -- swift build
  galactus run --gpu --gpu-api cuda --min-vram 16G -- python train.py
  galactus run --queue-timeout 2m --os windows -- go test ./...
  galactus run -C frontend -e CI=1 -- npm test
  printf 'input' | galactus run -- ./parse --stdin
  JOB=$(galactus run --detach -- npm run dev)
`

// runOpts are the flags shared by run and matrix.
type runOpts struct {
	req          wire.RunRequest
	gpuAPIs      []string
	cpuFlags     []string
	env          []string
	timeout      time.Duration
	queueTimeout time.Duration
	noNix        bool
	subdir       string
	quiet        bool
}

func (o *runOpts) register(fs *flagSet, matrix bool) {
	n := &o.req.Needs
	if !matrix {
		fs.StringVar(&n.Node, "on", "", "run on this machine: `NODE` name or ID from galactus nodes")
		fs.StringVar(&n.OS, "os", "", "operating system `OS`: linux, darwin or windows")
		fs.BoolVar(&o.req.Detach, "detach", false, "start, print the job ID and return; the job keeps running")
		fs.BoolVar(&o.req.TTY, "t", false, "give CMD a pseudo terminal (works without a local terminal)")
	}
	if !matrix {
		fs.StringVar(&n.Arch, "arch", "", "CPU architecture `ARCH`: amd64 or arm64")
	}
	fs.BoolVar(&n.GPU, "gpu", false, "needs a GPU (implied by the other --gpu*/--min-vram needs)")
	fs.StringVar(&n.GPUVendor, "gpu-vendor", "", "GPU `VENDOR`: nvidia, amd, intel or apple")
	fs.Var(listFlag{&o.gpuAPIs}, "gpu-api", "`APIS` the GPU must support, comma separated: vulkan, cuda, opencl, opengl, metal, directx")
	fs.Var(sizeFlag{&n.MinVRAM}, "min-vram", "minimum GPU memory `SIZE`, e.g. 8G")
	fs.BoolVar(&n.Display, "display", false, "needs a display (GUI programs and tests): one of its own on Linux, see galactus screen")
	fs.BoolVar(&n.RealDisplay, "real-display", false, "needs the machine's own display, which its owner must have allowed")
	fs.BoolVar(&n.KVM, "kvm", false, "needs /dev/kvm (virtual machines, emulators)")
	fs.Var(listFlag{&o.cpuFlags}, "cpu-flag", "CPU instruction set `FLAGS`, repeatable or comma separated, e.g. avx512f")
	fs.Float64Var(&n.Cores, "cores", 0, "`N` CPU cores to reserve (default: whatever is free)")
	fs.Var(sizeFlag{&n.MemoryBytes}, "memory", "`SIZE` of memory to reserve, e.g. 16G (default: whatever is free)")
	fs.DurationVar(&o.timeout, "timeout", 0, "kill the command after this long, e.g. 30m")
	fs.DurationVar(&o.queueTimeout, "queue-timeout", 0, "give up with exit 75 if no machine is free after this long, e.g. 5m (default: wait)")
	fs.BoolVar(&o.req.NoRerun, "no-rerun", false, "do not run CMD again from the start when its machine is lost mid-run or it runs out of memory")
	fs.BoolVar(&o.req.Tests, "tests", false, "CMD runs tests although its name does not say so: remember its result (see galactus tests)")
	fs.BoolVar(&o.noNix, "no-nix", false, "do not enter the project's Nix devShell")
	fs.StringVar(&o.subdir, "C", "", "run in `DIR` (relative to the current directory)")
	fs.Var(repeatFlag{&o.env}, "e", "set `KEY=VALUE` in the environment of CMD, repeatable")
	fs.BoolVar(&o.quiet, "q", false, "no progress lines on stderr")
}

// finish validates the flags and completes the request. ok is false when
// code should be returned.
func (o *runOpts) finish(a *app, fs *flagSet, argv []string) (code int, ok bool) {
	req, n := &o.req, &o.req.Needs
	if len(argv) == 0 {
		return fs.usageErr("no command given: %s [FLAGS] -- CMD [ARGS...]", fs.Name()), false
	}
	req.Argv = argv
	n.GPUAPIs = o.gpuAPIs
	n.CPUFlags = o.cpuFlags
	if len(o.gpuAPIs) > 0 || n.MinVRAM > 0 || n.GPUVendor != "" {
		n.GPU = true
	}
	if n.Cores < 0 {
		return fs.usageErr("--cores must be positive"), false
	}
	if o.timeout < 0 || o.queueTimeout < 0 {
		return fs.usageErr("--timeout and --queue-timeout must be positive"), false
	}
	if o.timeout > 0 {
		req.TimeoutSec = int(max(o.timeout.Round(time.Second), time.Second) / time.Second)
	}
	if o.queueTimeout > 0 {
		req.QueueTimeoutMS = max(o.queueTimeout.Milliseconds(), 1)
	}
	if req.TTY && req.Detach {
		return fs.usageErr("-t and --detach exclude each other: a detached job has nobody at its terminal"), false
	}
	if o.noNix {
		req.Toolchain = proto.ToolchainNone
	}
	for _, kv := range o.env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return fs.usageErr("-e wants KEY=VALUE, got %q", kv), false
		}
		if req.Env == nil {
			req.Env = map[string]string{}
		}
		req.Env[k] = v
	}
	cwd, err := a.getwd()
	if err != nil {
		return a.fail(fmt.Errorf("cannot determine the current directory: %v", err)), false
	}
	target := cwd
	if o.subdir != "" {
		if filepath.IsAbs(o.subdir) {
			target = filepath.Clean(o.subdir)
		} else {
			target = filepath.Join(cwd, o.subdir)
		}
	}
	req.Cwd = target
	req.GitRel = gitRelative(target)
	if req.Toolchain != proto.ToolchainNone {
		req.Unprepared = projectPlatforms(target).unprepared()
	}
	return 0, true
}

func (a *app) cmdRun(args []string) int {
	fs := a.flags("run", runUsage)
	var o runOpts
	o.register(fs, false)
	argv, code, done := fs.parse(args, false)
	if done {
		return code
	}
	if code, ok := o.finish(a, fs, argv); !ok {
		return code
	}
	c, err := a.client()
	if err != nil {
		return a.fail(err)
	}
	r := &runner{a: a, stdout: a.stdout, stderr: a.stderr, errlog: a.stderr, detach: o.req.Detach, quiet: o.quiet}
	if a.forwardStdin && !o.req.Detach {
		r.stdin = a.stdin
	}
	if o.req.TTY {
		r.tty = a.tty
		if a.tty != nil {
			// A terminal is not "piped input", but with -t it is the
			// command's keyboard.
			r.stdin = a.stdin
			if cols, rows, err := a.tty.Size(); err == nil {
				o.req.Cols, o.req.Rows = cols, rows
			}
		}
	}
	sigs, stop := a.signals()
	defer stop()
	r.sigs = sigs
	return r.run(c, o.req)
}

// gitRoot returns the enclosing git working tree of dir, or "".
func gitRoot(dir string) string {
	for d := dir; ; {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		d = parent
	}
}

// gitRelative returns dir relative to the enclosing git working tree, in
// slash form, or "" when dir is not inside one.
func gitRelative(dir string) string {
	root := gitRoot(dir)
	if root == "" {
		return ""
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." {
		return ""
	}
	return filepath.ToSlash(rel)
}

type frame struct {
	typ byte
	p   []byte
}

// How one run ended, for callers that report on several (matrix).
const (
	endExit       = "exit"        // the command ran; code is its exit code
	endNoCapacity = "no_capacity" // no machine could take it
	endFailed     = "failed"      // galactus or the machine failed
	endCanceled   = "canceled"
)

// runner drives one run stream: it prints what arrives, forwards stdin and
// signals, and ends with the exit code of the remote command.
type runner struct {
	a *app
	// stdout and stderr receive the command's output, errlog galactus' own
	// lines. They differ from the app's when output is labelled.
	stdout, stderr, errlog io.Writer
	stdin                  io.Reader // nil: the command reads EOF
	sigs                   <-chan os.Signal
	tty                    terminal // local terminal to put in raw mode, with -t
	detach                 bool
	quiet                  bool
	jobSeen                bool // the first job frame has arrived

	conn net.Conn
	wmu  sync.Mutex
	job  wire.JobInfo
	node string
	// tree is the content the tests were asked for on, "" for other commands,
	// cwd a directory in it, treeFor the job it was confirmed for.
	tree, cwd, treeFor string
	end                string
	raw                bool
}

func (r *runner) send(typ byte, p []byte) error {
	r.wmu.Lock()
	defer r.wmu.Unlock()
	return wire.WriteFrame(r.conn, typ, p)
}

func (r *runner) say(format string, args ...any) {
	nl := "\n"
	if r.raw {
		nl = "\r\n"
	}
	fmt.Fprintf(r.errlog, "galactus: "+format+nl, args...)
}

func (r *runner) progress(format string, args ...any) {
	if !r.quiet {
		r.say(format, args...)
	}
}

func (r *runner) fail(err error) int {
	r.end = endFailed
	r.say("%v", err)
	return exitCode(err)
}

// run starts the job and follows it to its end.
func (r *runner) run(c *client, req wire.RunRequest) int {
	if _, ok := core.TestCommand(req.Argv, ""); ok || req.Tests {
		req.Tree = treeName(req.Cwd)
		r.tree, r.cwd = req.Tree, req.Cwd
	}
	conn, br, err := c.startRun(wire.PathRun, req)
	if err != nil {
		return r.fail(err)
	}
	defer conn.Close()
	r.conn = conn
	return r.loop(br)
}

func (r *runner) loop(br io.Reader) int {
	frames := make(chan frame, 16)
	var readErr error
	go func() {
		defer close(frames)
		for {
			typ, p, err := wire.ReadFrame(br)
			if err != nil {
				readErr = err
				return
			}
			frames <- frame{typ, p}
		}
	}()

	var restore func()
	defer func() {
		if restore != nil {
			restore()
		}
	}()
	// leaveRaw gives the terminal back before the final lines are printed.
	leaveRaw := func() {
		if restore != nil {
			restore()
			restore = nil
			r.raw = false
		}
	}
	var canceledBy os.Signal
	var grace <-chan time.Time

	for {
		select {
		case f, ok := <-frames:
			if !ok {
				leaveRaw()
				if canceledBy != nil {
					r.end = endCanceled
					return signalCode(canceledBy)
				}
				r.end = endFailed
				r.say("lost the connection to the control plane (%v); a job that was already running goes on, galactus jobs lists it", readErr)
				return wire.ExitFailure
			}
			if f.typ == wire.FrameJob && r.tty != nil {
				if undo, err := r.tty.Raw(); err == nil {
					restore, r.raw = undo, true
					resized, stop := r.tty.Resized()
					defer stop()
					go r.forwardResize(resized)
				} else {
					r.progress("could not switch the terminal to raw mode (%v); keys are sent line by line", err)
				}
			}
			if f.typ == wire.FrameExit || f.typ == wire.FrameError {
				leaveRaw()
			}
			if code, done := r.handle(f, canceledBy); done {
				return code
			}
		case s := <-r.sigs:
			if canceledBy != nil {
				// Second signal: stop waiting. Closing the connection
				// cancels the job on the server as well.
				leaveRaw()
				r.end = endCanceled
				return signalCode(canceledBy)
			}
			canceledBy = s
			r.say("canceling the job (signal again to stop waiting)")
			go r.send(wire.FrameCancel, nil)
			grace = time.After(15 * time.Second)
		case <-grace:
			leaveRaw()
			r.end = endCanceled
			r.say("the job did not confirm the cancel in time; giving up waiting")
			return signalCode(canceledBy)
		}
	}
}

func (r *runner) forwardResize(ch <-chan struct{}) {
	for range ch {
		cols, rows, err := r.tty.Size()
		if err != nil {
			continue
		}
		b, _ := json.Marshal(wire.Resize{Cols: cols, Rows: rows})
		if r.send(wire.FrameResize, b) != nil {
			return
		}
	}
}

func (r *runner) handle(f frame, canceledBy os.Signal) (int, bool) {
	switch f.typ {
	case wire.FrameStdout:
		r.stdout.Write(f.p)
		if r.detach && r.job.ID != "" {
			return r.detached()
		}
	case wire.FrameStderr:
		r.stderr.Write(f.p)
		if r.detach && r.job.ID != "" {
			return r.detached()
		}
	case wire.FrameJob:
		if err := json.Unmarshal(f.p, &r.job); err != nil {
			return r.fail(fmt.Errorf("invalid job frame: %v", err)), true
		}
		r.node = r.job.NodeName
		if r.node == "" {
			r.node = r.job.NodeID
		}
		// A job that lost its machine is announced again when it is run a
		// second time; its input was only ever there once.
		if r.jobSeen {
			break
		}
		r.jobSeen = true
		if r.stdin != nil {
			go r.forwardStdin()
		} else {
			go r.send(wire.FrameStdinEOF, nil)
		}
	case wire.FrameState:
		var st proto.JobStateUpdate
		if err := json.Unmarshal(f.p, &st); err != nil {
			return r.fail(fmt.Errorf("invalid state frame: %v", err)), true
		}
		detail := ""
		if st.Detail != "" {
			detail = " (" + st.Detail + ")"
		}
		switch {
		case st.Notice:
			r.progress("%s", st.Detail)
		case st.Phase == wire.PhaseQueued && r.node == "":
			r.progress("queued: %s", st.Detail)
		case st.Phase == wire.PhaseQueued:
			r.progress("held on %s%s", r.node, detail)
		case st.Phase == proto.PhaseSyncing:
			r.progress("syncing working tree to %s%s", r.node, detail)
		case st.Phase == proto.PhasePreparing:
			r.progress("preparing toolchain on %s%s", r.node, detail)
		case st.Phase == proto.PhaseRunning:
			r.progress("running on %s%s", r.node, detail)
			// The tree is copied only when a machine is free, and may have
			// changed until then.
			if r.tree != "" && r.treeFor != r.job.ID {
				r.treeFor = r.job.ID
				tree := treeName(r.cwd)
				if tree != r.tree {
					tree = ""
				}
				_ = r.send(wire.FrameTree, []byte(tree))
			}
			if r.detach {
				return r.detached()
			}
		default:
			r.progress("%s%s", st.Phase, detail)
		}
	case wire.FrameExit:
		var e proto.JobExit
		if err := json.Unmarshal(f.p, &e); err != nil {
			return r.fail(fmt.Errorf("invalid exit frame: %v", err)), true
		}
		if canceledBy != nil {
			r.end = endCanceled
			r.progress("job canceled")
			return signalCode(canceledBy), true
		}
		if e.Error != "" {
			r.end = endFailed
			r.say("the job could not run on %s: %s", r.node, e.Error)
			return wire.ExitFailure, true
		}
		r.end = endExit
		code := e.ExitCode
		if code < 0 || code > 255 {
			code = 255
		}
		if code != 0 {
			took := ""
			if e.WallSeconds > 0 {
				took = fmt.Sprintf(" after %s", (time.Duration(e.WallSeconds * float64(time.Second))).Round(100*time.Millisecond))
			}
			why := ""
			if e.Reason != "" {
				why = " (" + e.Reason + ")"
			}
			r.progress("exit code %d on %s%s%s", e.ExitCode, r.node, took, why)
		}
		return code, true
	case wire.FrameError:
		var we wire.Error
		if err := json.Unmarshal(f.p, &we); err != nil {
			return r.fail(fmt.Errorf("invalid error frame: %v", err)), true
		}
		if canceledBy != nil {
			r.end = endCanceled
			return signalCode(canceledBy), true
		}
		if we.Code == wire.CodeNoCapacity {
			r.end = endNoCapacity
			r.noCapacity(we)
			return wire.ExitNoCapacity, true
		}
		return r.fail(&we), true
	}
	return 0, false
}

func (r *runner) detached() (int, bool) {
	r.end = endExit
	fmt.Fprintln(r.stdout, r.job.ID)
	r.progress("job %s keeps running on %s; output: galactus logs %s -f; stop: galactus cancel %s", r.job.ID, r.node, r.job.ID, r.job.ID)
	return 0, true
}

func (r *runner) noCapacity(we wire.Error) {
	if we.QueueTimeout {
		r.say("gave up waiting: %s", we.Message)
		r.say("the job did not run. Run it on a machine that is up (galactus nodes), without --os, --arch or --on if it does not depend on them; or work on something else and try again later. The user need not be asked about a machine that is off for a while")
		return
	}
	r.say("no machine can run this job: %s", we.Message)
	for _, ex := range we.Excluded {
		fmt.Fprintf(r.errlog, "  %s: %s\n", ex.Node, strings.Join(ex.Reasons, "; "))
	}
	r.say("relax the needs (see galactus nodes), or ask the user to start or unpause a machine (galactus ask --no-wait ...) and work on something else meanwhile")
}

func (r *runner) forwardStdin() {
	buf := make([]byte, 64<<10)
	for {
		n, err := r.stdin.Read(buf)
		if n > 0 {
			if r.send(wire.FrameStdin, buf[:n]) != nil {
				return
			}
		}
		if err != nil {
			r.send(wire.FrameStdinEOF, nil)
			return
		}
	}
}

func signalCode(s os.Signal) int {
	if s == os.Interrupt {
		return wire.ExitSIGINT
	}
	return wire.ExitSIGTERM
}
