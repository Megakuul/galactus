package runner

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

// The helper binary re-executes itself for two small jobs that have to
// happen inside a job's environment:
//
//	__shim <ready-file> -- argv...   mark the toolchain as ready, then exec argv
//	__tunnel <port>                  relay stdin/stdout to 127.0.0.1:<port>
//	__env <file> -- argv...          take the environment from a file, then exec argv, see envMain
//	__ok                             print "ok" (container self-test)
//	__init <usage-file> -- argv...   run argv as a child, see initMain
//	__nixenv ...                     run argv in the flake's cached dev environment, see nixEnvMain
//	__strong <dirs> -- argv...       build the inner walls of strong isolation, then exec argv, see strongMain
//	__bwrap <spec>                   start a bubblewrap sandbox and its network, see bwrapMain
//	__bwrap-init <fd> <usage-file> -- argv...   the first process in it, see bwrapInitMain
//	__cat <file>... / __tar <path>... send build results through stdout, see artifact.go
const (
	helperShim   = "__shim"
	helperTunnel = "__tunnel"
	helperOK     = "__ok"
	helperEnv    = "__env"
	helperInit   = "__init"
	helperNixEnv = "__nixenv"
	helperCat    = "__cat"
	helperTar    = "__tar"
	helperStrong = "__strong"
	helperBwrap  = "__bwrap"

	helperBwrapInit = "__bwrap-init"

	usageFileName = "usage.json"
	envFileName   = "environment"
)

// MaybeHelper runs one of the internal sub-commands when the process was
// started for that and does not return in that case. Every binary that
// serves as Config.HelperPath must call it first thing in main.
func MaybeHelper() {
	if len(os.Args) < 2 {
		return
	}
	switch os.Args[1] {
	case helperOK:
		fmt.Println("ok")
		os.Exit(0)
	case helperShim:
		os.Exit(shimMain(os.Args[2:]))
	case helperEnv:
		os.Exit(envMain(os.Args[2:]))
	case helperInit:
		os.Exit(initMain(os.Args[2:]))
	case helperStrong:
		os.Exit(strongMain(os.Args[2:]))
	case helperBwrap:
		os.Exit(bwrapMain(os.Args[2:]))
	case helperBwrapInit:
		os.Exit(bwrapInitMain(os.Args[2:]))
	case helperNixEnv:
		os.Exit(nixEnvMain(os.Args[2:]))
	case helperCat:
		os.Exit(CatMain(os.Args[2:], os.Stdout, os.Stderr))
	case helperTar:
		os.Exit(TarMain(os.Args[2:], os.Stdout, os.Stderr))
	case helperTunnel:
		os.Exit(tunnelMain(os.Args[2:]))
	}
}

func shimMain(args []string) int {
	if len(args) < 3 || args[1] != "--" {
		fmt.Fprintln(os.Stderr, "galactus-node: bad shim invocation")
		return 125
	}
	// The runner watches for this file to report the job as running:
	// reaching this point means `nix develop` has built the environment.
	if f, err := os.Create(args[0]); err == nil {
		f.Close()
	}
	argv := args[2:]
	path, err := exec.LookPath(argv[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "galactus-node: %v\n", err)
		return 127
	}
	if err := execReplace(path, argv); err != nil {
		fmt.Fprintf(os.Stderr, "galactus-node: exec %s: %v\n", path, err)
		return 126
	}
	return 0
}

// writeEnv writes the environment for envMain.
func writeEnv(file string, env map[string]string) error {
	var b strings.Builder
	for k, v := range env {
		b.WriteString(k + "=" + v + "\x00")
	}
	return os.WriteFile(file, []byte(b.String()), 0o600)
}

// envMain is the first program of a container. It adds the job's environment
// to what the container has and becomes the given command. The runtimes could
// read it from a file themselves, but not values of more than one line.
func envMain(args []string) int {
	if len(args) < 3 || args[1] != "--" {
		fmt.Fprintln(os.Stderr, "galactus-node: bad env invocation")
		return 125
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "galactus-node: the job's environment:", err)
		return 125
	}
	os.Remove(args[0])
	for _, kv := range strings.Split(string(b), "\x00") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			if err := os.Setenv(k, v); err != nil {
				fmt.Fprintf(os.Stderr, "galactus-node: the job's environment: %s: %v\n", k, err)
				return 125
			}
		}
	}
	argv := args[2:]
	if err := execReplace(argv[0], argv); err != nil {
		fmt.Fprintf(os.Stderr, "galactus-node: exec %s: %v\n", argv[0], err)
		return 126
	}
	return 0
}

func tunnelMain(args []string) int {
	if len(args) != 1 {
		return 125
	}
	port, err := strconv.Atoi(args[0])
	if err != nil {
		return 125
	}
	conn, err := dialLocal(port)
	// One status line first, so the caller can tell a refused connection
	// from a server that closes at once.
	if err != nil {
		fmt.Printf("err: %v\n", err)
		return 1
	}
	fmt.Println("ok")
	defer conn.Close()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		io.Copy(os.Stdout, conn)
	}()
	io.Copy(conn, os.Stdin)
	if tc, ok := conn.(*net.TCPConn); ok {
		tc.CloseWrite()
	}
	wg.Wait()
	return 0
}

// dialLocal connects to a port on the loopback interface, whichever address
// family the server listens on.
func dialLocal(port int) (net.Conn, error) {
	var firstErr error
	for _, host := range []string{"127.0.0.1", "::1"} {
		c, err := net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err == nil {
			return c, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return nil, firstErr
}

// usageRecord is what the init wrapper leaves behind for the runner.
type usageRecord struct {
	CPUSeconds float64 `json:"cpu_seconds"`
	MemPeak    uint64  `json:"mem_peak"`
	OOMKills   uint64  `json:"oom_kills"`
}
