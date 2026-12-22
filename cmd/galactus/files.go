package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/proto"
)

// ---------------------------------------------------------------- fetch

const fetchUsage = `usage: galactus fetch [--on NODE] REMOTE_PATH [LOCAL_PATH]

Copies a file or a whole directory that a job created from a machine back
into your sandbox. Files a job writes stay in the workspace on the machine
that ran it; this is how you get a built binary, a coverage report or test
output to look at, attach (galactus artifact) or commit.

REMOTE_PATH is relative to the current directory, exactly as the job saw
it. It is read from the machine that ran this session's latest job, or from
--on NODE: each machine has its own workspace, so name the one whose job
made the file (galactus jobs shows which).

LOCAL_PATH defaults to REMOTE_PATH: the copy lands where the job wrote the
original (fetch dist/app gives ./dist/app). A directory
is copied with everything in it, into LOCAL_PATH. Existing files are
overwritten. Without LOCAL_PATH galactus refuses to write outside the git
working tree; give LOCAL_PATH to put the copy anywhere (e.g. /tmp/out).
Fetched files in the working tree are ordinary untracked files: keep build
outputs out of your commits.

Prints the local path on stdout and the size on stderr. Exit code 1 when
REMOTE_PATH does not exist on that machine; 75 when the machine cannot take
the request now. For a single file to a pipe, this does the same:
  galactus run -q --on NODE -- cat build/app > app

Examples:
  galactus run -- make dist && galactus fetch dist/app
  galactus fetch --on workstation coverage/ /tmp/coverage
`

func (a *app) cmdFetch(args []string) int {
	fs := a.flags("fetch", fetchUsage)
	node := fs.String("on", "", "read from this machine: `NODE` name or ID (default: where the latest job ran)")
	quiet := fs.Bool("q", false, "no progress lines on stderr")
	queueTimeout := fs.Duration("queue-timeout", 0, "give up with exit 75 if the machine is not free after this long")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if len(pos) < 1 || len(pos) > 2 {
		return fs.usageErr("want REMOTE_PATH and optionally LOCAL_PATH")
	}
	remote := path.Clean(filepath.ToSlash(pos[0]))
	if path.IsAbs(remote) || strings.HasPrefix(pos[0], "~") {
		return fs.usageErr("REMOTE_PATH %q must be relative to the current directory: the workspace on the machine mirrors your working tree, not its file system", pos[0])
	}
	cwd, err := a.getwd()
	if err != nil {
		return a.fail(fmt.Errorf("cannot determine the current directory: %v", err))
	}
	base := path.Base(remote)
	local := ""
	switch {
	case len(pos) == 2:
		local = pos[1]
	case base == "." || base == "..":
		return fs.usageErr("give a LOCAL_PATH to say where %q should go", pos[0])
	default:
		// The same place as on the machine. Anything else needs saying.
		local = filepath.FromSlash(remote)
		root := gitRoot(cwd)
		rel, err := filepath.Rel(root, filepath.Join(cwd, local))
		if root == "" || err != nil || !filepath.IsLocal(rel) {
			return fs.usageErr("%s is not inside the git working tree; give a LOCAL_PATH to say where the copy should go", filepath.Join(cwd, local))
		}
	}
	if !filepath.IsAbs(local) {
		local = filepath.Join(cwd, local)
	}

	c, code, ok := a.connect()
	if !ok {
		return code
	}
	if *node == "" {
		var jobs []wire.JobInfo
		if err := c.do(context.Background(), "GET", wire.PathJobs, nil, nil, &jobs); err != nil {
			return a.fail(err)
		}
		for i := len(jobs) - 1; i >= 0 && *node == ""; i-- {
			if jobs[i].NodeName != "" {
				*node = jobs[i].NodeName
			} else {
				*node = jobs[i].NodeID
			}
		}
		if *node == "" {
			fmt.Fprintln(a.stderr, "galactus fetch: this session has not run a job yet, so there is no machine to fetch from. Run the job that creates the file first, or name the machine with --on NODE")
			return wire.ExitUsage
		}
	}

	// tar is on every supported platform (bsdtar ships with Windows), needs
	// no shell, and carries a file and a directory alike.
	req := wire.RunRequest{
		Argv:      []string{"tar", "-cf", "-", "-C", path.Dir(remote), "./" + base},
		Cwd:       cwd,
		GitRel:    gitRelative(cwd),
		Toolchain: proto.ToolchainNone,
	}
	req.Needs.Node = *node
	if *queueTimeout > 0 {
		req.QueueTimeoutMS = max(queueTimeout.Milliseconds(), 1)
	}
	pr, pw := io.Pipe()
	var tarErr bytes.Buffer
	r := &runner{a: a, stdout: pw, stderr: &tarErr, errlog: a.stderr, quiet: *quiet}
	sigs, stop := a.signals()
	defer stop()
	r.sigs = sigs

	type result struct {
		res extracted
		err error
	}
	done2 := make(chan result, 1)
	go func() {
		res, err := extract(pr, base, local)
		// Keep reading so the run is never blocked on a stream nobody wants.
		io.Copy(io.Discard, pr)
		done2 <- result{res, err}
	}()
	code = r.run(c, req)
	pw.Close()
	got := <-done2

	if r.end != endExit {
		return code
	}
	if code != 0 {
		msg := oneLine(tarErr.String())
		fmt.Fprintf(a.stderr, "galactus fetch: could not read %s on %s: %s\n", remote, r.node, orDash(msg))
		fmt.Fprintf(a.stderr, "galactus fetch: paths are relative to the current directory, and a file exists only on the machine whose job created it (galactus jobs shows which; choose with --on)\n")
		return wire.ExitNotFound
	}
	if got.err != nil {
		return a.fail(fmt.Errorf("fetch: %v", got.err))
	}
	res := got.res
	what := "1 file"
	if res.dir {
		what = fmt.Sprintf("directory with %d file(s)", res.files)
	}
	note := ""
	if res.skipped > 0 {
		note = fmt.Sprintf("; skipped %d entries that are neither files, directories nor links, or point outside", res.skipped)
	}
	fmt.Fprintf(a.stderr, "galactus: fetched %s from %s: %s, %s%s\n", remote, r.node, what, wire.FormatBytes(uint64(res.bytes)), note)
	fmt.Fprintln(a.stdout, res.path)
	return 0
}

