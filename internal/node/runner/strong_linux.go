package runner

// Strong isolation: what a job is put behind in addition to its container.
//
//   - It sees no /etc but the few files programs need, no /opt, and of the
//     graphics devices only the render nodes.
//   - Capabilities are dropped and no program can gain any
//     (no_new_privs), on top of the runtime's own seccomp filter.
//   - Landlock, a second wall on files that does not depend on the first:
//     the kernel checks it on the process itself, so it still holds when a
//     mount was wrong or the job got out of its mount namespace.
//   - The private networks (the home or office network, the VPN, the
//     machine's own other services, a cloud's metadata address) are
//     unreachable. The internet is.
//   - A user that Nix trusts could act as root through the Nix daemon, so
//     such a node does not offer this level.
//
// The last steps happen inside the container, in strongMain, before the
// first program of the job runs. If any of them fails the job does not start.
//
// Not covered: a Nix build that may use the network (a fixed-output
// derivation) runs in the host's daemon, outside of all this but Nix's own
// sandbox, and reaches what the host reaches.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// strongEtc is what strongly isolated jobs see of /etc: how to resolve names
// and users, certificates, the dynamic linker's configuration, fonts, and
// Nix's settings (not its netrc or included secrets).
var strongEtc = []string{
	"passwd", "group", "nsswitch.conf", "protocols", "services", "localtime", "zoneinfo", "locale.conf", "os-release", "lsb-release",
	"ssl", "pki", "ca-certificates", "ca-certificates.conf", "crypto-policies",
	"ld.so.cache", "ld.so.conf", "ld.so.conf.d", "alternatives",
	"fonts", "OpenCL", "vulkan", "glvnd", "mime.types",
	"static", // where NixOS keeps what the others link to; world-readable in the store anyway
	"nix/nix.conf", "nix/registry.json",
}

// strongPids bounds a fork bomb and leaves room for parallel builds.
const strongPids = "16384"

// strengthen returns a launcher for strong isolation, tried out with a real
// container.
func (l *containerLauncher) strengthen() (launcher, error) {
	switch {
	case l.uid == 0:
		return nil, errors.New("the helper runs as root, so the containers do too: run it as an ordinary user")
	case l.docker():
		return nil, errors.New("strong isolation needs podman; this node uses docker")
	case l.cfg.Network != "":
		return nil, fmt.Errorf("the helper was started with --network %s, and strong isolation needs a network of its own for each job", l.cfg.Network)
	}
	if isDir("/nix") {
		if !exists(nixDaemonSocket) {
			return nil, errors.New("Nix is installed for a single user here, so jobs could change the programs that user runs: install Nix with its daemon")
		}
		nix, err := exec.LookPath("nix")
		if err != nil {
			return nil, errors.New("cannot find out whether Nix trusts the helper's user: nix is not on the helper's PATH")
		}
		trusted, why, err := nixTrust(nix)
		if err != nil {
			return nil, fmt.Errorf("cannot find out whether Nix trusts the helper's user: %w", err)
		}
		if trusted {
			return nil, errors.New(why)
		}
	}
	s := *l
	s.strong = true
	s.notes = append([]string{"strong isolation: jobs do not reach private networks (this machine's own services, the local network, a VPN), its display or most of /etc; sandboxes and containers inside a job do not work"}, l.notes...)
	if s.rootfs != "" {
		s.rootfs = filepath.Join(l.cfg.WorkRoot, ".rootfs-strong")
		if err := buildSkeleton(s.rootfs, s.systemDirs()); err != nil {
			return nil, err
		}
		// The runtime mounts its own versions of these.
		for _, f := range []string{"resolv.conf", "hosts", "hostname"} {
			if err := touch(filepath.Join(s.rootfs, "etc", f)); err != nil {
				return nil, err
			}
		}
	}
	if err := s.trial(); err != nil {
		return nil, fmt.Errorf("a trial container failed: %w", err)
	}
	return &s, nil
}

