package model3d

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

var httpClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 90 * time.Second,
		IdleConnTimeout:       time.Minute,
		ForceAttemptHTTP2:     true,
	},
	// Nothing here is meant to be sent on to another address.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

const (
	mcpVersion = "2025-06-18"
	mcpTries   = 4
)

// tool is what an MCP server says about one of its tools.
type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
}

// mcp talks to one MCP server over streamable HTTP. Only calls go there: what
// the server says about its tools is data, not something to follow.
type mcp struct {
	url   string
	pause time.Duration // before a request is repeated

	mu      sync.Mutex
	token   string // whose session it is
	session string
	version string // of the protocol, as the server wants it
	tools   []tool
}

// open returns the session of token with the tools of the server.
func (c *mcp) open(ctx context.Context, token string) (session string, tools []tool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == token && c.tools != nil {
		return c.session, c.tools, nil
	}
	var hello struct {
		Version string `json:"protocolVersion"`
	}
	h, err := c.request(ctx, token, "", "initialize", map[string]any{
		"protocolVersion": mcpVersion, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "galactus", "version": "1"},
	}, &hello)
	if err != nil {
		return "", nil, err
	}
	session, c.version = h.Get("Mcp-Session-Id"), cmp.Or(hello.Version, mcpVersion)
	if _, err := c.request(ctx, token, session, "notifications/initialized", nil, nil); err != nil {
		return "", nil, err
	}
	for cursor := ""; ; {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var page struct {
			Tools []tool `json:"tools"`
			Next  string `json:"nextCursor"`
		}
		if _, err := c.request(ctx, token, session, "tools/list", params, &page); err != nil {
			return "", nil, err
		}
		tools = append(tools, page.Tools...)
		if cursor = page.Next; cursor == "" || len(tools) > 1000 {
			break
		}
	}
	if len(tools) == 0 {
		return "", nil, fmt.Errorf("%w: it offers no tools to this account", ErrRefused)
	}
	c.token, c.session, c.tools = token, session, tools
	return session, tools, nil
}

func (c *mcp) close() {
	c.mu.Lock()
	c.token, c.session, c.tools = "", "", nil
	c.mu.Unlock()
}

func (c *mcp) tool(ctx context.Context, token, name string) (t tool, err error) {
	// A list from before may lack what a new plan of the user brings, so only a
	// fresh one can say that there is no such tool.
	for _, fresh := range []bool{false, true} {
		if fresh {
			c.close()
		}
		var tools []tool
		err = c.repeat(ctx, func() (err error) {
			_, tools, err = c.open(ctx, token)
			return err
		})
		if err != nil {
			return t, err
		}
		if i := slices.IndexFunc(tools, func(t tool) bool { return t.Name == name }); i >= 0 {
			return tools[i], nil
		}
	}
	return t, fmt.Errorf("%w %s for this account", errNoTool, name)
}

// call runs a tool. It is repeated when the server does not answer, so
// whatever costs something needs an idempotency key among args.
func (c *mcp) call(ctx context.Context, token, name string, args map[string]any) (out any, err error) {
	err = c.repeat(ctx, func() (err error) {
		out, err = c.callOnce(ctx, token, name, args)
		return err
	})
	return out, err
}

func (c *mcp) repeat(ctx context.Context, do func() error) error {
	pause := c.pause
	for try := 1; ; try++ {
		err := do()
		if err == nil || try == mcpTries || !errors.Is(err, ErrUnsure) && !errors.Is(err, errLater) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(pause):
			pause *= 2
		}
	}
}

func (c *mcp) callOnce(ctx context.Context, token, name string, args map[string]any) (any, error) {
	session, _, err := c.open(ctx, token)
	if err != nil {
		return nil, err
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Structured any  `json:"structuredContent"`
		IsError    bool `json:"isError"`
	}
	if _, err := c.request(ctx, token, session, "tools/call", map[string]any{"name": name, "arguments": args}, &res); err != nil {
		return nil, err
	}
	var text []string
	for _, p := range res.Content {
		if p.Type == "text" {
			text = append(text, p.Text)
		}
	}
	said := strings.Join(text, " ")
	if res.IsError {
		if said == "" {
			b, _ := json.Marshal(res.Structured)
			said = string(b)
		}
		return nil, refusal(said)
	}
	if res.Structured != nil {
		return res.Structured, nil
	}
	for _, t := range text {
		var v any
		if json.Unmarshal([]byte(t), &v) == nil {
			return v, nil
		}
	}
	return nil, fmt.Errorf("%w: it answered %s with text only: %s", errShape, name, clip(said, 300))
}

