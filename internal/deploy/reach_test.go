package deploy

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"syscall"
	"testing"
)

func TestReachSays(t *testing.T) {
	a := netip.MustParseAddr("192.0.2.1")
	for _, c := range []struct {
		err  error
		want string
	}{
		{context.DeadlineExceeded, "no answer on port 80"},
		{&url.Error{URL: "http://x.example/", Err: syscall.ECONNREFUSED}, "no answer on port 80: connection refused"},
		{&url.Error{URL: "https://x.example/", Err: context.DeadlineExceeded}, "it redirects the check to HTTPS, where nothing answers"},
		{&url.Error{URL: "https://x.example/", Err: errRedirects}, "it redirects too often"},
	} {
		s := &Service{ask: func(context.Context, string, string, netip.Addr, func(netip.Addr) bool) (int, string, error) {
			return 0, "", c.err
		}}
		if r := s.reachOf(context.Background(), "x.example", "/", "mark", a, func(netip.Addr) bool { return true }); r.here || r.unknown || r.why != c.want {
			t.Errorf("%v: %+v", c.err, r)
		}
	}
}

func TestHTTPAskAddresses(t *testing.T) {
	for a, want := range map[string]bool{"104.16.0.1": true, "2606:4700::1": true, "127.0.0.1": false, "::1": false, "10.0.0.1": false,
		"100.64.0.1": false, "169.254.169.254": false, "::ffff:10.0.0.1": false, "fd00::1": false, "0.0.0.0": false} {
		if got := publicAddr(netip.MustParseAddr(a)); got != want {
			t.Errorf("%s: %t", a, got)
		}
	}
	// The address is checked when it is connected to, which holds for
	// redirects as well.
	if _, _, err := httpAsk(context.Background(), "x.example", "/", netip.MustParseAddr("127.0.0.1"), publicAddr); !errors.Is(err, errNotPublic) {
		t.Errorf("%v", err)
	}
}