type extracted struct {
	path    string
	dir     bool
	files   int
	bytes   int64
	skipped int
}

// extract unpacks the tar stream of one file or one directory named base
// into local. Entries are written through an os.Root, so nothing in the
// archive, links included, can place a file outside local.
func extract(r io.Reader, base, local string) (extracted, error) {
	res := extracted{path: local}
	tr := tar.NewReader(r)
	var root *os.Root
	defer func() {
		if root != nil {
			root.Close()
		}
	}()
	first := true
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if first {
				return res, errors.New("the machine did not send an archive (see its message above)")
			}
			return res, fmt.Errorf("the archive from the machine is damaged: %v", err)
		}
		name := path.Clean(strings.TrimPrefix(filepath.ToSlash(hdr.Name), "./"))
		rel, inside := "", name == base
		if after, ok := strings.CutPrefix(name, base+"/"); ok {
			rel, inside = after, true
		}
		if !inside {
			res.skipped++
			continue
		}
		if first {
			first = false
			switch hdr.Typeflag {
			case tar.TypeReg:
				// A single file. An existing directory as destination
				// takes it under its own name.
				if fi, err := os.Stat(local); err == nil && fi.IsDir() {
					local = filepath.Join(local, base)
					res.path = local
				}
				if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
					return res, err
				}
				f, err := os.OpenFile(local, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, fileMode(hdr))
				if err != nil {
					return res, err
				}
				n, err := io.Copy(f, tr)
				if cerr := f.Close(); err == nil {
					err = cerr
				}
				res.files, res.bytes = 1, n
				if err != nil {
					return res, err
				}
				continue
			case tar.TypeDir:
				res.dir = true
				if err := os.MkdirAll(local, 0o755); err != nil {
					return res, err
				}
				if root, err = os.OpenRoot(local); err != nil {
					return res, err
				}
				continue
			default:
				return res, fmt.Errorf("%s is neither a file nor a directory on the machine", base)
			}
		}
		if root == nil || rel == "" || !filepath.IsLocal(filepath.FromSlash(rel)) {
			res.skipped++
			continue
		}
		rel = filepath.FromSlash(rel)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(rel, 0o755); escapes(err) {
				res.skipped++
			} else if err != nil {
				return res, err
			}
		case tar.TypeReg:
			if err := root.MkdirAll(filepath.Dir(rel), 0o755); escapes(err) {
				res.skipped++
				continue
			} else if err != nil {
				return res, err
			}
			f, err := root.OpenFile(rel, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, fileMode(hdr))
			if err != nil {
				return res, err
			}
			n, err := io.Copy(f, tr)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			res.files++
			res.bytes += n
			if err != nil {
				return res, err
			}
		case tar.TypeSymlink:
			if err := root.MkdirAll(filepath.Dir(rel), 0o755); escapes(err) {
				res.skipped++
				continue
			} else if err != nil {
				return res, err
			}
			_ = root.Remove(rel)
			if err := root.Symlink(hdr.Linkname, rel); err != nil {
				res.skipped++
			}
		default:
			res.skipped++
		}
	}
	if first {
		return res, errors.New("the machine sent an empty archive")
	}
	return res, nil
}

func fileMode(hdr *tar.Header) os.FileMode {
	m := os.FileMode(hdr.Mode).Perm() &^ 0o022
	if m&0o400 == 0 {
		m |= 0o600
	}
	return m
}

// ---------------------------------------------------------------- artifacts

