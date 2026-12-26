package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
)

const matrixUsage = `usage: galactus matrix (--os LIST | --on LIST | --arch LIST) [NEEDS] [FLAGS] -- CMD [ARGS...]

Runs CMD once per cell, each on its own machine, all at the same time: the
way to test on several platforms in one call. --os takes operating systems
(linux, darwin, windows), --on takes machine names, --arch architectures
(amd64, arm64). --os and --on add cells; --arch multiplies them (--os
linux,darwin --arch amd64,arm64 is four cells), or alone makes one cell per
architecture. Everything else is as in "galactus run" and applies to every
cell.

Output is interleaved line by line, each line prefixed with its cell:
  [linux]   ok  	example.com/pkg	0.31s
  [windows] FAIL	example.com/pkg	0.52s
stdout lines go to stdout, stderr and progress lines to stderr. A summary
table follows on stdout when all runs have ended:
  MATRIX   RESULT      MACHINE      TIME
  linux    ok          workstation  41s
  windows  exit 1      winbox       58s
  darwin   no machine  -            -
RESULT is ok, exit N, no machine (nothing fits or --queue-timeout passed;
the reason is in the output above), failed (galactus or the machine failed)
or canceled. Ctrl-C (SIGINT) cancels every run and exits 130.

Exit code: 0 when every run exited 0; 1 when a command failed; 75 when no
command failed but a run found no machine; 125 when galactus failed; 130 or
143 when interrupted. CMD must be something every platform can run; put the
differences into a script in the repository rather than into the command
line.

Examples:
  galactus matrix --os linux,windows,darwin -- go test ./...
  galactus matrix --os linux,darwin --arch amd64,arm64 --queue-timeout 3m -- make check
  galactus matrix --on workstation,buildbox -q -- ./bench.sh
`

// matrixCell is one run of a matrix.
type matrixCell struct {
	label string
	req   wire.RunRequest
	r     *runner
	code  int
	took  time.Duration
}

// parseMatrix turns the arguments into the cells to run. ok is false when
// code should be returned.
func (a *app) parseMatrix(args []string) (cells []*matrixCell, quiet bool, code int, ok bool) {
	fs := a.flags("matrix", matrixUsage)
	var o runOpts
	var oses, nodes, arches []string
	fs.Var(listFlag{&oses}, "os", "operating systems, comma separated `LIST`: linux,darwin,windows")
	fs.Var(listFlag{&nodes}, "on", "machine names, comma separated `LIST`")
	fs.Var(listFlag{&arches}, "arch", "CPU architectures, comma separated `LIST`: amd64,arm64")
	o.register(fs, true)
	argv, code, done := fs.parse(args, false)
	if done {
		return nil, false, code, false
	}
	if len(oses)+len(nodes)+len(arches) == 0 {
		return nil, false, fs.usageErr("give the cells to run: --os linux,windows,darwin, --on NODE1,NODE2 and/or --arch amd64,arm64"), false
	}
	if code, ok := o.finish(a, fs, argv); !ok {
		return nil, false, code, false
	}
	type where struct {
		label string
		set   func(*wire.RunRequest)
	}
	var places []where
	for _, v := range oses {
		places = append(places, where{v, func(r *wire.RunRequest) { r.Needs.OS = v }})
	}
	for _, v := range nodes {
		places = append(places, where{v, func(r *wire.RunRequest) { r.Needs.Node = v }})
	}
	if len(places) == 0 {
		places = []where{{"", func(*wire.RunRequest) {}}}
	}
	archs := []where{{"", func(*wire.RunRequest) {}}}
	if len(arches) > 0 {
		archs = nil
		for _, v := range arches {
			archs = append(archs, where{v, func(r *wire.RunRequest) { r.Needs.Arch = v }})
		}
	}
	seen := map[string]bool{}
	for _, p := range places {
		for _, ar := range archs {
			label := p.label
			switch {
			case label == "":
				label = ar.label
			case ar.label != "":
				label += "/" + ar.label
			}
			if seen[label] {
				return nil, false, fs.usageErr("%q is listed twice", label), false
			}
			seen[label] = true
			req := o.req
			req.NoHints = true
			p.set(&req)
			ar.set(&req)
			cells = append(cells, &matrixCell{label: label, req: req})
		}
	}
	return cells, o.quiet, 0, true
}

