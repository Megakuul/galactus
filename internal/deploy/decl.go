package deploy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// DeclarationFile is the path, inside the project repository, of the deploy
// declaration. Its format is documented in docs/cluster.md.
const DeclarationFile = "galactus.json"

// Declaration is the parsed galactus.json.
type Declaration struct {
	Version int
	// Services are what the project runs in a cluster, by name. After
	// validation all defaults are filled in.
	Services map[string]core.ClusterServiceSpec
}

var (
	nameRE       = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)
	flakeAttrRE  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,127}$`)
	publicHostRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
)

// declError collects every problem, so an agent fixes the file in one pass.
type declError struct{ problems []string }

func (e *declError) Error() string {
	if len(e.problems) == 1 {
		return DeclarationFile + ": " + e.problems[0]
	}
	return fmt.Sprintf("%s has %d problems:\n  - %s", DeclarationFile, len(e.problems), strings.Join(e.problems, "\n  - "))
}

func (e *declError) add(where, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if where != "" {
		msg = where + ": " + msg
	}
	e.problems = append(e.problems, msg)
}

// object decodes raw as a JSON object and reports keys that are not allowed.
func (e *declError) object(where string, raw json.RawMessage, allowed ...string) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		e.add(where, "must be an object, got %s", jsonKind(raw))
		return nil
	}
	sort.Strings(allowed)
	for _, k := range sortedKeys(m) {
		if i := sort.SearchStrings(allowed, k); i == len(allowed) || allowed[i] != k {
			e.add(where, "unknown field %q (allowed: %s)", k, strings.Join(allowed, ", "))
			delete(m, k)
		}
	}
	return m
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func jsonKind(raw json.RawMessage) string {
	s := bytes.TrimSpace(raw)
	if len(s) == 0 {
		return "nothing"
	}
	switch s[0] {
	case '{':
		return "an object"
	case '[':
		return "a list"
	case '"':
		return "a string"
	case 't', 'f':
		return "a boolean"
	case 'n':
		return "null"
	}
	return "a number"
}

func join(where, field string) string {
	if where == "" {
		return field
	}
	return where + "." + field
}

func (e *declError) str(where string, m map[string]json.RawMessage, field string) string {
	raw, ok := m[field]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		e.add(join(where, field), "must be a string, got %s", jsonKind(raw))
	}
	return s
}

func (e *declError) num(where string, m map[string]json.RawMessage, field string, def, lo, hi int) int {
	raw, ok := m[field]
	if !ok {
		return def
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		e.add(join(where, field), "must be a whole number, got %s", jsonKind(raw))
		return def
	}
	if n < lo || n > hi {
		e.add(join(where, field), "must be between %d and %d, got %d", lo, hi, n)
		return def
	}
	return n
}

func (e *declError) strs(where string, m map[string]json.RawMessage, field string) []string {
	raw, ok := m[field]
	if !ok {
		return nil
	}
	var l []string
	if err := json.Unmarshal(raw, &l); err != nil {
		e.add(join(where, field), "must be a list of strings, got %s", jsonKind(raw))
		return nil
	}
	for i, s := range l {
		if strings.TrimSpace(s) == "" {
			e.add(fmt.Sprintf("%s[%d]", join(where, field), i), "must not be empty")
		}
		if strings.IndexByte(s, 0) >= 0 {
			e.add(fmt.Sprintf("%s[%d]", join(where, field), i), "must not contain a NUL byte")
		}
	}
	return l
}

func (e *declError) boolean(where string, m map[string]json.RawMessage, field string) (v bool) {
	if raw, ok := m[field]; ok {
		if err := json.Unmarshal(raw, &v); err != nil {
			e.add(join(where, field), "must be true or false, got %s", jsonKind(raw))
		}
	}
	return v
}

// ParseDeclaration parses and validates a galactus.json. Unknown fields,
// wrong types and unsafe values are errors that name the offending path.
func ParseDeclaration(data []byte) (Declaration, error) {
	d, err := parseDeclaration(data)
	return d, invalid(err)
}

func parseDeclaration(data []byte) (Declaration, error) {
	e := &declError{}
	var d Declaration
	dec := json.NewDecoder(bytes.NewReader(data))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		var se *json.SyntaxError
		if errors.As(err, &se) {
			line, col := position(data, se.Offset)
			return d, fmt.Errorf("%s: not valid JSON at line %d, column %d: %v", DeclarationFile, line, col, err)
		}
		return d, fmt.Errorf("%s: not valid JSON: %v", DeclarationFile, err)
	}
	if dec.More() {
		return d, fmt.Errorf("%s: unexpected content after the top-level object", DeclarationFile)
	}
	top := e.object("", raw, "version", "targets", "cluster", "checks")
	if top == nil {
		return d, e
	}
	if _, ok := top["version"]; !ok {
		e.add("version", "is required; the current format is 1")
	} else if d.Version = e.num("", top, "version", 0, 0, 1<<30); d.Version != 1 {
		e.add("version", "unsupported value %d; the current format is 1", d.Version)
	}
	if _, ok := top["targets"]; ok {
		e.add("targets", "servers for a single project are not supported any more: remove it, and declare the project's services under \"cluster\" (docs/cluster.md)")
	}
	if raw, ok := top["cluster"]; ok {
		d.Services = e.cluster(raw)
	} else {
		e.add("cluster", "is required: {\"services\": {...}} with what the project runs (docs/cluster.md)")
	}
	if len(e.problems) > 0 {
		return d, e
	}
	return d, nil
}

func position(data []byte, off int64) (line, col int) {
	line, col = 1, 1
	for i := 0; i < len(data) && int64(i) < off-1; i++ {
		if data[i] == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return
}

const (
	defaultServiceMemory = 256
	defaultHealthSeconds = 60
)

var (
	commandRE    = regexp.MustCompile(`^[A-Za-z0-9._+-]+(/[A-Za-z0-9._+-]+)*$`)
	healthPathRE = regexp.MustCompile(`^/[A-Za-z0-9._~/?&=%+-]*$`)
)

// cluster reads the "cluster" part of galactus.json.
func (e *declError) cluster(raw json.RawMessage) map[string]core.ClusterServiceSpec {
	out := map[string]core.ClusterServiceSpec{}
	m := e.object("cluster", raw, "services")
	if m == nil {
		return out
	}
	var services map[string]json.RawMessage
	if err := json.Unmarshal(m["services"], &services); err != nil || len(services) == 0 {
		e.add("cluster.services", "is required: an object with one entry per service")
		return out
	}
	domains := map[string]string{}
	public := ""
	for _, name := range sortedKeys(services) {
		where := "cluster.services." + name
		if !nameRE.MatchString(name) {
			e.add(where, "service names are lowercase letters, digits and dashes")
			continue
		}
		s := e.service(where, name, services[name])
		for _, d := range s.Domains {
			if other, ok := domains[d]; ok {
				e.add(where+".domains", "%q is also a domain of %s", d, other)
			}
			domains[d] = name
		}
		if s.Public && public != "" {
			e.add(where+".public", "%s is public already: the project has one address, which leads to one service", public)
		} else if s.Public {
			public = name
		}
		out[name] = s
	}
	return out
}

func (e *declError) service(where, name string, raw json.RawMessage) core.ClusterServiceSpec {
	var s core.ClusterServiceSpec
	m := e.object(where, raw, "package", "command", "memory_mb", "domains", "public", "health_path", "health_timeout_seconds", "env", "secrets", "persistent")
	if m == nil {
		return s
	}
	s.Package = name
	if _, ok := m["package"]; ok {
		s.Package = e.str(where, m, "package")
	}
	if !flakeAttrRE.MatchString(s.Package) {
		e.add(join(where, "package"), "%q is not the name of a package of the flake", s.Package)
	}
	s.Command = e.strs(where, m, "command")
	if len(s.Command) == 0 {
		s.Command = []string{"bin/" + s.Package}
	}
	if c := s.Command[0]; !commandRE.MatchString(c) || path.Clean(c) != c || strings.HasPrefix(c, "..") {
		e.add(join(where, "command"), "starts with %q, which is not a path inside the package, like \"bin/%s\"", c, s.Package)
	}
	for i, a := range s.Command {
		if strings.ContainsAny(a, "\n\r") {
			e.add(fmt.Sprintf("%s.command[%d]", where, i), "must not contain line breaks")
		}
	}
	s.MemoryMB = e.num(where, m, "memory_mb", defaultServiceMemory, 16, 1<<20)
	for i, d := range e.strs(where, m, "domains") {
		if !publicHostRE.MatchString(d) || net.ParseIP(d) != nil {
			e.add(fmt.Sprintf("%s.domains[%d]", where, i), "%q must be a fully qualified lowercase DNS name, like \"app.example.org\"", d)
			continue
		}
		s.Domains = append(s.Domains, d)
	}
	s.HealthPath = e.str(where, m, "health_path")
	if s.HealthPath != "" && !healthPathRE.MatchString(s.HealthPath) {
		e.add(join(where, "health_path"), "%q must be a path like \"/healthz\"", s.HealthPath)
	}
	s.HealthSeconds = e.num(where, m, "health_timeout_seconds", defaultHealthSeconds, 15, 600)
	if raw, ok := m["env"]; ok {
		if err := json.Unmarshal(raw, &s.Env); err != nil {
			e.add(join(where, "env"), "must be an object of strings")
		}
		for _, k := range sortedKeys(s.Env) {
			switch {
			case !envKeyRE.MatchString(k):
				e.add(join(where, "env"), "%q is not the name of an environment variable", k)
			case setByGalactus(k):
				e.add(join(where, "env"), "%s is set by Galactus", k)
			case strings.ContainsAny(s.Env[k], "\n\r\x00"):
				e.add(join(where, "env"), "the value of %s must be one line", k)
			}
		}
	}
	if _, ok := m["secrets"]; ok {
		// Not nil: a service with an empty list gets none.
		s.Secrets = []string{}
		for _, k := range e.strs(where, m, "secrets") {
			_, plain := s.Env[k]
			switch {
			case strings.TrimSpace(k) == "" || slices.Contains(s.Secrets, k):
			case !envKeyRE.MatchString(k) || len(k) > 128:
				e.add(join(where, "secrets"), "lists names of environment variables, like \"STRIPE_KEY\", and never values; one of its entries is not such a name")
			case setByGalactus(k):
				e.add(join(where, "secrets"), "%s is set by Galactus", k)
			case plain:
				e.add(join(where, "secrets"), "%s is in \"env\" as well; leave it out there", k)
			default:
				s.Secrets = append(s.Secrets, k)
			}
		}
	}
	s.Persistent = e.boolean(where, m, "persistent")
	s.Public = e.boolean(where, m, "public")
	return s
}
