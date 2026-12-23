package runner

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
	"golang.org/x/sys/unix"
)

func TestIsolationFix(t *testing.T) {
	if fix := isolationFix("", true); !strings.Contains(fix, "virtualisation.podman.enable = true;") {
		t.Errorf("no NixOS option in %q", fix)
	}
}

const strongTestStage = "GALACTUS_TEST_STRONG_STAGE"

// TestStrongWalls runs strongMain in a user and network namespace of its own,
// where it has the rights it has in a job's container, and has the program
// it becomes try the walls.
func TestStrongWalls(t *testing.T) {
	switch os.Getenv(strongTestStage) {
	case "outside":
		strongTestOutside()
	case "inside":
		strongTestInside()
	}
	dir := t.TempDir()
	open, closed := filepath.Join(dir, "open"), filepath.Join(dir, "closed")
	os.Mkdir(open, 0o755)
	os.Mkdir(closed, 0o755)
	cmd := exec.Command(os.Args[0], "-test.run", "^TestStrongWalls$")
	cmd.Env = append(os.Environ(), strongTestStage+"=outside", "OPEN="+open, "CLOSED="+closed)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	b, err := cmd.CombinedOutput()
	out := string(b)
	t.Logf("%v\n%s", err, out)
	if strings.Contains(out, "SKIP") || (err != nil && out == "") {
		t.Skip("no user namespaces or no Landlock here")
	}
	for _, want := range []string{
		"before 10.9.1.1: ok", "before 192.168.7.7: ok", "before 8.8.8.8: ok", "before 203.0.113.9: ok",
		"after 10.9.1.1: blocked", "after 192.168.7.7: blocked", "after 169.254.169.254: blocked", "after 203.0.113.9: blocked", "after 8.8.8.8: ok",
		"caps 0000000000000000", "no_new_privs 1", "undo routes: refused",
		"write open: ok", "rename open: ok", "write closed: refused", "read closed: ok",
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("lacks %q", want)
		}
	}
}

// probeRoute asks the kernel whether it has a way to an address, without
// sending anything.
func probeRoute(when, ip string) {
	fd, _ := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	defer unix.Close(fd)
	err := unix.Connect(fd, &unix.SockaddrInet4{Port: 53, Addr: netip.MustParseAddr(ip).As4()})
	if err != nil {
		fmt.Printf("%s %s: blocked\n", when, ip)
		return
	}
	fmt.Printf("%s %s: ok\n", when, ip)
}

func strongTestOutside() {
	fatal := func(what string, err error) {
		fmt.Println("SKIP", what, err)
		os.Exit(0)
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if err != nil {
		fatal("socket", err)
	}
	ifr, _ := unix.NewIfreq("lo")
	ifr.SetUint16(unix.IFF_UP | unix.IFF_RUNNING)
	if err := unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr); err != nil {
		fatal("lo up", err)
	}
	// A local network, a public one the machine is part of, and a default.
	for _, p := range []string{"10.9.0.0/16", "203.0.113.0/24", "0.0.0.0/0"} {
		if err := changeRoute(unix.RTM_NEWROUTE, unix.NLM_F_CREATE, unix.RTN_UNICAST, route{dst: netip.MustParsePrefix(p), dev: 1}, 0); err != nil {
			fatal("route "+p, err)
		}
	}
	for _, ip := range []string{"10.9.1.1", "192.168.7.7", "8.8.8.8", "203.0.113.9"} {
		probeRoute("before", ip)
	}
	if abi, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION); errno != 0 || abi < 2 {
		fatal("landlock", errno)
	}
	os.WriteFile(os.Getenv("CLOSED")+"/there", []byte("x"), 0o644)
	os.Setenv(strongTestStage, "inside")
	os.Exit(strongMain([]string{`["` + os.Getenv("OPEN") + `", "/dev", "/proc", "/does-not-exist"]`, "--", os.Args[0], "-test.run", "^TestStrongWalls$"}))
}

func strongTestInside() {
	for _, ip := range []string{"10.9.1.1", "192.168.7.7", "169.254.169.254", "203.0.113.9", "8.8.8.8"} {
		probeRoute("after", ip)
	}
	b, _ := os.ReadFile("/proc/self/status")
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "CapEff:\t"); ok {
			fmt.Println("caps", v)
		}
		if v, ok := strings.CutPrefix(l, "NoNewPrivs:\t"); ok {
			fmt.Println("no_new_privs", v)
		}
	}
	say := func(what string, err error) {
		if err != nil {
			fmt.Printf("%s: refused\n", what)
			return
		}
		fmt.Printf("%s: ok\n", what)
	}
	say("undo routes", changeRoute(unix.RTM_DELROUTE, 0, unix.RTN_BLACKHOLE, route{dst: netip.MustParsePrefix("10.0.0.0/8")}, 0))
	open, closed := os.Getenv("OPEN"), os.Getenv("CLOSED")
	os.Mkdir(open+"/sub", 0o755)
	say("write open", os.WriteFile(open+"/f", []byte("x"), 0o644))
	say("rename open", os.Rename(open+"/f", open+"/sub/f"))
	say("write closed", os.WriteFile(closed+"/f", []byte("x"), 0o644))
	_, err := os.ReadFile(closed + "/there")
	say("read closed", err)
	os.Exit(0)
}

