package deploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/megakuul/galactus/internal/core"
)

// ErrHostKeyChanged is core.ErrHostKeyChanged: the target presented a host
// key other than the pinned one. Errors wrap it with both fingerprints and
// the way to re-pin.
var ErrHostKeyChanged = core.ErrHostKeyChanged

// errConn: ssh itself failed (could not connect, lost the connection, was
// refused). The remote command may or may not have run.
var errConn = errors.New("ssh connection failed")

// sshExec runs the system ssh client against targets. It is the only code
// that passes a private key path to a subprocess.
type sshExec struct {
	bin     string // ssh binary
	keysDir string
	khDir   string // per-target known_hosts files
	cmDir   string // ControlMaster sockets

	mu sync.Mutex // serialises known_hosts rewrites
}

// maxControlDir keeps "<cmDir>/<40 hex>.<random suffix>" inside the 108-byte
// limit of a unix socket address; ssh appends a temporary suffix while
// creating the socket.
const maxControlDir = 108 - 1 - 40 - 20

func newSSHExec(deployDir string) (*sshExec, error) {
	bin, err := exec.LookPath("ssh")
	if err != nil {
		return nil, fmt.Errorf("deploy: the ssh client is not on PATH: %w", err)
	}
	x := &sshExec{
		bin:     bin,
		keysDir: filepath.Join(deployDir, "keys"),
		khDir:   filepath.Join(deployDir, "known_hosts"),
		cmDir:   filepath.Join(deployDir, "cm"),
	}
	for _, d := range []string{x.keysDir, x.khDir, x.cmDir} {
		if err := mkPrivateDir(d); err != nil {
			return nil, err
		}
	}
	if len(x.cmDir) > maxControlDir {
		// A deep data dir would make the socket path too long for the
		// kernel. A private temp directory serves the same purpose.
		d, err := os.MkdirTemp("", "gcm")
		if err != nil {
			return nil, err
		}
		x.cmDir = d
	}
	return x, nil
}

func mkPrivateDir(d string) error {
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	// MkdirAll does not tighten a directory that already exists.
	return os.Chmod(d, 0o700)
}

func (x *sshExec) keyPath(keyID string) string { return filepath.Join(x.keysDir, keyID) }

