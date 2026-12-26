// Package dnsapi keeps the A and AAAA records of a name equal to a list of
// addresses, at the DNS providers it knows. galactusd uses it, and the agents
// on the servers of a cluster while galactusd is away.
package dnsapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	Cloudflare = "cloudflare"
	Hetzner    = "hetzner"
	// ttl is how long resolvers may keep an address of a server that died
	// (seconds; the least both providers take).
	ttl = 60
)

// Providers are the names New takes.
var Providers = []string{Cloudflare, Hetzner}

// ErrForeign: the name leads somewhere else, so it is left alone.
var ErrForeign = errors.New("the name leads to other addresses as well")

// ErrNoRecord: the name has no address yet, or is an alias. Whoever deploys
// chooses the names, so none is created for them.
var ErrNoRecord = errors.New("the name has no A or AAAA record yet")

// ErrNoZone: the token opens no zone with the name.
var ErrNoZone = errors.New("the token gives access to no zone for this name")

type provider interface {
	// zone finds a zone by its name; "" without an error: there is none.
	zone(ctx context.Context, name string) (id string, err error)
	// records are the addresses of a name for a type, "A" or "AAAA".
	records(ctx context.Context, z zone, name, kind string) ([]string, error)
	// set makes want, which can be empty, the addresses.
	set(ctx context.Context, z zone, name, kind string, want []string) error
}

type zone struct{ id, name string }

type Client struct{ p provider }

// New makes a client for a provider. base replaces its address in tests.
func New(name, token, base string) (*Client, error) {
	a := api{token: token, http: &http.Client{Timeout: 20 * time.Second}}
	switch name {
	case Cloudflare:
		a.base, a.reason = "https://api.cloudflare.com/client/v4", cloudflareReason
		if base != "" {
			a.base = base
		}
		return &Client{cloudflare{a}}, nil
	case Hetzner:
		a.base, a.reason = "https://api.hetzner.cloud/v1", hetznerReason
		if base != "" {
			a.base = base
		}
		return &Client{hetzner{a}}, nil
	}
	return nil, fmt.Errorf("unknown DNS provider %q", name)
}

func (c *Client) zoneOf(ctx context.Context, name string) (zone, error) {
	for rest := strings.TrimPrefix(name, "*."); strings.Contains(rest, "."); _, rest, _ = strings.Cut(rest, ".") {
		id, err := c.p.zone(ctx, rest)
		if err != nil {
			return zone{}, err
		}
		if id != "" {
			return zone{id, rest}, nil
		}
	}
	return zone{}, ErrNoZone
}

// Check says why the records of name cannot be changed, as far as that shows
// without changing them.
func (c *Client) Check(ctx context.Context, name string) error {
	z, err := c.zoneOf(ctx, name)
	if err == nil {
		_, err = c.p.records(ctx, z, name, "A")
	}
	return err
}