const artifactUsage = `usage: galactus artifact PATH [--name NAME] [--json]
       galactus artifact --delete NAME

Hands a file to the user: it is stored on the control plane and appears for
download next to this session in the web app. Use it for what the user
should try or read but which does not belong in the repository: a built
binary or installer, a report, a recording, a log.

PATH is a regular file in your sandbox. A file a job created on a machine
has to be brought here first (galactus fetch). To hand over a directory,
pack it: tar -czf out.tgz dir. NAME is the download name (default: the file
name): letters, digits and . _ + - only, starting with a letter or digit,
not ending in a dot, at most 128 characters, no device names like con.
Storing under a name that exists replaces that artifact, so rebuilding and
running this again is fine. --delete removes one you no longer want shown.

There are limits per file, per session (size and count; galactus doctor
shows them); a file over them is refused with the numbers (exit 2). When the
control plane's store as a whole is full, the oldest artifacts of all
sessions are removed to make room, and galactus says which. Tell the user in
your final message which artifact is what.

Example:
  galactus run -- make dist && galactus fetch dist/app-linux-amd64
  galactus artifact dist/app-linux-amd64 --name app-v1.2-linux-amd64
`

func (a *app) cmdArtifact(args []string) int {
	fs := a.flags("artifact", artifactUsage)
	name := fs.String("name", "", "download `NAME` (default: the file name)")
	del := fs.String("delete", "", "remove the artifact `NAME` of this session")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, code, done := fs.parse(args, true)
	if done {
		return code
	}
	if *del != "" {
		if len(pos) > 0 || *name != "" {
			return fs.usageErr("--delete takes only the artifact name")
		}
		c, code, ok := a.connect()
		if !ok {
			return code
		}
		var art wire.Artifact
		if err := c.do(context.Background(), "DELETE", pathFor(wire.PathArtifact, *del), nil, nil, &art); err != nil {
			return a.fail(err)
		}
		if *asJSON {
			return a.printJSON(art)
		}
		fmt.Fprintf(a.stdout, "deleted artifact %s\n", art.Name)
		return 0
	}
	if len(pos) != 1 {
		return fs.usageErr("want exactly one file")
	}
	p := pos[0]
	if !filepath.IsAbs(p) {
		cwd, err := a.getwd()
		if err != nil {
			return a.fail(fmt.Errorf("cannot determine the current directory: %v", err))
		}
		p = filepath.Join(cwd, p)
	}
	f, err := os.Open(p)
	if err != nil {
		fmt.Fprintf(a.stderr, "galactus artifact: %v. The file must be in your sandbox; one a job created on a machine has to be fetched first (galactus fetch)\n", err)
		return wire.ExitNotFound
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return a.fail(err)
	}
	if !fi.Mode().IsRegular() {
		return fs.usageErr("%s is not a regular file; pack a directory first: tar -czf out.tgz %s", pos[0], pos[0])
	}
	if *name == "" {
		*name = filepath.Base(p)
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var art wire.Artifact
	if err := c.upload(context.Background(), wire.PathArtifacts, url.Values{"name": {*name}}, f, fi.Size(), &art); err != nil {
		return a.fail(err)
	}
	if len(art.Evicted) > 0 {
		fmt.Fprintf(a.stderr, "galactus: the control plane's artifact store was full; removed the oldest: %s\n", strings.Join(art.Evicted, ", "))
	}
	if *asJSON {
		return a.printJSON(art)
	}
	fmt.Fprintf(a.stdout, "stored artifact %s (%s, sha256 %s); the user can download it from this session's page\n", art.Name, wire.FormatBytes(uint64(art.Size)), art.SHA256)
	return 0
}

const artifactsUsage = `usage: galactus artifacts [--json]

Lists the files this session handed to the user with "galactus artifact":
name, size, age and SHA-256.
`

func (a *app) cmdArtifacts(args []string) int {
	fs := a.flags("artifacts", artifactsUsage)
	asJSON := fs.Bool("json", false, "print JSON")
	if code, done := fs.noArgs(args); done {
		return code
	}
	c, code, ok := a.connect()
	if !ok {
		return code
	}
	var as []wire.Artifact
	if err := c.do(context.Background(), "GET", wire.PathArtifacts, nil, nil, &as); err != nil {
		return a.fail(err)
	}
	if *asJSON {
		return a.printJSON(as)
	}
	if len(as) == 0 {
		fmt.Fprintln(a.stdout, "no artifacts in this session")
		return 0
	}
	now := time.Now()
	tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ARTIFACT\tSIZE\tSTORED\tSHA256")
	for _, x := range as {
		fmt.Fprintf(tw, "%s\t%s\t%s ago\t%s\n", x.Name, wire.FormatBytes(uint64(x.Size)), ago(now.Sub(x.CreatedAt)), x.SHA256)
	}
	tw.Flush()
	return 0
}

// escapes reports an os.Root refusal: the entry would be written through a
// link that leads out of the destination. The archive comes from a job, so
// such an entry is dropped rather than trusted.
func escapes(err error) bool {
	return err != nil && strings.Contains(err.Error(), "path escapes")
}