func touch(p string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// systemDirs are the host directories jobs see.
func (l *containerLauncher) systemDirs() []string {
	if !l.strong {
		return hostSystemDirs
	}
	var out []string
	for _, d := range hostSystemDirs {
		if d != "/etc" && d != "/opt" {
			out = append(out, d)
		}
	}
	return out
}

// etcVolumes are the mounts for strongEtc.
func etcVolumes() []string {
	var out []string
	for _, name := range strongEtc {
		p := "/etc/" + name
		real, err := filepath.EvalSymlinks(p)
		// What the user may not read is of no use in the container either.
		if err != nil || unix.Access(real, unix.R_OK) != nil || strings.Contains(real, ":") {
			continue
		}
		out = append(out, real+":"+p+":ro")
	}
	return out
}

// strongArgv puts strongMain in front of the first process of a container.
func (l *containerLauncher) strongArgv(ls launchSpec, argv []string) []string {
	if !l.strong {
		return argv
	}
	b, _ := json.Marshal([]string{ls.tree, ls.home, ls.runDir, fmt.Sprintf("/run/user/%d", l.uid), "/tmp", "/var/tmp", "/dev", "/proc"})
	return append([]string{helperInContainer, helperStrong, string(b), "--"}, argv...)
}

// strongMain builds the inner walls and then becomes the given command:
//
//	__strong <JSON list of writable directories> -- argv...
//
// The container starts it with CAP_NET_ADMIN over the container's own
// network, which is gone before argv runs.
func strongMain(args []string) int {
	if len(args) < 3 || args[1] != "--" {
		fmt.Fprintln(os.Stderr, "galactus-node: bad strong invocation")
		return 125
	}
	var writable []string
	if err := json.Unmarshal([]byte(args[0]), &writable); err != nil {
		fmt.Fprintln(os.Stderr, "galactus-node: bad strong invocation:", err)
		return 125
	}
	// Capabilities and Landlock belong to a thread; exec keeps those of the
	// thread that calls it.
	runtime.LockOSThread()
	for _, step := range []struct {
		what string
		do   func() error
	}{
		{"block private networks", blockPrivateNetworks},
		{"drop capabilities", dropCapabilities},
		{"restrict files (Landlock)", func() error { return restrictFiles(writable) }},
	} {
		if err := step.do(); err != nil {
			fmt.Fprintf(os.Stderr, "galactus-node: strong isolation: %s: %v\n", step.what, err)
			return 125
		}
	}
	argv := args[2:]
	path, err := exec.LookPath(argv[0])
	if err == nil {
		err = syscall.Exec(path, argv, os.Environ())
	}
	fmt.Fprintf(os.Stderr, "galactus-node: exec %s: %v\n", argv[0], err)
	return 126
}

func dropCapabilities() error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		return err
	}
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var none [2]unix.CapUserData
	return unix.Capset(&hdr, &none[0])
}

// restrictFiles lets this thread, and all it starts, read what the container
// shows and write only below the given directories.
func restrictFiles(writable []string) error {
	abi, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return fmt.Errorf("this kernel has no Landlock: %w", errno)
	}
	if abi < 2 {
		return errors.New("this kernel's Landlock is too old (Linux 5.19 is needed)")
	}
	const read = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR
	all := uint64(unix.LANDLOCK_ACCESS_FS_REFER<<1 - 1) // the first version's rights and REFER
	ofFile := uint64(unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE)
	if abi >= 3 {
		all |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
		ofFile |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	// Only the first field of the structure, the rights on files: every
	// version of the interface knows it.
	set, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&all)), unsafe.Sizeof(all), 0)
	if errno != 0 {
		return errno
	}
	defer unix.Close(int(set))
	allow := func(p string, access uint64) error {
		fd, err := unix.Open(p, unix.O_PATH|unix.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		defer unix.Close(fd)
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			return err
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			access &= ofFile
		}
		// Packed: a 64-bit and a 32-bit field without padding behind them.
		rule := unix.LandlockPathBeneathAttr{Allowed_access: access, Parent_fd: int32(fd)}
		if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, set, unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
			return fmt.Errorf("%s: %w", p, errno)
		}
		return nil
	}
	// Not "/" itself: a rule for it would hold for the host's root too.
	ents, err := os.ReadDir("/")
	if err != nil {
		return err
	}
	for _, e := range ents {
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		if err := allow("/"+e.Name(), read); err != nil {
			return err
		}
	}
	for _, p := range writable {
		if err := allow(p, all); err != nil && !errors.Is(err, unix.ENOENT) {
			return err
		}
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, set, 0, 0); errno != 0 {
		return errno
	}
	return nil
}