// refusal makes an error of what a tool says when it does not work. Tripo says
// it as JSON.
func refusal(said string) error {
	var r struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		Category  string `json:"category"`
		Retryable bool   `json:"retryable"`
	}
	if json.Unmarshal([]byte(said), &r) != nil || r.Message == "" {
		return fmt.Errorf("%w: %s", ErrRefused, clip(said, 600))
	}
	said = clip(r.Message, 600)
	if r.Code != "" {
		said += " (" + clip(r.Code, 80) + ")"
	}
	switch {
	case r.Retryable:
		return fmt.Errorf("%w: %s", errLater, said)
	case r.Category == "input":
		return fmt.Errorf("%w: %s", errInput, said)
	}
	return fmt.Errorf("%w: %s", ErrRefused, said)
}

var (
	// errInput: what was sent is wrong, whatever the plan of the user.
	errInput  = fmt.Errorf("%w what was sent", ErrRefused)
	errNoTool = fmt.Errorf("%w: it has no tool", ErrRefused)
	// errLater: it was certainly not taken, and may be later.
	errLater = fmt.Errorf("%w for now", ErrRefused)
	// errShape: it answered, but not as this program knows it.
	errShape = fmt.Errorf("%w (the answer is not as expected; Tripo may have changed its tools)", ErrUnsure)
)

// request sends one message and decodes the result of the answer into out.
func (c *mcp) request(ctx context.Context, token, session, method string, params, out any) (http.Header, error) {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	notice := strings.HasPrefix(method, "notifications/")
	if !notice {
		msg["id"] = 1
	}
	if params != nil {
		msg["params"] = params
	}
	body, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("User-Agent", "galactus")
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	if method != "initialize" {
		req.Header.Set("MCP-Protocol-Version", c.version)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return nil, fmt.Errorf("%w: it cannot be reached: %v", errLater, op)
		}
		return nil, fmt.Errorf("%w: %v", ErrUnsure, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		said := clip(resp.Status+" "+string(b), 300)
		switch {
		case resp.StatusCode == http.StatusUnauthorized:
			return nil, fmt.Errorf("%w: %s", ErrBadToken, said)
		case resp.StatusCode == http.StatusNotFound && session != "":
			c.sessionGone(session)
			return nil, fmt.Errorf("%w: its session was over", errLater)
		case resp.StatusCode == http.StatusTooManyRequests:
			return nil, fmt.Errorf("%w: %s", errLater, said)
		case resp.StatusCode >= 500:
			return nil, fmt.Errorf("%w: %s", ErrUnsure, said)
		}
		return nil, fmt.Errorf("%w: %s", ErrRefused, said)
	}
	if notice {
		return resp.Header, nil
	}
	b, err := answer(resp)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsure, err)
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsure, err)
	}
	if env.Error != nil {
		return nil, fmt.Errorf("%w: %s", ErrRefused, clip(env.Error.Message, 600))
	}
	if out != nil {
		if err := json.Unmarshal(env.Result, out); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnsure, err)
		}
	}
	return resp.Header, nil
}

// sessionGone makes the next call open another one. The lock may be held by
// open, whose own requests do not end up in c.
func (c *mcp) sessionGone(session string) {
	if c.mu.TryLock() {
		if c.session == session {
			c.token, c.session, c.tools = "", "", nil
		}
		c.mu.Unlock()
	}
}