// Ensure makes a name that leads to some of ours lead to want and nowhere else. ours are all addresses that
// it may lead to now; with any other one it is left alone (ErrForeign), and so
// is a name without any (ErrNoRecord). It never leaves one without an address. changed says whether it did anything.
func (c *Client) Ensure(ctx context.Context, name string, want, ours []netip.Addr) (changed bool, err error) {
	if len(want) == 0 {
		return false, errors.New("there is no address for it")
	}
	z, err := c.zoneOf(ctx, name)
	if err != nil {
		return false, err
	}
	type change struct {
		kind string
		to   []string
	}
	var add, drop []change
	any := false
	for _, kind := range []string{"A", "AAAA"} {
		has, err := c.p.records(ctx, z, name, kind)
		if err != nil {
			return false, err
		}
		any = any || len(has) > 0
		for _, h := range has {
			a, err := netip.ParseAddr(h)
			if err != nil || !(slices.Contains(ours, a.Unmap()) || slices.Contains(want, a.Unmap())) {
				return false, fmt.Errorf("%w (%s)", ErrForeign, h)
			}
		}
		to := []string{}
		for _, a := range want {
			if a.Is4() == (kind == "A") {
				to = append(to, a.String())
			}
		}
		slices.Sort(to)
		slices.Sort(has)
		switch {
		case slices.Equal(to, has):
		case len(to) == 0:
			drop = append(drop, change{kind, to})
		default:
			add = append(add, change{kind, to})
		}
	}
	if !any {
		return false, ErrNoRecord
	}
	for _, ch := range append(add, drop...) {
		if err := c.p.set(ctx, z, name, ch.kind, ch.to); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// ------------------------------------------------------------------- HTTP

type api struct {
	base, token string
	http        *http.Client
	reason      func(body []byte) string
}

type statusError struct {
	code int
	why  string
}

func (e *statusError) Error() string {
	switch {
	case e.code == http.StatusUnauthorized || e.code == http.StatusForbidden:
		return strings.TrimSuffix("the DNS provider refuses the token: "+e.why, ": ")
	case e.why == "":
		return fmt.Sprintf("the DNS provider answers with status %d", e.code)
	}
	return "the DNS provider says: " + e.why
}

func isStatus(err error, code int) bool {
	var se *statusError
	return errors.As(err, &se) && se.code == code
}

func (a api) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("the DNS provider cannot be reached: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		return &statusError{res.StatusCode, a.reason(b)}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

// -------------------------------------------------------------- Cloudflare

type cloudflare struct{ api }

func cloudflareReason(b []byte) string {
	var e struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(b, &e) == nil && len(e.Errors) > 0 {
		return e.Errors[0].Message
	}
	return ""
}

func (c cloudflare) zone(ctx context.Context, name string) (string, error) {
	var out struct {
		Result []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"result"`
	}
	if err := c.do(ctx, "GET", "/zones?name="+url.QueryEscape(name), nil, &out); err != nil {
		return "", err
	}
	for _, z := range out.Result {
		if z.Name == name {
			return z.ID, nil
		}
	}
	return "", nil
}

type cloudflareRecord struct {
	ID      string `json:"id,omitempty"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
	TTL     int    `json:"ttl"`
}

func (c cloudflare) list(ctx context.Context, z zone, name, kind string) ([]cloudflareRecord, error) {
	var out struct {
		Result []cloudflareRecord `json:"result"`
	}
	err := c.do(ctx, "GET", "/zones/"+z.id+"/dns_records?per_page=100&type="+kind+"&name="+url.QueryEscape(name), nil, &out)
	return slices.DeleteFunc(out.Result, func(r cloudflareRecord) bool { return r.Name != name || r.Type != kind }), err
}

func (c cloudflare) records(ctx context.Context, z zone, name, kind string) ([]string, error) {
	l, err := c.list(ctx, z, name, kind)
	out := []string{}
	for _, r := range l {
		out = append(out, r.Content)
	}
	return out, err
}

// set adds before it deletes: each record is a request of its own.
func (c cloudflare) set(ctx context.Context, z zone, name, kind string, want []string) error {
	has, err := c.list(ctx, z, name, kind)
	if err != nil {
		return err
	}
	// Whether requests pass through Cloudflare's proxy is the user's choice,
	// which the records that are there show.
	proxied := slices.ContainsFunc(has, func(r cloudflareRecord) bool { return r.Proxied })
	if !proxied && len(has) == 0 {
		other := map[string]string{"A": "AAAA", "AAAA": "A"}[kind]
		l, err := c.list(ctx, z, name, other)
		if err != nil {
			return err
		}
		proxied = slices.ContainsFunc(l, func(r cloudflareRecord) bool { return r.Proxied })
	}
	for _, w := range want {
		if slices.ContainsFunc(has, func(r cloudflareRecord) bool { return r.Content == w }) {
			continue
		}
		r := cloudflareRecord{Type: kind, Name: name, Content: w, Proxied: proxied, TTL: ttl}
		if proxied {
			r.TTL = 1 // automatic, the only one there is then
		}
		if err := c.do(ctx, "POST", "/zones/"+z.id+"/dns_records", r, nil); err != nil {
			return err
		}
	}
	for _, r := range has {
		if slices.Contains(want, r.Content) {
			continue
		}
		if err := c.do(ctx, "DELETE", "/zones/"+z.id+"/dns_records/"+url.PathEscape(r.ID), nil, nil); err != nil && !isStatus(err, http.StatusNotFound) {
			return err
		}
	}
	return nil
}

// ----------------------------------------------------------------- Hetzner

type hetzner struct{ api }

func hetznerReason(b []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(b, &e)
	return e.Error.Message
}

func (h hetzner) zone(ctx context.Context, name string) (string, error) {
	var out struct {
		Zones []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"zones"`
	}
	if err := h.do(ctx, "GET", "/zones?name="+url.QueryEscape(name), nil, &out); err != nil {
		return "", err
	}
	for _, z := range out.Zones {
		if z.Name == name {
			return fmt.Sprint(z.ID), nil
		}
	}
	return "", nil
}

type hetznerValue struct {
	Value string `json:"value"`
}

// path is that of the records of a name, which is given relative to its zone.
func (h hetzner) path(z zone, name, kind string) (rel, path string) {
	rel = strings.TrimSuffix(strings.TrimSuffix(name, z.name), ".")
	if rel == "" {
		rel = "@"
	}
	return rel, "/zones/" + z.id + "/rrsets/" + url.PathEscape(rel) + "/" + kind
}

func (h hetzner) records(ctx context.Context, z zone, name, kind string) ([]string, error) {
	var out struct {
		RRSet struct {
			Records []hetznerValue `json:"records"`
		} `json:"rrset"`
	}
	_, path := h.path(z, name, kind)
	if err := h.do(ctx, "GET", path, nil, &out); err != nil && !isStatus(err, http.StatusNotFound) {
		return nil, err
	}
	has := []string{}
	for _, r := range out.RRSet.Records {
		has = append(has, r.Value)
	}
	return has, nil
}

func (h hetzner) set(ctx context.Context, z zone, name, kind string, want []string) error {
	rel, path := h.path(z, name, kind)
	if len(want) == 0 {
		if err := h.do(ctx, "DELETE", path, nil, nil); err != nil && !isStatus(err, http.StatusNotFound) {
			return err
		}
		return nil
	}
	values := []hetznerValue{}
	for _, w := range want {
		values = append(values, hetznerValue{w})
	}
	err := h.do(ctx, "POST", path+"/actions/set_records", map[string]any{"records": values}, nil)
	if isStatus(err, http.StatusNotFound) {
		return h.do(ctx, "POST", "/zones/"+z.id+"/rrsets", map[string]any{"name": rel, "type": kind, "ttl": ttl, "records": values}, nil)
	}
	if err != nil {
		return err
	}
	return h.do(ctx, "POST", path+"/actions/change_ttl", map[string]any{"ttl": ttl}, nil)
}