// privateNets are the networks that are not the internet.
var privateNets = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("100.64.0.0/10"),  // carrier NAT, and Tailscale
	netip.MustParsePrefix("169.254.0.0/16"), // cloud metadata, and the host as podman offers it
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
}

// route is an entry of the main routing table.
type route struct {
	dst    netip.Prefix
	gw     netip.Addr // zero: none
	dev    uint32
	metric uint32
}

// blockPrivateNetworks makes the container's own routing table end at the
// private networks and at everything it has a direct or special route to,
// except for the name server. What is left is the default route.
func blockPrivateNetworks() error {
	routes, err := listRoutes()
	if err != nil {
		return err
	}
	block := append([]netip.Prefix{}, privateNets...)
	defaults := map[bool]*route{} // by "is IPv4"
	for _, rt := range routes {
		if rt.dst.Bits() == 0 {
			if d := defaults[rt.dst.Addr().Is4()]; d == nil || rt.metric < d.metric {
				defaults[rt.dst.Addr().Is4()] = &rt
			}
			continue
		}
		if err := changeRoute(unix.RTM_DELROUTE, 0, unix.RTN_UNICAST, rt, 0); err != nil && !errors.Is(err, unix.ESRCH) {
			return fmt.Errorf("remove route to %s: %w", rt.dst, err)
		}
		block = append(block, rt.dst)
	}
	hasV6 := false
	for _, rt := range routes {
		hasV6 = hasV6 || rt.dst.Addr().Is6()
	}
	for _, p := range block {
		if p.Addr().Is6() && !hasV6 {
			continue // no IPv6 in here at all
		}
		err := changeRoute(unix.RTM_NEWROUTE, unix.NLM_F_CREATE|unix.NLM_F_REPLACE, unix.RTN_BLACKHOLE, route{dst: p}, 0)
		if err != nil {
			return fmt.Errorf("block %s: %w", p, err)
		}
	}
	dns, ok := nameServer()
	if !ok {
		return nil
	}
	for _, p := range block {
		if d := defaults[dns.Is4()]; p.Contains(dns) && d != nil {
			host := route{dst: netip.PrefixFrom(dns, dns.BitLen()), gw: d.gw, dev: d.dev}
			// The gateway is in a network that is blocked by now, so the
			// kernel has to be told that it is a neighbour.
			flags := uint32(0)
			if host.gw.IsValid() {
				flags = unix.RTNH_F_ONLINK
			}
			if err := changeRoute(unix.RTM_NEWROUTE, unix.NLM_F_CREATE|unix.NLM_F_REPLACE, unix.RTN_UNICAST, host, flags); err != nil {
				return fmt.Errorf("route to the name server %s: %w", dns, err)
			}
			break
		}
	}
	return nil
}

// nameServer is the first one in resolv.conf, the one that is asked.
func nameServer() (netip.Addr, bool) {
	b, _ := os.ReadFile("/etc/resolv.conf")
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "nameserver" {
			a, err := netip.ParseAddr(f[1])
			return a.WithZone(""), err == nil
		}
	}
	return netip.Addr{}, false
}

