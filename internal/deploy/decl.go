package deploy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// DeclarationFile is the path, inside the project repository, of the deploy
// declaration. Its format is documented in docs/deployments.md.
const DeclarationFile = "galactus.json"

// Declaration is the parsed galactus.json.
type Declaration struct {
	Version int                   `json:"version"`
	Targets map[string]TargetDecl `json:"targets"`
	// Cluster is what the project runs in the production cluster, by name.
	Cluster map[string]core.ClusterServiceSpec `json:"cluster,omitempty"`
}

// TargetDecl is what a project declares for one target. After validation all
// defaults are filled in.
type TargetDecl struct {
	FlakeAttr    string       `json:"flake_attr,omitempty"`
	State        StateDecl    `json:"state"`
	Backup       BackupDecl   `json:"backup"`
	HealthCheck  *HealthCheck `json:"health_check,omitempty"`
	PreActivate  []string     `json:"pre_activate,omitempty"`
	PostActivate []string     `json:"post_activate,omitempty"`
	// PublicHostnames are names under which the target itself is reachable.
	// They only widen what a URL health check may address.
	PublicHostnames       []string `json:"public_hostnames,omitempty"`
	ConfirmTimeoutSeconds int      `json:"confirm_timeout_seconds"`
}

type StateDecl struct {
	Directories []string   `json:"directories,omitempty"`
	Databases   []Database `json:"databases,omitempty"`
	Services    []string   `json:"services,omitempty"`
}

func (s StateDecl) empty() bool { return len(s.Directories) == 0 && len(s.Databases) == 0 }

type Database struct {
	Name    string `json:"name"`
	Dump    string `json:"dump"`
	Restore string `json:"restore"`
}

type BackupDecl struct {
	Retention Retention `json:"retention"`
}

type Retention struct {
	KeepLast    int `json:"keep_last"`
	KeepDaily   int `json:"keep_daily"`
	KeepWeekly  int `json:"keep_weekly"`
	KeepMonthly int `json:"keep_monthly"`
}

// DefaultRetention applies when a target declares none: the last few
// snapshots whatever their age (pre-deploy backups of a busy day), then a
// week of dailies, a month of weeklies and half a year of monthlies.
var DefaultRetention = Retention{KeepLast: 5, KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 6}

type HealthCheck struct {
	Command         string `json:"command,omitempty"`
	URL             string `json:"url,omitempty"`
	TimeoutSeconds  int    `json:"timeout_seconds"`
	Retries         int    `json:"retries"`
	IntervalSeconds int    `json:"interval_seconds"`
}

const (
	defaultConfirmTimeout = 300
	minConfirmTimeout     = 30
	maxConfirmTimeout     = 3600
	// confirmMargin is what must remain of the confirm window after the
	// worst-case health check, for the activation itself and the commit.
	confirmMargin = 30
)

