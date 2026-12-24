// Command devserver serves the web UI against a fake, in-memory
// implementation of the complete HTTP API of docs/API.md (revisions 1 to 3,
// exactly those routes: what the fake has, the real server has) with canned
// data and simulated live activity. Every screen can be reviewed without a
// control plane, agents, nodes or servers:
//
//	nix develop -c go run ./internal/web/devserver            # passkey flow
//	nix develop -c go run ./internal/web/devserver -demo      # no login
//
// It sends the Content-Security-Policy the real server sends, so violations
// show up here first. Passkeys are not verified: the ceremonies run in the
// browser, but any well-formed credential is accepted.
//
// Files: state.go (the world and its rules), script.go (the DSL for recorded
// conversations and their replay), seed*.go (canned data), simulate.go (live
// activity), routes*.go (HTTP).
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/web"
)

const setupToken = "dev-setup-token"

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "listen address")
	demo := flag.Bool("demo", false, "no login at all: start logged in with two canned passkeys")
	as := flag.String("as", "", "with -demo, who the demo answers as: admin (default), maintainer, member or guest")
	big := flag.Int("big", 3000, "number of events in the long session (id \"big\")")
	quiet := flag.Bool("quiet", false, "no simulated live activity")
	noReauth := flag.Bool("no-reauth", false, "do not ask for a fresh passkey confirmation before destructive actions")
	latency := flag.Duration("latency", 60*time.Millisecond, "artificial delay on API routes, so loading states are visible")
	flag.Parse()

	s := newServer(options{demo: *demo, as: *as, quiet: *quiet, noReauth: *noReauth, big: *big, latency: *latency, speed: 1})
	s.seed()
	if !*quiet {
		s.simulate()
	}

	// Passkeys do not work on an IP address (the relying party ID must be a
	// domain); browsers treat "localhost" as a secure context.
	base := "http://" + strings.Replace(*addr, "127.0.0.1:", "localhost:", 1)
	fmt.Printf("\nGalactus web devserver (UI version %s)\n\n  %s\n\n", web.Version(), base)
	if *demo {
		fmt.Print("  DEMO MODE: no login needed, every visitor is the owner.\n\n")
	} else {
		fmt.Printf("  First run: no passkey is registered yet.\n  Setup token: %s\n  (any well-formed passkey is accepted; nothing is verified)\n\n", setupToken)
	}
	fmt.Println("  Sessions worth opening:")
	for _, l := range [][2]string{
		{"showcase-claude", "every Claude Code tool, sub-agents, galactus CLI, plans"},
		{"showcase-codex", "the same in Codex's shapes"},
		{"showcase-agy", "Antigravity/Gemini tool shapes"},
		{"live", "a turn streaming in real time, forever"},
		{"big", fmt.Sprintf("%d events, for scrolling", *big)},
		{"waiting", "blocked on a question"},
		{"limited", "account hit its usage limit"},
		{"failed", "ended with errors"},
		{"queued", "running, two messages queued"},
		{"fresh", "no events yet"},
	} {
		fmt.Printf("    %s/sessions/%-16s %s\n", base, l[0], l[1])
	}
	switch {
	case *noReauth:
		fmt.Println("  -no-reauth: destructive actions need no fresh passkey confirmation.")
	case *demo:
		fmt.Println("  Destructive actions (restore, removing keys, servers or passkeys, adding a passkey) still ask for a\n  passkey confirmation. Any passkey your browser offers for this host is accepted; nothing is verified.\n  A browser without one cannot complete it: start with -no-reauth then.")
	}
	if *quiet {
		fmt.Println("  -quiet: nothing moves on its own; user actions are still answered.")
	}
	fmt.Println()

	log.Fatal(http.ListenAndServe(*addr, s.handler(web.Handler())))
}

// handler is the whole site: the fake API under /api/v1 and ui for the rest.
func (s *server) handler(ui http.Handler) http.Handler {
	mux := http.NewServeMux()
	s.routes(mux)
	mux.Handle("/", ui)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// The policy of the real server. connect-src names the WebSocket
		// origins because 'self' does not cover ws: in every browser.
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; "+
			"font-src 'self'; connect-src 'self' ws://"+r.Host+" wss://"+r.Host+"; media-src 'self' blob:; manifest-src 'self'; "+
			"worker-src 'self'; frame-src 'none'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		// No Permissions-Policy: the UI's voice dictation needs the microphone.
		mux.ServeHTTP(w, r)
	})
}
