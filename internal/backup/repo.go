package backup

import (
	"crypto/rand"
	"encoding/base32"
	"fmt"
	"maps"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{core.ErrInvalid}, args...)...)
}

// envKeys are the variables with credentials that restic may be given. They
// are listed one by one because others make restic, or a library in it, run a
// program (RESTIC_PASSWORD_COMMAND, AWS_SHARED_CREDENTIALS_FILE, LD_PRELOAD)
// and restic runs as root, here and on the servers.
var envKeys = map[string][]string{
	"s3":    {"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_DEFAULT_REGION"},
	"rest":  {"RESTIC_REST_USERNAME", "RESTIC_REST_PASSWORD"},
	"b2":    {"B2_ACCOUNT_ID", "B2_ACCOUNT_KEY"},
	"azure": {"AZURE_ACCOUNT_NAME", "AZURE_ACCOUNT_KEY", "AZURE_ACCOUNT_SAS", "AZURE_ENDPOINT_SUFFIX"},
	"sftp":  {},
	"local": {},
}

// repository is an address taken apart, to compare it with others.
type repository struct {
	scheme string
	// base is the server, or the bucket where that is the outermost part.
	base string
	path string
	// secret: the address has a password in it.
	secret bool
}

var (
	// Neither may begin with a dash: ssh would take it for an option.
	sshHostRE = regexp.MustCompile(`^[A-Za-z0-9\[][A-Za-z0-9._:\[\]-]*$`)
	sshUserRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+-]*$`)
)

// bucketInHost is an address of Amazon S3 as its console shows it, with the
// bucket in the name of the server. Access points, VPC endpoints and the like
// are servers of their own and do not match.
var bucketInHost = regexp.MustCompile(`^(s3:(?://|https?://)?)([a-z0-9][a-z0-9.-]*)\.(s3(?:\.dualstack)?(?:[.-][a-z]+(?:-[a-z]+)+-[0-9]+)?\.amazonaws\.com(?:\.cn)?)(:[0-9]+)?(/.*)?$`)

// resticAddress is the address in the form restic understands. restic takes
// the first part of the path for the bucket, always: with the bucket in the
// server's name it asks for the wrong one, and a folder of that name answers
// with nothing, which restic reports as "EOF". Both forms name the same place.
func resticAddress(s string) string {
	return bucketInHost.ReplaceAllString(strings.TrimSpace(s), "${1}${3}${4}/${2}${5}")
}

func parseRepository(s string) (repository, error) {
	s = resticAddress(s)
	var r repository
	if s == "" {
		return r, invalidf("the address of the repository is missing")
	}
	if len(s) > 1024 || strings.ContainsFunc(s, func(c rune) bool { return c <= ' ' || c == 0x7f }) {
		return r, invalidf("the address of a repository has no spaces or line breaks")
	}
	clean := func(p string) string { return strings.Trim(path.Clean("/"+p), "/") }
	if strings.HasPrefix(s, "/") {
		return repository{scheme: "local", path: clean(s)}, nil
	}
	scheme, rest, ok := strings.Cut(s, ":")
	if !ok || rest == "" {
		return r, invalidf("%q is not the address of a restic repository, such as s3:https://s3.example.org/bucket", s)
	}
	r.scheme = scheme
	web := func(raw string) error {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
			// The error of url.Parse would repeat a password.
			return invalidf("the address of the repository is not understood")
		}
		_, r.secret = u.User.Password()
		host := strings.ToLower(u.Host)
		if h, port, err := net.SplitHostPort(host); err == nil && (u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80") {
			host = h
		}
		r.base, r.path = host, clean(u.Path)
		if n := u.User.Username(); n != "" && scheme == "rest" {
			r.base = n + "@" + r.base
		}
		return nil
	}
	switch scheme {
	case "local":
		if !strings.HasPrefix(rest, "/") {
			return r, invalidf("a directory is given with its full path")
		}
		r.path = clean(rest)
	case "s3":
		if strings.HasPrefix(rest, "//") {
			rest = strings.TrimPrefix(rest, "//")
		}
		if !strings.Contains(rest, "://") {
			rest = "https://" + rest
		}
		if err := web(rest); err != nil {
			return r, err
		}
		if r.path == "" {
			return r, invalidf("the address of the repository names no bucket")
		}
	case "rest":
		if err := web(rest); err != nil {
			return r, err
		}
	case "b2", "azure":
		bucket, p, _ := strings.Cut(rest, ":")
		r.base, r.path = bucket, clean(p)
	case "sftp":
		var user, host, p string
		if raw, ok := strings.CutPrefix(rest, "//"); ok {
			u, err := url.Parse("sftp://" + raw)
			if err != nil || u.Host == "" {
				return r, invalidf("the address of the repository is not understood")
			}
			_, r.secret = u.User.Password()
			user, host, p = u.User.Username(), strings.TrimSuffix(u.Host, ":22"), strings.TrimPrefix(u.Path, "/")
		} else {
			at, dir, ok := strings.Cut(rest, ":")
			if !ok || dir == "" {
				return r, invalidf("an sftp repository is sftp:user@host:/directory")
			}
			host, p = at, dir
			if i := strings.LastIndex(at, "@"); i >= 0 {
				user, host = at[:i], at[i+1:]
			}
		}
		if !sshHostRE.MatchString(host) || user != "" && !sshUserRE.MatchString(user) {
			return r, invalidf("the user or the server in the address of the repository is not understood")
		}
		r.base, r.path = user+"@"+strings.ToLower(host), clean(p)
	default:
		return r, invalidf("the storage %q cannot be set up here; s3, sftp, rest, b2 and azure can", scheme)
	}
	if r.base == "" && scheme != "local" {
		return r, invalidf("the address of the repository is not complete")
	}
	return r, nil
}

// overlap reports whether two addresses are one repository, or one lies
// inside the other. Addresses it does not understand are compared as text.
func overlap(a, b string) bool {
	text := func(s string) string { return strings.TrimRight(strings.TrimSpace(s), "/") }
	if text(a) == text(b) {
		return true
	}
	x, errA := parseRepository(a)
	y, errB := parseRepository(b)
	if errA != nil || errB != nil || x.scheme != y.scheme || x.base != y.base {
		return false
	}
	within := func(p, q string) bool { return p == q || q == "" || strings.HasPrefix(p, q+"/") }
	return within(x.path, y.path) || within(y.path, x.path)
}

var urlPassword = regexp.MustCompile(`(://[^/@:\s]*):[^/\s]*@`)

// hidePassword takes the password out of an address from the configuration.
func hidePassword(repo string) string { return urlPassword.ReplaceAllString(repo, "$1:***@") }

// checkRepository accepts an address entered in the console.
func checkRepository(repo string, allowLocal bool) (repository, error) {
	r, err := parseRepository(repo)
	if err != nil {
		return r, err
	}
	if r.secret {
		return r, invalidf("leave the password out of the address and enter it below it, where it is not shown again")
	}
	if r.scheme == "local" && !allowLocal {
		return r, invalidf("a directory is lost together with the server it is on. Use a storage elsewhere; a disk that is mounted there can be set in the NixOS configuration")
	}
	return r, nil
}

// checkEnv accepts access keys entered in the console. Errors name a key,
// never its value.
func checkEnv(scheme string, env map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(env)) {
		v := strings.TrimSpace(env[k])
		switch {
		case v == "":
			continue
		case !slices.Contains(envKeys[scheme], k):
			return nil, invalidf("%.60q is not an access key of this kind of storage (%s)", k, strings.Join(envKeys[scheme], ", "))
		case len(v) > 4096 || strings.ContainsFunc(v, func(c rune) bool { return c < ' ' || c == 0x7f }):
			return nil, invalidf("%s is not one line of text", k)
		}
		out[k] = v
	}
	return out, nil
}

func checkPassword(p string) error {
	if len(p) > 1024 || strings.ContainsFunc(p, func(c rune) bool { return c < ' ' || c == 0x7f }) {
		return invalidf("the password is not one line of text")
	}
	return nil
}

// makePassword is 160 random bits in groups that can be copied by hand.
func makePassword() string {
	b := make([]byte, 20)
	rand.Read(b)
	s := strings.ToLower(base32.StdEncoding.EncodeToString(b))
	var groups []string
	for g := range slices.Chunk([]byte(s), 4) {
		groups = append(groups, string(g))
	}
	return strings.Join(groups, "-")
}

func envList(env map[string]string) [][2]string {
	var out [][2]string
	for _, k := range slices.Sorted(maps.Keys(env)) {
		out = append(out, [2]string{k, env[k]})
	}
	return out
}
