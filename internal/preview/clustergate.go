package preview

import (
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// Projects in a cluster with a domain of its own are served by the machines
// of that cluster. Their proxies (internal/deploy, front.go) send the headers
// of each request here first, unless the project is open to everyone, and
// pass the request on when the answer is 204. Any other answer, such as the
// redirect to the login, they give to the browser.
//
// So the login works as for previews: the same tokens and cookies, only that
// the cookie belongs to a host of the cluster. Nothing here trusts the caller.
// Anybody can ask, but what opens a project is the token or the cookie, and
// neither is known without the login.

func (s *Service) serveClusterGate(w http.ResponseWriter, r *http.Request) {
	if token, ok := strings.CutPrefix(r.URL.Path, core.ClusterGatePath+"/acme/"); ok {
		v, ok := s.apps.ACMEResponse(token)
		if !ok {
			fail(w, http.StatusNotFound, "not found")
			return
		}
		ownHeaders(w.Header())
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, v)
		return
	}
	if r.URL.Path != core.ClusterGatePath {
		fail(w, http.StatusNotFound, "not found")
		return
	}
	host := hostName(r.Header.Get(core.ClusterGateHost))
	u, err := url.ParseRequestURI(r.Header.Get(core.ClusterGateURI))
	name, ok := s.apps.AppAt(host)
	if err != nil || !ok {
		fail(w, http.StatusNotFound, "no such address")
		return
	}
	p, ok := s.appNamed(name)
	if !ok {
		fail(w, http.StatusNotFound, "no such address")
		return
	}
	// The address may not count as moved yet or any more, for example while
	// its certificate is renewed. The browser is here all the same.
	p.URL = "https://" + host

	asked := r.Clone(r.Context())
	asked.Host, asked.URL, asked.Method = host, u, r.Header.Get(core.ClusterGateMethod)
	asked.Header.Del("Connection")
	asked.Header.Del("Upgrade")
	if up := r.Header.Get(core.ClusterGateUpgrade); up != "" || asked.Method == http.MethodConnect {
		// Over HTTP/2 a WebSocket opens with CONNECT.
		if asked.Method == http.MethodConnect {
			up, asked.Method = "websocket", http.MethodGet
		}
		asked.Header.Set("Connection", "Upgrade")
		asked.Header.Set("Upgrade", up)
	}
	if _, done, ok := s.admit(w, asked, p); ok {
		done()
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	}
}