// answer reads the message with the result, from JSON or from an event stream
// that may carry others before it.
func answer(resp *http.Response) ([]byte, error) {
	const most = 8 << 20
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return io.ReadAll(io.LimitReader(resp.Body, most))
	}
	sc := bufio.NewScanner(io.LimitReader(resp.Body, most))
	sc.Buffer(nil, most)
	var data []byte
	for sc.Scan() {
		line := sc.Text()
		if v, ok := strings.CutPrefix(line, "data:"); ok {
			data = append(append(data, strings.TrimPrefix(v, " ")...), '\n')
			continue
		}
		if line != "" || data == nil {
			continue
		}
		var m struct {
			ID     any             `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(data, &m) == nil && m.Method == "" && (m.Result != nil || m.Error != nil) {
			return data, nil
		}
		data = nil
	}
	if sc.Err() != nil {
		return nil, sc.Err()
	}
	if data != nil {
		return data, nil // the last event may lack its empty line
	}
	return nil, errors.New("the answer broke off")
}

// ------------------------------------------------------------------ schemas

// wish is one argument of a tool. The service does not publish what its
// arguments are called, only the server itself says so, hence the names by
// which it may go and the values it may take, the best first.
type wish struct {
	names  []string
	values []any
	need   bool // do not call the tool without it
}

// arguments puts wishes where the tool has room for them, and fails before
// anything is ordered when one that matters or something the tool requires
// stays open.
func (t tool) arguments(wishes []wish) (map[string]any, error) {
	args := map[string]any{}
	root := resolve(t.InputSchema, t.InputSchema)
	for _, w := range wishes {
		if !t.place(root, args, w) && w.need {
			return nil, fmt.Errorf("%w: its tool %s has no place for %s; it has: %s. Tripo may have changed its tools", ErrRefused, t.Name, w.names[0], strings.Join(names(root), ", "))
		}
	}
	for _, n := range required(root) {
		if _, ok := args[n]; !ok && resolve(t.InputSchema, props(root)[n])["default"] == nil {
			return nil, fmt.Errorf("%w: its tool %s wants %s, which Galactus does not know. Tripo may have changed its tools", ErrRefused, t.Name, n)
		}
	}
	return args, nil
}

// place looks for a property of one of the names, first on this level, then
// one below.
func (t tool) place(schema, args map[string]any, w wish) bool {
	ps := props(schema)
	for _, name := range w.names {
		raw, ok := ps[name]
		if !ok {
			continue
		}
		p := resolve(t.InputSchema, raw)
		if props(p) != nil { // an object around the value, as {"object_key": ...}
			in := map[string]any{}
			if t.place(p, in, wish{names: objectKeys, values: w.values}) {
				args[name] = in
				return true
			}
			continue
		}
		for _, v := range w.values {
			if fits(p, v) {
				args[name] = v
				return true
			}
		}
	}
	for _, name := range names(schema) {
		p := resolve(t.InputSchema, ps[name])
		if props(p) == nil {
			continue
		}
		in, _ := args[name].(map[string]any)
		had := in != nil
		if !had {
			in = map[string]any{}
		}
		if slices.ContainsFunc(w.names, func(n string) bool { return props(p)[n] != nil }) && t.place(p, in, w) {
			args[name] = in
			return true
		}
	}
	return false
}

func props(schema map[string]any) map[string]any {
	p, _ := schema["properties"].(map[string]any)
	return p
}

func names(schema map[string]any) []string {
	var out []string
	for n := range props(schema) {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

func required(schema map[string]any) []string {
	var out []string
	all, _ := schema["required"].([]any)
	for _, n := range all {
		if s, ok := n.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// resolve follows a reference and takes the part of a choice that is not null.
func resolve(root map[string]any, schema any) map[string]any {
	s, _ := schema.(map[string]any)
	for range 8 {
		if ref, ok := s["$ref"].(string); ok {
			at := any(root)
			for _, step := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
				m, _ := at.(map[string]any)
				at = m[step]
			}
			s, _ = at.(map[string]any)
			continue
		}
		next := s
		for _, k := range []string{"anyOf", "oneOf", "allOf"} {
			some, _ := s[k].([]any)
			for _, v := range some {
				if m, ok := v.(map[string]any); ok && m["type"] != "null" && props(s) == nil && s["enum"] == nil {
					next = m
					break
				}
			}
		}
		if fmt.Sprintf("%p", next) == fmt.Sprintf("%p", s) {
			return s
		}
		s = next
	}
	return s
}

// fits reports whether a value is one the schema of a property allows.
func fits(schema map[string]any, v any) bool {
	if c, ok := schema["const"]; ok {
		return fmt.Sprint(c) == fmt.Sprint(v)
	}
	if enum, ok := schema["enum"].([]any); ok {
		return slices.ContainsFunc(enum, func(e any) bool { return fmt.Sprintf("%T%v", e, e) == fmt.Sprintf("%T%v", number(v), number(v)) })
	}
	var kinds []any
	switch k := schema["type"].(type) {
	case nil:
		return true
	case string:
		kinds = []any{k}
	case []any:
		kinds = k
	}
	if n, ok := number(v).(float64); ok {
		if most, ok := schema["maximum"].(float64); ok && n > most {
			return false
		}
		if least, ok := schema["minimum"].(float64); ok && n < least {
			return false
		}
		return slices.Contains(kinds, any("integer")) || slices.Contains(kinds, any("number"))
	}
	if _, ok := v.([]any); ok {
		return slices.Contains(kinds, any("array"))
	}
	if _, ok := v.(bool); ok {
		return slices.Contains(kinds, any("boolean"))
	}
	return slices.Contains(kinds, any("string"))
}

func number(v any) any {
	if n, ok := v.(int); ok {
		return float64(n)
	}
	return v
}

func sortedKeys(m map[string]any) []string { return slices.Sorted(maps.Keys(m)) }

// find looks for the first value under one of the names, the outermost first.
func find(v any, names ...string) any {
	for level := []any{v}; len(level) > 0; {
		var next []any
		for _, v := range level {
			switch v := v.(type) {
			case map[string]any:
				for _, n := range names {
					if x := v[n]; x != nil {
						return x
					}
				}
				for _, k := range sortedKeys(v) {
					next = append(next, v[k])
				}
			case []any:
				next = append(next, v...)
			}
		}
		level = next
	}
	return nil
}

func findString(v any, names ...string) string {
	switch x := find(v, names...).(type) {
	case string:
		return x
	case []any:
		if len(x) > 0 {
			s, _ := x[0].(string)
			return s
		}
	}
	return ""
}
