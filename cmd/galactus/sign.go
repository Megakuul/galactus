package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"

	"github.com/megakuul/galactus/internal/agentapi/wire"
)

// signProgram is the name git runs this binary under as gpg.ssh.program
// (session.GitSignProgram).
const signProgram = "galactus-git-sign"

// gitSign stands in for ssh-keygen when git signs a commit:
//
//	galactus-git-sign -Y sign -n git -f KEY [-U] FILE
//
// The signature comes from the control plane, which has the key, and goes to
// FILE.sig. Everything else git asks of the program, such as checking a
// signature, is left to the real ssh-keygen.
func (a *app) gitSign(args []string) int {
	i := slices.Index(args, "-Y")
	if i < 0 || i+1 >= len(args) || args[i+1] != "sign" {
		cmd := exec.Command("ssh-keygen", args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = a.stdin, a.stdout, a.stderr
		err := cmd.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		if err != nil {
			return a.fail(err)
		}
		return 0
	}
	file := args[len(args)-1]
	commit, err := os.ReadFile(file)
	if err != nil {
		return a.fail(err)
	}
	c, err := a.client()
	if err != nil {
		return a.fail(err)
	}
	var out wire.SignResponse
	if err := c.do(context.Background(), http.MethodPost, wire.PathSignCommit, nil, wire.SignRequest{Commit: commit}, &out); err != nil {
		return a.fail(fmt.Errorf("the commit was not signed: %w", err))
	}
	if err := os.WriteFile(file+".sig", []byte(out.Signature), 0o600); err != nil {
		return a.fail(err)
	}
	return 0
}