func listRoutes() ([]route, error) {
	var out []route
	b, err := syscall.NetlinkRIB(unix.RTM_GETROUTE, unix.AF_UNSPEC)
	if err != nil {
		return nil, err
	}
	msgs, err := syscall.ParseNetlinkMessage(b)
	if err != nil {
		return nil, err
	}
	for _, m := range msgs {
		if m.Header.Type != unix.RTM_NEWROUTE || len(m.Data) < unix.SizeofRtMsg {
			continue
		}
		rtm := (*unix.RtMsg)(unsafe.Pointer(&m.Data[0]))
		if rtm.Type != unix.RTN_UNICAST || rtm.Flags&unix.RTM_F_CLONED != 0 || (rtm.Family != unix.AF_INET && rtm.Family != unix.AF_INET6) {
			continue
		}
		table := uint32(rtm.Table)
		rt := route{}
		addr := netip.IPv4Unspecified()
		if rtm.Family == unix.AF_INET6 {
			addr = netip.IPv6Unspecified()
		}
		attrs, err := syscall.ParseNetlinkRouteAttr(&m)
		if err != nil {
			return nil, err
		}
		for _, a := range attrs {
			switch a.Attr.Type {
			case unix.RTA_DST:
				addr, _ = netip.AddrFromSlice(a.Value)
			case unix.RTA_GATEWAY:
				rt.gw, _ = netip.AddrFromSlice(a.Value)
			case unix.RTA_OIF:
				rt.dev = binary.NativeEndian.Uint32(a.Value)
			case unix.RTA_PRIORITY:
				rt.metric = binary.NativeEndian.Uint32(a.Value)
			case unix.RTA_TABLE:
				table = binary.NativeEndian.Uint32(a.Value)
			}
		}
		if table != unix.RT_TABLE_MAIN {
			continue
		}
		rt.dst = netip.PrefixFrom(addr, int(rtm.Dst_len))
		out = append(out, rt)
	}
	return out, nil
}

// changeRoute sends one route message and waits for the kernel's answer.
func changeRoute(msgType, flags uint16, kind uint8, rt route, nhFlags uint32) error {
	var body bytes.Buffer
	family := uint8(unix.AF_INET)
	if rt.dst.Addr().Is6() {
		family = unix.AF_INET6
	}
	scope := uint8(unix.RT_SCOPE_UNIVERSE)
	if msgType == unix.RTM_DELROUTE {
		scope = unix.RT_SCOPE_NOWHERE // any
	} else if kind == unix.RTN_UNICAST && !rt.gw.IsValid() {
		scope = unix.RT_SCOPE_LINK
	}
	proto := uint8(unix.RTPROT_STATIC)
	if msgType == unix.RTM_DELROUTE {
		proto = unix.RTPROT_UNSPEC // any
	}
	binary.Write(&body, binary.NativeEndian, unix.RtMsg{Family: family, Dst_len: uint8(rt.dst.Bits()), Table: unix.RT_TABLE_MAIN, Protocol: proto, Scope: scope, Type: kind, Flags: nhFlags})
	attr := func(t uint16, v []byte) {
		binary.Write(&body, binary.NativeEndian, unix.RtAttr{Len: uint16(unix.SizeofRtAttr + len(v)), Type: t})
		body.Write(v)
		for body.Len()%4 != 0 {
			body.WriteByte(0)
		}
	}
	u32 := func(v uint32) []byte { return binary.NativeEndian.AppendUint32(nil, v) }
	attr(unix.RTA_DST, rt.dst.Addr().AsSlice())
	if rt.gw.IsValid() {
		attr(unix.RTA_GATEWAY, rt.gw.AsSlice())
	}
	if rt.dev != 0 {
		attr(unix.RTA_OIF, u32(rt.dev))
	}
	if rt.metric != 0 {
		attr(unix.RTA_PRIORITY, u32(rt.metric))
	}
	var msg bytes.Buffer
	binary.Write(&msg, binary.NativeEndian, unix.NlMsghdr{Len: uint32(unix.SizeofNlMsghdr + body.Len()), Type: msgType, Flags: unix.NLM_F_REQUEST | unix.NLM_F_ACK | flags, Seq: 1})
	msg.Write(body.Bytes())

	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	tv := unix.NsecToTimeval(int64(5 * time.Second))
	unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
	if err := unix.Sendto(fd, msg.Bytes(), 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	buf := make([]byte, 8<<10)
	n, _, err := unix.Recvfrom(fd, buf, 0)
	if err != nil {
		return err
	}
	answers, err := syscall.ParseNetlinkMessage(buf[:n])
	if err != nil {
		return err
	}
	for _, a := range answers {
		if a.Header.Type == unix.NLMSG_ERROR && len(a.Data) >= 4 {
			if e := int32(binary.NativeEndian.Uint32(a.Data)); e != 0 {
				return unix.Errno(-e)
			}
			return nil
		}
	}
	return errors.New("no answer from the kernel")
}
