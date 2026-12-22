// Command standin answers the requests the agent CLIs make to their
// providers, so that the real, unmodified CLIs can be run without an account
// and their output looked at. It is how the captures in ../testdata were
// made; docs/spikes/subscription-usage.md has the command lines.
//
// It listens on plain HTTP (for CLIs whose base URL can be configured) and,
// with -ca, also answers CONNECT with a certificate of its own authority, so
// a CLI started with HTTPS_PROXY and that authority trusted talks to it for
// every host. It logs each request and serves: the Messages API and the
// ChatGPT Responses API with one fixed reply and the rate-limit headers of
// -headers, and any GET whose path contains "usage" with the file of -usage.
// What it says is made up; only what the CLIs do with it is real.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

var (
	addr      = flag.String("addr", "127.0.0.1:18080", "")
	logPath   = flag.String("log", "requests.log", "")
	usageFile = flag.String("usage", "", "body for usage endpoints")
	usageCode = flag.Int("usage-status", 200, "")
	caPath    = flag.String("ca", "", "write a CA here and answer CONNECT with TLS")
	hdrFile   = flag.String("headers", "", "JSON object of response headers for model calls")
	mu        sync.Mutex
)

func logf(format string, a ...any) {
	mu.Lock()
	defer mu.Unlock()
	f, _ := os.OpenFile(*logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	fmt.Fprintf(f, format+"\n", a...)
	f.Close()
}

func modelHeaders(w http.ResponseWriter) {
	if *hdrFile == "" {
		return
	}
	b, _ := os.ReadFile(*hdrFile)
	m := map[string]string{}
	_ = json.Unmarshal(b, &m)
	now := time.Now()
	for k, v := range m {
		// "+3600" style values are offsets from now, as unix seconds.
		if strings.HasPrefix(v, "+") {
			var n int64
			fmt.Sscan(v[1:], &n)
			v = fmt.Sprint(now.Unix() + n)
		}
		w.Header().Set(k, v)
	}
}

func handler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	auth := r.Header.Get("Authorization")
	if len(auth) > 28 {
		auth = auth[:28] + "…"
	}
	short := string(body)
	if len(short) > 400 {
		short = short[:400] + "…"
	}
	logf("%s %s %s host=%s auth=%q ua=%q beta=%q upgrade=%q body=%s", time.Now().Format("15:04:05.000"), r.Method, r.URL.RequestURI(), r.Host, auth, r.UserAgent(), r.Header.Get("anthropic-beta"), r.Header.Get("Upgrade"), short)
	p := r.URL.Path
	switch {
	case r.Method == http.MethodConnect:
		if *caPath != "" {
			tunnel(w, r)
			return
		}
		http.Error(w, "mock: no tunnel", http.StatusBadGateway)
	case strings.HasSuffix(p, "/rate-limit-reset-credits"):
		w.Header().Set("content-type", "application/json")
		fmt.Fprint(w, `{"credits":[],"available_count":0,"total_earned_count":0}`)
	case strings.HasSuffix(p, "/accounts/check"):
		w.Header().Set("content-type", "application/json")
		fmt.Fprint(w, `{"accounts":[{"id":"account-123","workspace_backend_origin":"https://chatgpt.com","account_routing_override":"NO_CONSTRAINT"}]}`)
	case strings.Contains(p, "usage") && r.Method == http.MethodGet:
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(*usageCode)
		if *usageFile != "" {
			b, _ := os.ReadFile(*usageFile)
			w.Write(b)
		} else {
			fmt.Fprint(w, `{}`)
		}
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/v1/messages") && strings.Contains(p, "count_tokens"):
		w.Header().Set("content-type", "application/json")
		fmt.Fprint(w, `{"input_tokens":100}`)
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/v1/messages"):
		var req struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		_ = json.Unmarshal(body, &req)
		modelHeaders(w)
		if !req.Stream {
			w.Header().Set("content-type", "application/json")
			fmt.Fprintf(w, `{"id":"msg_mock","type":"message","role":"assistant","model":%q,"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":5}}`, req.Model)
			return
		}
		w.Header().Set("content-type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		ev := func(name, data string) {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
			if fl != nil {
				fl.Flush()
			}
		}
		ev("message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_mock1","type":"message","role":"assistant","model":%q,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1000,"output_tokens":1,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}`, req.Model))
		ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok from the stand-in"}}`)
		ev("content_block_stop", `{"type":"content_block_stop","index":0}`)
		ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`)
		ev("message_stop", `{"type":"message_stop"}`)
	case r.Method == http.MethodPost && strings.HasSuffix(p, "/responses"):
		modelHeaders(w)
		w.Header().Set("content-type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		ev := func(name, data string) {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
			if fl != nil {
				fl.Flush()
			}
		}
		ev("response.created", `{"type":"response.created","response":{"id":"resp_mock1"}}`)
		ev("response.output_item.done", `{"type":"response.output_item.done","item":{"type":"message","role":"assistant","id":"msg_mock1","content":[{"type":"output_text","text":"ok from the stand-in"}]}}`)
		ev("response.completed", `{"type":"response.completed","response":{"id":"resp_mock1","usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":1005}}}`)
	default:
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"type":"error","error":{"type":"not_found_error","message":"mock"}}`)
	}
}

func main() {
	flag.Parse()
	if *caPath != "" {
		initCA(*caPath)
	}
	srv := &http.Server{Addr: *addr, Handler: http.HandlerFunc(handler)}
	if err := srv.ListenAndServe(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