var (
	targetNameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)
	flakeAttrRE  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,127}$`)
	dbNameRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	unitRE       = regexp.MustCompile(`^[A-Za-z0-9:_.@\\-]{1,200}$`)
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

// ParseDeclaration parses and validates a galactus.json. Unknown fields,
// wrong types and unsafe values are errors that name the offending path.
func ParseDeclaration(data []byte) (Declaration, error) {
	d, err := parseDeclaration(data)
	return d, invalid(err)
}

func parseDeclaration(data []byte) (Declaration, error) {
	e := &declError{}
	d := Declaration{Targets: map[string]TargetDecl{}}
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
	top := e.object("", raw, "version", "targets", "cluster")
	if top == nil {
		return d, e
	}
	if _, ok := top["version"]; !ok {
		e.add("version", "is required; the current format is 1")
	} else if d.Version = e.num("", top, "version", 0, 0, 1<<30); d.Version != 1 {
		e.add("version", "unsupported value %d; the current format is 1", d.Version)
	}
	if raw, ok := top["cluster"]; ok {
		d.Cluster = e.cluster(raw)
	}
	rawTargets, ok := top["targets"]
	if !ok && d.Cluster != nil {
		// A project may run in the cluster only.
	} else if !ok {
		e.add("targets", "is required: an object with one entry per deployment target name")
	} else {
		var targets map[string]json.RawMessage
		if err := json.Unmarshal(rawTargets, &targets); err != nil || targets == nil {
			e.add("targets", "must be an object keyed by target name, got %s", jsonKind(rawTargets))
		}
		for _, name := range sortedKeys(targets) {
			where := "targets." + name
			if !targetNameRE.MatchString(name) {
				e.add(where, "target names are lowercase letters, digits and dashes, like the names registered in Galactus")
				continue
			}
			d.Targets[name] = e.target(where, targets[name])
		}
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

func (e *declError) target(where string, raw json.RawMessage) TargetDecl {
	var t TargetDecl
	m := e.object(where, raw, "flake_attr", "state", "backup", "health_check",
		"pre_activate", "post_activate", "confirm_timeout_seconds", "public_hostnames")
	if m == nil {
		return t
	}
	t.FlakeAttr = e.str(where, m, "flake_attr")
	if _, ok := m["flake_attr"]; ok && !flakeAttrRE.MatchString(t.FlakeAttr) {
		e.add(join(where, "flake_attr"), "%q is not a nixosConfigurations attribute name (letters, digits, _ and -)", t.FlakeAttr)
	}
	if raw, ok := m["state"]; ok {
		t.State = e.state(join(where, "state"), raw)
	}
	t.Backup.Retention = DefaultRetention
	if raw, ok := m["backup"]; ok {
		w := join(where, "backup")
		if bm := e.object(w, raw, "retention"); bm != nil {
			if raw, ok := bm["retention"]; ok {
				w := join(w, "retention")
				if rm := e.object(w, raw, "keep_last", "keep_daily", "keep_weekly", "keep_monthly"); rm != nil {
					r := Retention{
						KeepLast:    e.num(w, rm, "keep_last", 0, 0, 10000),
						KeepDaily:   e.num(w, rm, "keep_daily", 0, 0, 10000),
						KeepWeekly:  e.num(w, rm, "keep_weekly", 0, 0, 10000),
						KeepMonthly: e.num(w, rm, "keep_monthly", 0, 0, 10000),
					}
					if r == (Retention{}) {
						e.add(w, "keeps nothing: set at least one of keep_last, keep_daily, keep_weekly, keep_monthly above 0")
					} else {
						t.Backup.Retention = r
					}
				}
			}
		}
	}
	if raw, ok := m["health_check"]; ok {
		t.HealthCheck = e.health(join(where, "health_check"), raw)
	}
	t.PreActivate = e.strs(where, m, "pre_activate")
	t.PostActivate = e.strs(where, m, "post_activate")
	for i, name := range e.strs(where, m, "public_hostnames") {
		// Fully qualified DNS names only: no IP addresses, no "localhost",
		// no single-label names that a resolver would complete locally.
		if !publicHostRE.MatchString(name) {
			e.add(fmt.Sprintf("%s.public_hostnames[%d]", where, i), "%q must be a fully qualified lowercase DNS name of the target, like \"app.example.org\" (no IP addresses, no ports, no localhost)", name)
			continue
		}
		t.PublicHostnames = append(t.PublicHostnames, name)
	}
	t.ConfirmTimeoutSeconds = e.num(where, m, "confirm_timeout_seconds", defaultConfirmTimeout, minConfirmTimeout, maxConfirmTimeout)
	if h := t.HealthCheck; h != nil {
		worst := h.Retries*h.TimeoutSeconds + (h.Retries-1)*h.IntervalSeconds
		if worst+confirmMargin > t.ConfirmTimeoutSeconds {
			e.add(join(where, "confirm_timeout_seconds"),
				"is %d but the health check can take %d seconds (retries x timeout + waits) and %d more are needed for the activation itself: raise it to at least %d or make the health check shorter",
				t.ConfirmTimeoutSeconds, worst, confirmMargin, worst+confirmMargin)
		}
	}
	return t
}

// forbiddenDirs are never persistent project data: backing them up is useless
// and restoring over them would break the system.
var forbiddenDirs = []string{"/nix", "/proc", "/sys", "/dev", "/run", "/tmp", "/boot", "/etc", "/bin", "/usr", remoteBase}

func (e *declError) state(where string, raw json.RawMessage) StateDecl {
	var s StateDecl
	m := e.object(where, raw, "directories", "databases", "services")
	if m == nil {
		return s
	}
	seen := map[string]bool{}
	for i, d := range e.strs(where, m, "directories") {
		w := fmt.Sprintf("%s.directories[%d]", where, i)
		switch {
		case d == "":
			continue
		case !strings.HasPrefix(d, "/"):
			e.add(w, "%q must be an absolute path on the target", d)
		case path.Clean(d) != d:
			e.add(w, "%q must be a clean path without \"..\", \".\", double or trailing slashes (did you mean %q?)", d, path.Clean(d))
		case d == "/":
			e.add(w, "the root directory cannot be declared as project state; list the data directories")
		case strings.ContainsAny(d, "\n\r\x00"):
			e.add(w, "must not contain line breaks")
		case seen[d]:
			e.add(w, "%q is listed twice", d)
		default:
			bad := false
			for _, f := range forbiddenDirs {
				if d == f || strings.HasPrefix(d, f+"/") {
					e.add(w, "%q is under %s, which is not project data and is never backed up or restored", d, f)
					bad = true
					break
				}
			}
			if !bad {
				seen[d] = true
				s.Directories = append(s.Directories, d)
			}
		}
	}
	if raw, ok := m["databases"]; ok {
		var list []json.RawMessage
		if err := json.Unmarshal(raw, &list); err != nil {
			e.add(join(where, "databases"), "must be a list of objects, got %s", jsonKind(raw))
		}
		names := map[string]bool{}
		for i, raw := range list {
			w := fmt.Sprintf("%s.databases[%d]", where, i)
			dm := e.object(w, raw, "name", "dump", "restore")
			if dm == nil {
				continue
			}
			db := Database{Name: e.str(w, dm, "name"), Dump: e.str(w, dm, "dump"), Restore: e.str(w, dm, "restore")}
			ok := true
			if !dbNameRE.MatchString(db.Name) {
				e.add(join(w, "name"), "is required: lowercase letters, digits, _ and - (it names the dump file inside the backup)")
				ok = false
			} else if names[db.Name] {
				e.add(join(w, "name"), "%q is used twice", db.Name)
				ok = false
			}
			if strings.TrimSpace(db.Dump) == "" || strings.IndexByte(db.Dump, 0) >= 0 {
				e.add(join(w, "dump"), "is required: a shell command that writes a consistent dump to standard output, e.g. \"runuser -u postgres -- pg_dump -Fc app\"")
				ok = false
			}
			if strings.TrimSpace(db.Restore) == "" || strings.IndexByte(db.Restore, 0) >= 0 {
				e.add(join(w, "restore"), "is required: a shell command that reads that dump from standard input, e.g. \"runuser -u postgres -- pg_restore --clean --if-exists -d app\"")
				ok = false
			}
			if ok {
				names[db.Name] = true
				s.Databases = append(s.Databases, db)
			}
		}
	}
	for i, u := range e.strs(where, m, "services") {
		w := fmt.Sprintf("%s.services[%d]", where, i)
		if !unitRE.MatchString(u) || strings.HasPrefix(u, "-") {
			e.add(w, "%q is not a systemd unit name", u)
			continue
		}
		if !strings.Contains(u, ".") {
			u += ".service"
		}
		s.Services = append(s.Services, u)
	}
	return s
}

func (e *declError) health(where string, raw json.RawMessage) *HealthCheck {
	m := e.object(where, raw, "command", "url", "timeout_seconds", "retries", "interval_seconds")
	if m == nil {
		return nil
	}
	h := &HealthCheck{
		Command:         e.str(where, m, "command"),
		URL:             e.str(where, m, "url"),
		TimeoutSeconds:  e.num(where, m, "timeout_seconds", 10, 1, 300),
		Retries:         e.num(where, m, "retries", 5, 1, 60),
		IntervalSeconds: e.num(where, m, "interval_seconds", 3, 0, 60),
	}
	hasCmd, hasURL := strings.TrimSpace(h.Command) != "", strings.TrimSpace(h.URL) != ""
	switch {
	case hasCmd && hasURL:
		e.add(where, "set either command (run on the target) or url (fetched from the control plane), not both")
	case !hasCmd && !hasURL:
		e.add(where, "needs a command (run on the target as root, healthy when it exits 0) or a url (fetched from the control plane, healthy on a 2xx answer)")
	case hasURL:
		u, err := url.Parse(h.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			e.add(join(where, "url"), "%q must be an absolute http:// or https:// URL", h.URL)
		}
	case strings.IndexByte(h.Command, 0) >= 0:
		e.add(join(where, "command"), "must not contain a NUL byte")
	}
	return h
}

// forTarget selects the declaration of one target. found is false when the
// project has a declaration file that does not mention the target.
func (d Declaration) forTarget(name string) (t TargetDecl, found bool) {
	t, found = d.Targets[name]
	return
}

// defaultTargetDecl is used by projects without a declaration file.
func defaultTargetDecl() TargetDecl {
	return TargetDecl{
		Backup:                BackupDecl{Retention: DefaultRetention},
		ConfirmTimeoutSeconds: defaultConfirmTimeout,
	}
}
