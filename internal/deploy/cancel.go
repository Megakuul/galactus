package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/megakuul/galactus/internal/core"
)

// Canceling a deployment.
//
// A deployment runs under a context of its own (run.ctx). Cancel ends it, and
// the pipeline then does what it does after any other failure: before the
// activation there is nothing to undo, during it the cluster goes back to what
// ran before. The two never race: settle decides, once,
// whether a deployment can still be canceled, and it is asked right before
// the step that cannot be taken back.

var errCanceled = errors.New("canceled")

// run is a deployment in progress.
type run struct {
	ctx    context.Context
	cancel context.CancelFunc
	// Guarded by Service.mu.
	canceled bool // Cancel was called
	settled  bool // too late for Cancel
}

// settle ends the time in which rec can be canceled. It returns false when
// that has happened already.
func (s *Service) settle(rec *record) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.run.canceled {
		return false
	}
	rec.run.settled = true
	return true
}

func (s *Service) Cancel(ctx context.Context, deploymentID string) (core.Deployment, error) {
	// save must not write a record without the mark over the one with it.
	s.saveLock.Lock()
	defer s.saveLock.Unlock()
	var rec record
	if err := kvGetJSON(ctx, s.store, nsDeployments, deploymentID, &rec); err != nil {
		return core.Deployment{}, err
	}
	s.mu.Lock()
	r := s.runs[deploymentID]
	var err error
	switch {
	case rec.Canceling, rec.State == core.DeployCanceled && core.RequestID(ctx, "cancel") != "":
		s.mu.Unlock()
		return rec.Deployment, nil // asked for before
	case terminal(rec.State) || r == nil:
		err = fmt.Errorf("%w: the deployment has already ended", core.ErrConflict)
	case r.canceled:
		s.mu.Unlock()
		return rec.Deployment, nil
	case r.settled:
		err = fmt.Errorf("%w: it is too late to cancel: the deployment is being confirmed or undone already", core.ErrConflict)
	default:
		r.canceled = true
	}
	s.mu.Unlock()
	if err != nil {
		return core.Deployment{}, err
	}
	_, done := s.audit(core.AuditEntry{ClusterID: rec.ClusterID, ProjectID: rec.ProjectID, Action: "cancel",
		Detail: fmt.Sprintf("cancel %s %s while %s", rec.Kind, rec.ID, rec.State)})
	done("requested")
	rec.Canceling = true
	s.put(&rec)
	r.cancel()
	return rec.Deployment, nil
}

// stopLeft ends what a canceled deployment still runs on the machines: a
// command outlives the connection it was started over. It returns a remark
// for the user when that could not be made sure of.
func (s *Service) stopLeft(rec *record, lg *deployLog, machines ...clusterMachine) string {
	var mu sync.Mutex
	var failed []string
	var wg sync.WaitGroup
	for _, t := range machines {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(s.ctx, s.tm.probe)
			defer cancel()
			if err := s.rem.stop(ctx, t, rec.ID, lg); err != nil {
				lg.Printf("could not stop what still runs on %s: %v", t.Name, err)
				mu.Lock()
				failed = append(failed, t.Name)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(failed) == 0 {
		return ""
	}
	return ". A command it had started may still be running on " + strings.Join(failed, ", ")
}

// ---------------------------------------------------------------- remote

type markKey struct{}

// withMark makes the commands started on a machine under ctx recognisable as
// those of the deployment, so that stop finds them.
func withMark(ctx context.Context, deployID string) context.Context {
	return context.WithValue(ctx, markKey{}, deployID)
}

const markVar = "GALACTUS_DEPLOYMENT"

// markOf is the script fragment that marks everything the script starts.
func markOf(ctx context.Context) string {
	if id, _ := ctx.Value(markKey{}).(string); idRE.MatchString(id) {
		return "export " + markVar + "=" + shellQuote(id) + "\n"
	}
	return ""
}

// stop interrupts the commands of a deployment. The mark is inherited, so it
// finds them whatever process group they are in. The scripts' own shells do
// not carry it and get to clean up; as they may start another command then, it
// looks until nothing is left. What systemd runs, an activation above all, is
// not touched.
func (r *sshRemote) stop(ctx context.Context, t clusterMachine, deployID string, log io.Writer) error {
	if !idRE.MatchString(deployID) {
		return fmt.Errorf("invalid deployment id %q", deployID)
	}
	// Its own shell must not carry the mark, or it finds itself forever.
	ctx = withMark(ctx, "")
	script := `set -u
M=` + shellQuote(markVar+"="+deployID) + `
i=0; quiet=0; sig=INT
while [ "$i" -lt 150 ]; do
  pids=$(grep -lzxF -- "$M" /proc/[0-9]*/environ 2>/dev/null | cut -d/ -f3)
  if [ -z "$pids" ]; then
    quiet=$((quiet+1)); [ "$quiet" -ge 3 ] && exit 0
  else
    quiet=0
    [ "$i" -ge 50 ] && sig=TERM
    [ "$i" -ge 100 ] && sig=KILL
    # Every two seconds: a second interrupt means "at once" to some.
    [ $((i%10)) = 0 ] && kill -s "$sig" $pids 2>/dev/null
  fi
  sleep 0.2; i=$((i+1))
done
echo "still running: $pids" >&2
exit 1
`
	// Work that looks for what an earlier try left has the same mark, and would
	// find itself.
	return r.script(withMark(ctx, ""), t, "stopping its commands", script, true, nil, log, log)
}