var (
	hostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._:-]*[A-Za-z0-9])?$`)
	userRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	idRE   = regexp.MustCompile(`^[a-z0-9]{1,64}$`)
)

func hostAlias(targetID string) string { return "galactus-" + targetID }

// knownHostsLine parses a pinned host key ("type base64 [comment]") and
// returns it normalised, without a comment.
func normalizeHostKey(hk string) (string, ssh.PublicKey, error) {
	hk = strings.TrimSpace(hk)
	if hk == "" || strings.ContainsAny(hk, "\n\r") {
		return "", nil, errors.New("host key must be one line: \"<type> <base64>\"")
	}
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(hk))
	if err != nil {
		return "", nil, fmt.Errorf("host key is not in \"<type> <base64>\" format: %w", err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pk))), pk, nil
}

// hostKeyAlgorithms restricts the handshake to the pinned key's type, so a
// server holding several host keys offers the one we can verify.
func hostKeyAlgorithms(pk ssh.PublicKey) string {
	switch t := pk.Type(); t {
	case ssh.KeyAlgoRSA:
		return "rsa-sha2-512,rsa-sha2-256"
	case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
		return t
	}
	return ""
}

// writeKnownHosts regenerates the target's known_hosts file from the pinned
// key. The file is derived state: the pin lives in the target record.
func (x *sshExec) writeKnownHosts(t core.DeployTarget) (path, algos string, err error) {
	line, pk, err := normalizeHostKey(t.HostKey)
	if err != nil {
		return "", "", err
	}
	path = filepath.Join(x.khDir, t.ID)
	x.mu.Lock()
	defer x.mu.Unlock()
	if err := writeFileAtomic(path, []byte(hostAlias(t.ID)+" "+line+"\n"), 0o600); err != nil {
		return "", "", err
	}
	return path, hostKeyAlgorithms(pk), nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

type sshCall struct {
	target core.DeployTarget
	// script is fed to `bash -s` on the target. Whatever follows it on
	// stdin belongs to the commands the script starts.
	script string
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	// root runs the script as root: directly for a root login, through
	// `sudo -n` otherwise.
	root bool
	// fresh opens a new connection instead of reusing the shared one. The
	// confirmation after an activation must prove that a NEW connection
	// still works; an old one survives a firewall that locks everyone out.
	fresh bool
	// pinTo, if set, makes this the first contact: the host key is accepted
	// and written to this file instead of being checked.
	pinTo string
}

func (x *sshExec) baseArgs(t core.DeployTarget) ([]string, error) {
	if !hostRE.MatchString(t.Host) {
		return nil, fmt.Errorf("invalid host %q", t.Host)
	}
	if !userRE.MatchString(t.User) {
		return nil, fmt.Errorf("invalid user %q", t.User)
	}
	if !idRE.MatchString(t.KeyID) {
		return nil, fmt.Errorf("target %s has no usable key", t.Name)
	}
	port := t.Port
	if port == 0 {
		port = 22
	}
	return []string{
		// No user or system configuration: nothing outside this argument
		// list decides how the control plane connects.
		"-F", "none",
		"-T",
		"-o", "BatchMode=yes",
		"-o", "IdentitiesOnly=yes",
		"-o", "IdentityAgent=none",
		"-o", "PreferredAuthentications=publickey",
		"-o", "PasswordAuthentication=no",
		"-o", "KbdInteractiveAuthentication=no",
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no",
		"-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no",
		"-o", "UpdateHostKeys=no",
		"-o", "CheckHostIP=no",
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "HostKeyAlias=" + hostAlias(t.ID),
		"-o", "ConnectTimeout=15",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "LogLevel=ERROR",
		"-i", x.keyPath(t.KeyID),
		"-p", strconv.Itoa(port),
		"-l", t.User,
	}, nil
}

func (x *sshExec) args(c sshCall) ([]string, error) {
	t := c.target
	a, err := x.baseArgs(t)
	if err != nil {
		return nil, err
	}
	if c.pinTo != "" {
		a = append(a,
			"-o", "StrictHostKeyChecking=accept-new",
			"-o", "UserKnownHostsFile="+c.pinTo,
			"-o", "ControlMaster=no", "-o", "ControlPath=none")
	} else {
		kh, algos, err := x.writeKnownHosts(t)
		if err != nil {
			return nil, fmt.Errorf("target %s: %w", t.Name, err)
		}
		a = append(a, "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile="+kh)
		if algos != "" {
			a = append(a, "-o", "HostKeyAlgorithms="+algos)
		}
		if c.fresh {
			a = append(a, "-o", "ControlMaster=no", "-o", "ControlPath=none")
		} else {
			a = append(a,
				"-o", "ControlMaster=auto",
				"-o", "ControlPath="+filepath.Join(x.cmDir, "%C"),
				"-o", "ControlPersist=60")
		}
	}
	a = append(a, "--", t.Host)
	// Fixed words only: no user data ever reaches the remote login shell's
	// command line, so its quoting rules do not matter.
	if c.root && t.User != "root" {
		a = append(a, "sudo", "-n", "--", "bash", "-s")
	} else {
		a = append(a, "bash", "-s")
	}
	return a, nil
}

// sshEnv is the whole environment of the ssh process: no SSH_AUTH_SOCK, no
// SSH_ASKPASS, nothing inherited from galactusd.
func sshEnv() []string {
	return []string{"PATH=" + os.Getenv("PATH"), "LANG=C", "LC_ALL=C"}
}

// tailBuffer keeps the last bytes written, to classify an ssh failure.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

var fingerprintRE = regexp.MustCompile(`SHA256:[A-Za-z0-9+/]+`)

// run executes the call and returns the remote exit status. err is non-nil
// only when the command could not be run to an exit status: errConn (wrapped)
// for connection failures, ErrHostKeyChanged for a host key mismatch.
func (x *sshExec) run(ctx context.Context, c sshCall) (int, error) {
	args, err := x.args(c)
	if err != nil {
		return -1, err
	}
	cmd := exec.CommandContext(ctx, x.bin, args...)
	cmd.Env = sshEnv()
	cmd.Dir = "/"
	// The script and the caller's stdin are written to a pipe by a goroutine
	// that Wait does not wait for. Handing a Reader to os/exec instead would
	// make Wait block until the caller's stdin returns from Read, which for
	// an interactive or streamed stdin can be long after the command ended.
	in, err := cmd.StdinPipe()
	if err != nil {
		return -1, err
	}
	tail := &tailBuffer{max: 4096}
	var mu sync.Mutex
	if c.stdout != nil {
		cmd.Stdout = lockedWriter{&mu, c.stdout}
	}
	if c.stderr != nil {
		cmd.Stderr = lockedWriter{&mu, io.MultiWriter(c.stderr, tail)}
	} else {
		cmd.Stderr = tail
	}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	// A ControlMaster that keeps our stderr pipe open in the background must
	// not block Wait forever.
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Start(); err != nil {
		return -1, fmt.Errorf("start ssh: %w", err)
	}
	go func() {
		defer in.Close()
		if _, err := io.WriteString(in, c.script); err != nil || c.stdin == nil {
			return
		}
		_, _ = io.Copy(in, c.stdin)
	}()
	err = cmd.Wait()
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}
	var ee *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		return 0, nil
	case errors.As(err, &ee):
		code := ee.ExitCode()
		if code != 255 {
			if code < 0 {
				return -1, fmt.Errorf("%w: ssh was killed", errConn)
			}
			return code, nil
		}
		// 255 is ssh's own failure code. A remote command that exits 255
		// itself is indistinguishable and is reported the same way.
		return -1, classifySSHFailure(c.target, tail.String())
	default:
		return -1, fmt.Errorf("start ssh: %w", err)
	}
}

func classifySSHFailure(t core.DeployTarget, stderr string) error {
	if strings.Contains(stderr, "REMOTE HOST IDENTIFICATION HAS CHANGED") ||
		strings.Contains(stderr, "Host key verification failed") ||
		strings.Contains(stderr, "No matching host key type found") ||
		strings.Contains(stderr, "no matching host key type found") {
		return hostKeyChangedError(t, fingerprintRE.FindString(stderr))
	}
	return fmt.Errorf("%w: %s", errConn, lastLine(stderr))
}

func hostKeyChangedError(t core.DeployTarget, presented string) error {
	pinned := "unknown"
	if _, pk, err := normalizeHostKey(t.HostKey); err == nil {
		pinned = ssh.FingerprintSHA256(pk)
	}
	if presented == "" {
		presented = "a different key"
	}
	return fmt.Errorf("%w: target %q is pinned to %s but the server at %s presents %s. "+
		"Nothing was sent to it. If the server was reinstalled or its host key was rotated on purpose, "+
		"clear the pin (save the target with an empty host_key) and run the target check again to pin the new key; "+
		"otherwise something is intercepting the connection",
		ErrHostKeyChanged, t.Name, pinned, t.Host, presented)
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "no output from ssh"
	}
	return s
}

// pin makes the first contact with a target: it accepts whatever host key
// the server presents, proves the login works, and returns the key.
func (x *sshExec) pin(ctx context.Context, t core.DeployTarget) (string, error) {
	tmp, err := os.MkdirTemp(x.khDir, ".pin-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	kh := filepath.Join(tmp, "known_hosts")
	var out bytes.Buffer
	code, err := x.run(ctx, sshCall{target: t, script: "echo galactus-pin\n", stdout: &out, pinTo: kh})
	if err != nil {
		return "", err
	}
	if code != 0 || !strings.Contains(out.String(), "galactus-pin") {
		return "", fmt.Errorf("login works but running a command failed (exit %d)", code)
	}
	b, err := os.ReadFile(kh)
	if err != nil {
		return "", fmt.Errorf("ssh did not record a host key: %w", err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		host, rest, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || host != hostAlias(t.ID) {
			continue
		}
		hk, _, err := normalizeHostKey(rest)
		if err != nil {
			return "", err
		}
		return hk, nil
	}
	return "", errors.New("ssh did not record a host key")
}

// closeMaster ends the shared connection to a target, if one exists.
func (x *sshExec) closeMaster(t core.DeployTarget) {
	if t.HostKey == "" {
		return
	}
	a, err := x.baseArgs(t)
	if err != nil {
		return
	}
	a = append(a, "-o", "ControlPath="+filepath.Join(x.cmDir, "%C"), "-O", "exit", "--", t.Host)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, x.bin, a...)
	cmd.Env = sshEnv()
	_ = cmd.Run()
}

// lockedWriter serialises writes. Callers often pass the same writer for
// stdout and stderr; os/exec copies the two streams from two goroutines.
type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
