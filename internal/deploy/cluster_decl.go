package deploy

import (
	"encoding/json"
	"fmt"
	"net"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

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
	for _, name := range sortedKeys(services) {
		where := "cluster.services." + name
		if !targetNameRE.MatchString(name) {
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
		out[name] = s
	}
	return out
}

func (e *declError) service(where, name string, raw json.RawMessage) core.ClusterServiceSpec {
	var s core.ClusterServiceSpec
	m := e.object(where, raw, "package", "command", "memory_mb", "domains", "health_path", "health_timeout_seconds", "env", "persistent")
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
			case slices.Contains([]string{"PORT", "HOST", "STATE_DIRECTORY"}, k), strings.HasPrefix(k, "GALACTUS_"):
				e.add(join(where, "env"), "%s is set by Galactus", k)
			case strings.ContainsAny(s.Env[k], "\n\r\x00"):
				e.add(join(where, "env"), "the value of %s must be one line", k)
			}
		}
	}
	if raw, ok := m["persistent"]; ok {
		if err := json.Unmarshal(raw, &s.Persistent); err != nil {
			e.add(join(where, "persistent"), "must be true or false, got %s", jsonKind(raw))
		}
	}
	return s
}
