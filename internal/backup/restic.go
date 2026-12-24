package backup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// testTimeout is how long a storage may take to answer. restic itself would
// try again for a quarter of an hour.
const testTimeout = 40 * time.Second

// Exit codes of restic (0.17 and later).
const (
	resticIncomplete   = 3
	resticNoRepository = 10
	resticLocked       = 11
	resticPassword     = 12
)

func redact(s string, r core.BackupRepository) string {
	secrets := []string{r.Password}
	for _, kv := range r.Env {
		secrets = append(secrets, kv[1])
	}
	for _, sec := range secrets {
		if len(sec) >= 4 {
			s = strings.ReplaceAll(s, sec, "[redacted]")
		}
	}
	return hidePassword(s)
}

// resticCmd gets the credentials in its environment, which only root and the
// same user can read, and nothing else of ours.
func resticCmd(ctx context.Context, r core.BackupRepository, cache string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, "restic", args...)
	for _, k := range []string{"PATH", "HOME", "TMPDIR", "SSL_CERT_FILE", "NIX_SSL_CERT_FILE"} {
		if v, ok := os.LookupEnv(k); ok {
			c.Env = append(c.Env, k+"="+v)
		}
	}
	c.Env = append(c.Env, "RESTIC_REPOSITORY="+r.Repository, "RESTIC_PASSWORD="+r.Password, "RESTIC_CACHE_DIR="+cache)
	for _, kv := range r.Env {
		c.Env = append(c.Env, kv[0]+"="+kv[1])
	}
	c.Cancel = func() error { return c.Process.Signal(os.Interrupt) }
	c.WaitDelay = 20 * time.Second
	return c
}

type resticResult struct {
	code     int
	snapshot string
	// problems are the files restic could not read, said is what it said.
	problems int
	said     string
}

// restic runs it and reads its messages. The error is for people: what restic
// said last, without secrets.
func restic(ctx context.Context, r core.BackupRepository, cache string, args ...string) (resticResult, error) {
	var out, errb bytes.Buffer
	c := resticCmd(ctx, r, cache, args...)
	c.Stdout, c.Stderr = &out, &errb
	err := c.Run()
	var res resticResult
	var firstProblem string
	for _, b := range [][]byte{out.Bytes(), errb.Bytes()} {
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			var m struct {
				Type     string          `json:"message_type"`
				Snapshot string          `json:"snapshot_id"`
				Message  string          `json:"message"`
				Item     string          `json:"item"`
				Error    json.RawMessage `json:"error"`
			}
			if json.Unmarshal([]byte(line), &m) != nil || m.Type == "" {
				if line != "" {
					res.said = line
				}
				continue
			}
			switch m.Type {
			case "summary":
				res.snapshot = m.Snapshot
			case "error":
				res.problems++
				if firstProblem == "" {
					firstProblem = m.Item
				}
			case "exit_error":
				res.said = m.Message
			}
		}
	}
	for strings.HasPrefix(res.said, "Fatal: ") { // restic says it twice at times
		res.said = strings.TrimPrefix(res.said, "Fatal: ")
	}
	res.said = redact(res.said, r)
	if len(res.said) > 600 {
		res.said = res.said[:600] + "…"
	}
	if err == nil {
		return res, nil
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return res, fmt.Errorf("restic cannot be started: %w", err)
	}
	res.code = ee.ExitCode()
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return res, fmt.Errorf("the storage did not answer in time%s", because(res.said))
	case ctx.Err() != nil:
		return res, ctx.Err()
	case res.code == resticIncomplete:
		if firstProblem != "" {
			res.said = "for example " + firstProblem
		}
		return res, errors.New("some files could not be read" + because(res.said))
	case res.code == resticPassword:
		return res, errors.New("the repository exists, but this password does not open it")
	case res.code == resticLocked:
		return res, errors.New("another restic holds the repository" + because(res.said))
	case res.said == "":
		return res, fmt.Errorf("restic ended with exit code %d", res.code)
	}
	return res, errors.New(res.said)
}

func because(s string) string {
	if s == "" {
		return ""
	}
	return ": " + s
}

const (
	saidOpens = "The storage answers and the password opens the repository."
	saidEmpty = "The storage answers. There is no repository yet: the first backup creates it, and shows whether the access keys may write."
)

// testRepository opens it, without changing anything.
func testRepository(ctx context.Context, r core.BackupRepository, cache string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	res, err := restic(ctx, r, cache, "cat", "config", "--no-lock", "--quiet")
	switch {
	case err == nil:
		return saidOpens, nil
	case res.code == resticNoRepository:
		return saidEmpty, nil
	}
	return "", err
}
