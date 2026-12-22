package main

import (
	"context"
	"fmt"
	"io"
	"os"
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
//     That needs no administrator, changes nothing on the machine and ends
//     with the helper. This file.
//   - What only an administrator can decide, above all what closing the lid
//     does, `galactus-node setup` changes once, with sudo, and `service
//     uninstall` takes back (setup_linux.go, setup_darwin.go).
//
// On Windows setup changes the power plans instead (power.go).

// awakeRequest is a program that keeps the machine awake for as long as it
// runs, and what it prevents.
type awakeRequest struct {
	prevents string
	argv     []string
}

const awakeWhy = "This machine lends its compute to Galactus"

// awakeRequests are tried in order; the first one the system grants is held.
func awakeRequests() []awakeRequest {
	switch runtime.GOOS {
	case "linux":
		inhibit := func(what string) []string {
			// cat ends when its input does, so nothing outlives the helper,
			// however it dies.
			return []string{"systemd-inhibit", "--what=" + what, "--who=Galactus node", "--why=" + awakeWhy, "--mode=block", "cat"}
		}
		return []awakeRequest{
			{"sleep, also when idle and when the lid closes", inhibit("sleep:idle:handle-lid-switch")},
			{"sleep, but not when the lid closes", inhibit("sleep:idle")},
			{"sleep when idle", inhibit("idle")},
		}
	case "darwin":
		return []awakeRequest{{"sleep when idle", []string{"caffeinate", "-i", "-s", "-w", fmt.Sprint(os.Getpid())}}}
	}
	return nil
}

// stayAwake holds one of the requests whenever wanted says so, until ctx
// ends. A refusal is logged once and tried again later: Linux grants these
// requests to whoever is logged in, which may come after the boot.
func stayAwake(ctx context.Context, requests []awakeRequest, wanted func() bool, poll, retry time.Duration, logf func(string, ...any)) {
	var release func()
	var ended <-chan struct{}
	var after time.Time
	refused := false
	drop := func() {
		if release != nil {
			release()
			release, ended = nil, nil
		}
	}
	defer drop()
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
				stop, done, err := hold(ctx, r.argv)
				if err == nil {
					release, ended, refused = stop, done, false
					logf("keeping this machine awake: no %s", r.prevents)
					break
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
// moment in which a refused one exits.
func hold(ctx context.Context, argv []string) (stop func(), done <-chan struct{}, err error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	var out strings.Builder
	cmd.Stderr = &out
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	over := make(chan struct{})
	go func() {
		cmd.Wait()
		close(over)
	}()
	stop = func() {
		in.Close()
		select {
		case <-over:
		case <-time.After(time.Second):
			cmd.Process.Kill()
			<-over
		}
	}
	select {
	case <-over:
		return nil, nil, fmt.Errorf("%s: %s", argv[0], strings.TrimSpace(out.String()))
	case <-ctx.Done():
		stop()
		return nil, nil, ctx.Err()
	case <-time.After(time.Second):
		return stop, over, nil
	}
}
