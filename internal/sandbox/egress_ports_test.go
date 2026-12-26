package sandbox

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
)

// TestProxyRefusesMailAndOwnAddresses: port 25 is closed whatever the host,
// and addresses that DenyMore learns of later are refused from then on.
func TestProxyRefusesMailAndOwnAddresses(t *testing.T) {
	public := netip.MustParseAddr("93.184.216.34")
	var own []netip.Prefix
	dialled := ""
	p := &Proxy{
		Resolve: func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{public}, nil },
		DialAddr: func(_ context.Context, _ string, a netip.AddrPort) (net.Conn, error) {
			dialled = a.String()
			c, _ := net.Pipe()
			return c, nil
		},
		DenyMore: func(context.Context) []netip.Prefix { return own },
	}
	try := func(addr string) error {
		dialled = ""
		_, err := p.dial(context.Background(), "tcp", addr)
		var refused errRefused
		if err != nil && (!errors.As(err, &refused) || dialled != "") {
			t.Errorf("%s: dialled %q, %v", addr, dialled, err)
		}
		return err
	}
	for _, a := range []string{"mail.test:25", "mail.test:025", "93.184.216.34:25"} {
		if err := try(a); err == nil || !strings.Contains(err.Error(), "port 25") {
			t.Errorf("%s: %v", a, err)
		}
	}
	for _, a := range []string{"mail.test:587", "git.test:22", "web.test:443"} {
		if err := try(a); err != nil {
			t.Errorf("%s: %v", a, err)
		}
	}
	own = []netip.Prefix{netip.PrefixFrom(public, 32)}
	for _, a := range []string{"web.test:443", "93.184.216.34:443", "[::ffff:93.184.216.34]:443"} {
		if err := try(a); err == nil {
			t.Errorf("%s: the control plane's own address was reached", a)
		}
	}
}