// runMatrix runs every cell at once with the runner mk gives it and returns
// the first signal received, if any. Every signal goes to every run, so the
// first cancels them all and a second stops waiting for them.
func runMatrix(c *client, cells []*matrixCell, sigs <-chan os.Signal, mk func(*matrixCell) (*runner, func())) os.Signal {
	quit := make(chan struct{})
	defer close(quit)
	fan := make([]chan os.Signal, len(cells))
	for i := range fan {
		fan[i] = make(chan os.Signal, 2)
	}
	var first os.Signal
	var firstMu sync.Mutex
	go func() {
		for {
			select {
			case s := <-sigs:
				firstMu.Lock()
				if first == nil {
					first = s
				}
				firstMu.Unlock()
				for _, ch := range fan {
					select {
					case ch <- s:
					default:
					}
				}
			case <-quit:
				return
			}
		}
	}()
	var wg sync.WaitGroup
	for i, cl := range cells {
		r, flush := mk(cl)
		r.sigs = fan[i]
		cl.r = r
		wg.Go(func() {
			start := time.Now()
			cl.code = cl.r.run(c, cl.req)
			cl.took = time.Since(start)
			if flush != nil {
				flush()
			}
		})
	}
	wg.Wait()
	firstMu.Lock()
	defer firstMu.Unlock()
	return first
}

// result renders how a cell ended for the summary.
func (cl *matrixCell) result() string {
	switch cl.r.end {
	case endExit:
		if cl.code == 0 {
			return "ok"
		}
		return "exit " + strconv.Itoa(cl.code)
	case endNoCapacity:
		return "no machine"
	case endCanceled:
		return "canceled"
	}
	return "failed"
}

// matrixExit is the exit code of a matrix: see matrixUsage.
func matrixExit(cells []*matrixCell, sig os.Signal) int {
	if sig != nil {
		return signalCode(sig)
	}
	failed, noMachine, broken := false, false, false
	for _, cl := range cells {
		switch cl.r.end {
		case endExit:
			failed = failed || cl.code != 0
		case endNoCapacity:
			noMachine = true
		default:
			broken = true
		}
	}
	switch {
	case failed:
		return 1
	case noMachine:
		return wire.ExitNoCapacity
	case broken:
		return wire.ExitFailure
	}
	return 0
}

func (a *app) cmdMatrix(args []string) int {
	cells, quiet, code, ok := a.parseMatrix(args)
	if !ok {
		return code
	}
	c, err := a.client()
	if err != nil {
		return a.fail(err)
	}
	width := 0
	for _, cl := range cells {
		width = max(width, len(cl.label))
	}
	sigs, stop := a.signals()
	defer stop()
	var outMu sync.Mutex
	sig := runMatrix(c, cells, sigs, func(cl *matrixCell) (*runner, func()) {
		prefix := fmt.Sprintf("[%s]%*s ", cl.label, width-len(cl.label), "")
		out := &labelWriter{mu: &outMu, w: a.stdout, prefix: prefix}
		errw := &labelWriter{mu: &outMu, w: a.stderr, prefix: prefix}
		return &runner{a: a, stdout: out, stderr: errw, errlog: errw, quiet: quiet}, func() { out.flush(); errw.flush() }
	})

	tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "MATRIX\tRESULT\tMACHINE\tTIME")
	for _, cl := range cells {
		took := cl.took.Round(100 * time.Millisecond).String()
		if cl.r.end == endNoCapacity {
			took = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", cl.label, cl.result(), orDash(cl.r.node), took)
	}
	tw.Flush()
	return matrixExit(cells, sig)
}

// labelWriter prefixes every line. Lines of several writers sharing mu come
// out whole, never mixed within a line.
type labelWriter struct {
	mu     *sync.Mutex
	w      io.Writer
	prefix string
	buf    []byte
}

func (l *labelWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			break
		}
		l.emit(l.buf[:i+1])
		l.buf = l.buf[i+1:]
	}
	// A program that never ends its line (a progress bar) must not grow the
	// buffer without bound.
	if len(l.buf) > 64<<10 {
		l.emit(append(l.buf, '\n'))
		l.buf = nil
	}
	return len(p), nil
}

func (l *labelWriter) emit(line []byte) {
	out := make([]byte, 0, len(l.prefix)+len(line))
	out = append(append(out, l.prefix...), line...)
	l.w.Write(out)
}

func (l *labelWriter) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buf) > 0 {
		l.emit(append(l.buf, '\n'))
		l.buf = nil
	}
}
