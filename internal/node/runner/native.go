package runner

import (
	"errors"
	"io"
	"os"
	"os/exec"
)

// stdio is the helper's end of a job's standard streams.
type stdio struct {
	stdin       io.Writer
	outs        map[string]io.Reader
	tty         bool
	resize      func(cols, rows int) error // set when tty
	eof         func()                     // signal end of input
	closeChild  func()                     // release the child's ends after start
	closeParent func()                     // release ours; unblocks the readers
}

// nativeCommand builds the command for a job that runs directly on the host
// as the user, with the user's own environment plus what the job asks for.
func nativeCommand(ls launchSpec) (*exec.Cmd, error) {
	if len(ls.argv) == 0 {
		return nil, errors.New("empty argv")
	}
	path, err := lookPathIn(ls.argv[0], ls.dir, ls.env)
	if err != nil {
		return nil, err
	}
	cmd := &exec.Cmd{Path: path, Args: ls.argv, Dir: ls.dir}
	cmd.Env = os.Environ()
	for k, v := range ls.env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd, nil
}
