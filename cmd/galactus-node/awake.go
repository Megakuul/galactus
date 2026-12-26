package main

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// A node that sleeps is a node that is gone. Two things keep one awake on
// Linux and macOS:
//
//   - While the helper runs and its owner wants it (keep_awake in
//     config.json), it holds a request of the operating system not to sleep.
//     That needs no administrator and changes nothing on the machine. This
//     file.
//   - What only an administrator can decide, above all what closing the lid
//     does, `galactus-node setup` changes once, with sudo, and `service
//     uninstall` takes back (setup_linux.go, setup_darwin.go).
//
// On Windows setup changes the power plans instead (power.go).
//
// The request outlives the helper by awakeGrace. A laptop with a closed lid
// suspends in the moment nobody asks it not to, so a request that ended with
// the helper would send it to sleep at every restart: an update, a crash, a
// changed service. The next helper makes its own request long before the old
// one ends. A helper cannot tell a restart from a stop, so a machine whose
// helper was stopped for good sleeps that much later.

// awakeRequest is a program that keeps the machine awake for as long as it
// runs, and what it prevents.
type awakeRequest struct {
	prevents string
	argv     []string
}

const awakeWhy = "This machine lends its compute to Galactus"

// awakeGrace has to cover RestartSec of the service and the start of the
// helper, also when an update did not start and the old version takes over.
const awakeGrace = 2 * time.Minute

// untilGone is what a request is held for: its standard input, which stayAwake
// closes and which ends with the process however it dies, and the grace after
// that.
func untilGone(grace time.Duration) []string {
	return []string{"sh", "-c", fmt.Sprintf("cat >/dev/null; sleep %d", int(grace.Seconds()))}
}

// awakeRequests are tried in order; the first one the system grants is held.
func awakeRequests() []awakeRequest {
	switch runtime.GOOS {
	case "linux":
		var requests []awakeRequest
		for _, r := range []struct{ prevents, what string }{
			{"sleep, also when idle and when the lid closes", "sleep:idle:handle-lid-switch"},
			{"sleep, but not when the lid closes", "sleep:idle"},
			{"sleep when idle", "idle"},
		} {
			inhibit := append([]string{"systemd-inhibit", "--what=" + r.what, "--who=Galactus node", "--why=" + awakeWhy, "--mode=block"}, untilGone(awakeGrace)...)
			// systemd kills what is left of a service when it stops, so the
			// request gets a scope of its own. Without a user manager there is
			// no service either, and it is held as it is.
			scope := []string{"systemd-run", "--user", "--scope", "--quiet", "--collect", "--description=Galactus node: keeps this machine awake"}
			requests = append(requests, awakeRequest{r.prevents, append(scope, inhibit...)}, awakeRequest{r.prevents, inhibit})
		}
		return requests
	case "darwin":
		return []awakeRequest{{"sleep when idle", append([]string{"caffeinate", "-i", "-s"}, untilGone(awakeGrace)...)}}
	}
	return nil
}

// stayAwake holds one of the requests whenever wanted says so, until ctx
// ends; then the request runs out by itself. That does not wait for the end of
// the process: the installed program lives on while a newer build does its
// work (update.go). A refusal is logged
// once and tried again later: Linux grants these requests to whoever is logged
// in, which may come after the boot.
func stayAwake(ctx context.Context, requests []awakeRequest, wanted func() bool, poll, retry time.Duration, logf func(string, ...any)) {
	var release, runOut func()
	var ended <-chan struct{}
	var after time.Time
	refused := false
	drop := func() {
		if release != nil {
			release()
			release, runOut, ended = nil, nil, nil
		}
	}
	defer func() {
		if runOut != nil {
			runOut()
		}
	}()
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		switch want := wanted(); {
		case !want:
			if release != nil {
				logf("this machine may sleep again")
			}
			drop()
			after = time.Time{}
		case release == nil && !time.Now().Before(after):
			var why []string
			for _, r := range requests {
				stop, end, done, err := hold(ctx, r.argv)
				if err == nil {
					release, runOut, ended, refused = stop, end, done, false
					logf("keeping this machine awake: no %s", r.prevents)
					break
				}
				if ctx.Err() != nil {
					return
				}
				why = append(why, err.Error())
			}
			if release == nil {
				after = time.Now().Add(retry)
				if !refused && len(requests) > 0 {
					logf("this machine may go to sleep: %s", strings.Join(why, "; "))
				}
				refused = true
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ended:
			drop()
			after = time.Now().Add(retry)
		case <-t.C:
		}
	}
}

// hold starts a program and reports it as held once it has survived the
// moment in which a refused one exits. stop ends it at once, runOut only
// its input.
func hold(ctx context.Context, argv []string) (stop, runOut func(), done <-chan struct{}, err error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	// A process group of its own: launchd kills the helper's when it ends.
	cmd.SysProcAttr = apartFromTerminal()
	var out strings.Builder
	cmd.Stderr = &out
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, nil, nil, err
	}
	over := make(chan struct{})
	go func() {
		cmd.Wait()
		close(over)
	}()
	stop = func() {
		killGroup(cmd.Process)
		<-over
		in.Close()
	}
	select {
	case <-over:
		return nil, nil, nil, fmt.Errorf("%s: %s", argv[0], strings.TrimSpace(out.String()))
	case <-ctx.Done():
		in.Close()
		return nil, nil, nil, ctx.Err()
	case <-time.After(time.Second):
		return stop, func() { in.Close() }, over, nil
	}
}