// TestContainerStrong runs a real job with strong isolation and the same
// probes with standard isolation, so that each of them is known to work.
func TestContainerStrong(t *testing.T) {
	r := containerRunner(t)
	if why := r.Info().Unavailable[proto.IsolationStrong]; why != "" {
		t.Skipf("no strong isolation here: %s", why)
	}
	// A service of this machine, on an address of its local network that is
	// not the one containers get as their own.
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			fmt.Fprintln(c, "local service")
			c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	script := ""
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n := a.(*net.IPNet); n.IP.To4() != nil && !n.IP.IsLoopback() {
			script += fmt.Sprintf("bash -c 'read -t 3 x </dev/tcp/%s/%d && echo \"REACHED $x\"' 2>/dev/null\n", n.IP, port)
		}
	}
	script += `
echo "etc-nixos: $(cat /etc/nixos/secret.nix 2>/dev/null)"
grep -E '^(CapEff|NoNewPrivs|Seccomp):' /proc/self/status
echo w > "$PWD/out" && echo w > "$HOME/out" && echo w > /tmp/out && mv /tmp/out "$PWD/out2" && echo "writes: ok"
(echo w > /home/x || echo w > /usr/x || echo w > /etc/x) 2>/dev/null && echo SYSTEM-WRITABLE
unshare -rm true 2>/dev/null && echo NESTED
echo "user: $(id -un)"
if [ -S /nix/var/nix/daemon-socket/socket ]; then nix --extra-experimental-features nix-command store info 2>&1 | head -3; fi
bash -c 'exec 3<>/dev/tcp/cache.nixos.org/80 && printf "HEAD /nix-cache-info HTTP/1.0\r\nHost: cache.nixos.org\r\n\r\n" >&3 && head -1 <&3' 2>&1
cat /etc/resolv.conf
`
	outs := map[proto.Isolation]string{}
	for _, level := range []proto.Isolation{proto.IsolationStandard, proto.IsolationStrong} {
		r.SetIsolation(level)
		rec := newRecorder()
		id := "j-" + string(level)
		if err := r.Start(sh(id, script), rec); err != nil {
			t.Fatal(err)
		}
		e := rec.wait(t, id, 3*time.Minute)
		outs[level] = rec.output(id, "stdout")
		t.Logf("%s: %+v\n%s%s", level, e, outs[level], rec.output(id, "stderr"))
	}
	standard, strong := outs[proto.IsolationStandard], outs[proto.IsolationStrong]
	if !strings.Contains(standard, "REACHED local service") {
		t.Error("standard isolation did not reach the local service, so the network probe measured nothing")
	}
	for _, bad := range []string{"REACHED", "SYSTEM-WRITABLE", "etc-nixos: token"} {
		if strings.Contains(strong, bad) {
			t.Errorf("strong isolation: %s", bad)
		}
	}
	for _, want := range []string{"etc-nixos: \n", "CapEff:\t0000000000000000\n", "NoNewPrivs:\t1\n", "Seccomp:\t2\n", "writes: ok\n", "user: "} {
		if !strings.Contains(strong, want) {
			t.Errorf("strong isolation: lacks %q", want)
		}
	}
	// Only where there is an internet to reach.
	if strings.Contains(standard, "HTTP/1.1 200") && !strings.Contains(strong, "HTTP/1.1 200") {
		t.Error("strong isolation cut off the internet")
	}

	// A preview of a strongly isolated job works.
	rec := newRecorder()
	spec := proto.JobSpec{JobID: "srv", WorkspaceID: "ws", Toolchain: proto.ToolchainNone, Argv: []string{helperInContainer, "__test-echo", "7655"}}
	if err := r.Start(spec, rec); err != nil {
		t.Fatal(err)
	}
	defer r.Cancel("srv")
	var conn io.ReadWriteCloser
	waitFor(t, 60*time.Second, "the job's port", func() bool {
		c, err := r.Dial(context.Background(), "srv", 7655)
		conn = c
		return err == nil
	})
	conn.Close()
}
