package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
)

type client struct {
	socket string
	http   *http.Client
}

func (a *app) client() (*client, error) {
	socket := a.getenv(wire.EnvSocket)
	if socket == "" {
		return nil, errors.New(wire.EnvSocket + " is not set. This tool only works inside a Galactus agent session, where the control plane provides that socket")
	}
	return &client{
		socket: socket,
		http: &http.Client{Transport: &http.Transport{
			ExpectContinueTimeout: 10 * time.Second,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
		}},
	}, nil
}

func (c *client) unreachable(err error) error {
	return fmt.Errorf("cannot reach the control plane at %s: %v", c.socket, err)
}

// do sends a JSON request and decodes a JSON response into out (if non-nil).
func (c *client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	resp, err := c.raw(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("invalid response from the control plane: %v", err)
	}
	return nil
}

// raw sends a request and returns a 2xx response; other statuses become
// *wire.Error.
func (c *client) raw(ctx context.Context, method, path string, query url.Values, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	u := "http://galactus" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, c.unreachable(err)
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		return nil, decodeError(resp)
	}
	return resp, nil
}

func decodeError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var we wire.Error
	if json.Unmarshal(b, &we) == nil && we.Message != "" {
		return &we
	}
	msg := strings.TrimSpace(string(b))
	if msg == "" {
		msg = resp.Status
	}
	return &wire.Error{Code: wire.CodeInternal, Message: "control plane: " + msg}
}

// startRun opens a bidirectional frame stream (run). net/http's client cannot
// stream a request body and the response at the same time, so the request
// is written by hand and the connection upgraded.
func (c *client) startRun(path string, req any) (net.Conn, *bufio.Reader, error) {
	conn, err := net.Dial("unix", c.socket)
	if err != nil {
		return nil, nil, c.unreachable(err)
	}
	body, err := json.Marshal(req)
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	hreq, err := http.NewRequest(http.MethodPost, "http://galactus"+path, bytes.NewReader(body))
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Connection", "Upgrade")
	hreq.Header.Set("Upgrade", wire.RunUpgrade)
	if err := hreq.Write(conn); err != nil {
		conn.Close()
		return nil, nil, c.unreachable(err)
	}
	br := bufio.NewReaderSize(conn, 64<<10)
	resp, err := http.ReadResponse(br, hreq)
	if err != nil {
		conn.Close()
		return nil, nil, c.unreachable(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		err := decodeError(resp)
		resp.Body.Close()
		conn.Close()
		return nil, nil, err
	}
	return conn, br, nil
}

// upload sends a file as the request body and decodes the JSON response.
func (c *client) upload(ctx context.Context, path string, query url.Values, body io.Reader, size int64, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://galactus"+path+"?"+query.Encode(), body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	// The server refuses a file over the size cap from the announced length,
	// before any of it is sent.
	req.Header.Set("Expect", "100-continue")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return c.unreachable(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return decodeError(resp)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("invalid response from the control plane: %v", err)
	}
	return nil
}

// pathFor fills the {placeholder} of a wire path.
func pathFor(pattern, value string) string {
	i, j := strings.Index(pattern, "{"), strings.Index(pattern, "}")
	return pattern[:i] + url.PathEscape(value) + pattern[j+1:]
}

// screenshot returns a PNG of a job's display or a machine's screen and the machine's name.
func (c *client) screenshot(ctx context.Context, node, job string) ([]byte, string, error) {
	q := url.Values{}
	if node != "" {
		q.Set("node", node)
	}
	if job != "" {
		q.Set("job", job)
	}
	resp, err := c.raw(ctx, "GET", wire.PathScreenshot, q, nil)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	png, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", fmt.Errorf("reading screenshot: %v", err)
	}
	return png, resp.Header.Get(wire.HeaderNode), nil
}
