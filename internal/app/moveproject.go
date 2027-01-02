package app

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/core"
)

// A project in one file, to take it to another Galactus: a tar archive with
//
//	project.json   settings, ideas, open questions (exported)
//	code.bundle    a git bundle of all branches
//	files/<n>      what is attached to them, numbered in project.json
//
// project.json comes first and nothing is compressed, so that the console can
// show what is in a file before it is uploaded. Secrets, accounts and
// conversations are not in it.

const (
	exportFormat = 1

	manifestName = "project.json"
	bundleName   = "code.bundle"

	// The most a file that is imported may have. The API bounds its size.
	maxManifest = 64 << 20
	maxItems    = 20000

	// importedSession starts the session of an idea that was worked on in
	// another Galactus: there is none of that name here.
	importedSession = "imported-"

	nsImporting  = "app.importing" // ID of a project -> App.boot
	movingPrefix = ".moving-"      // of folders in the data directory
)

type exported struct {
	Format     int       `json:"format"`
	Galactus   string    `json:"galactus"` // the version that wrote it
	ExportedAt time.Time `json:"exported_at"`
	Project    struct {
		Name          string         `json:"name"`
		GitHubRepo    string         `json:"github_repo"`
		DefaultBranch string         `json:"default_branch"`
		DefaultAgent  core.AgentKind `json:"default_agent"`
		AITraces      string         `json:"ai_traces"`
		Audience      string         `json:"audience"`
		Delivery      string         `json:"delivery"`
		AutoPush      string         `json:"auto_push"`
		StandIn       string         `json:"stand_in"`
		Isolated      bool           `json:"isolated"`
		// Pinned: it worked with one certain account, which has no meaning
		// elsewhere.
		Pinned bool `json:"pinned"`
	} `json:"project"`
	Branches  []string           `json:"branches"`
	Ideas     []exportedIdea     `json:"ideas"`
	Questions []exportedQuestion `json:"questions"`
	// LeftOut is for whoever reads the file, and the console.
	LeftOut core.ProjectExport `json:"left_out"`
}

type exportedIdea struct {
	Text      string         `json:"text"`
	Source    string         `json:"source"`
	Reason    string         `json:"reason,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	Hold      bool           `json:"hold,omitempty"`
	Priority  core.Priority  `json:"priority,omitempty"`
	Started   string         `json:"started,omitempty"` // the session that worked on it
	Done      bool           `json:"done,omitempty"`
	Files     []exportedFile `json:"files,omitempty"`
	// After are the places in the list of the ideas that come first.
	After []int `json:"after,omitempty"`
}

type exportedQuestion struct {
	Text        string         `json:"text"`
	Options     []string       `json:"options,omitempty"`
	OptionNotes []string       `json:"option_notes,omitempty"`
	Recommended string         `json:"recommended,omitempty"`
	Details     string         `json:"details,omitempty"`
	AskedAt     time.Time      `json:"asked_at"`
	Images      []exportedFile `json:"images,omitempty"`
}

type exportedFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	N    int    `json:"n"`
}

// ExportLook says what the file of a project would have. infra: with the names
// of clusters and secrets, which not everybody sees.
func (a *App) ExportLook(ctx context.Context, id string, infra bool) (core.ProjectExport, error) {
	_, _, look, err := a.gather(ctx, id, infra)
	return look, err
}

// gather collects all but the code. files are those of the manifest by number.
func (a *App) gather(ctx context.Context, id string, infra bool) (exported, []core.InFile, core.ProjectExport, error) {
	var m exported
	var files []core.InFile
	look := core.ProjectExport{Unsaved: []core.UnsavedSession{}, Secrets: []string{}, Clusters: []string{}}
	fail := func(err error) (exported, []core.InFile, core.ProjectExport, error) { return m, nil, look, err }

	p, err := a.Projects.Get(ctx, id)
	if err != nil {
		return fail(err)
	}
	m.Format, m.Galactus, m.ExportedAt = exportFormat, Version, time.Now().UTC().Truncate(time.Second)
	x := &m.Project
	x.Name, x.GitHubRepo, x.DefaultBranch, x.DefaultAgent, x.AITraces, x.Audience = p.Name, p.GitHubRepo, p.DefaultBranch, p.DefaultAgent, p.AITraces, p.Audience
	x.Delivery, x.AutoPush, x.StandIn, x.Isolated = p.Delivery, p.AutoPush, p.StandIn, p.Isolated
	x.Pinned = p.AccountID != ""

	sessions, err := a.Store.ListSessions(ctx, id)
	if err != nil {
		return fail(err)
	}
	title, next := map[string]string{}, map[string][]string{}
	for _, s := range sessions {
		title[s.ID] = s.Title
		if s.HandoffFrom != "" {
			next[s.HandoffFrom] = append(next[s.HandoffFrom], s.ID)
		}
	}
	look.Sessions = len(sessions)
	packed := map[string]bool{}
	if a.Sessions != nil {
		now, err := a.Sessions.List(ctx, id)
		if err != nil {
			return fail(err)
		}
		for _, s := range now {
			if s.Packed {
				packed[s.ID] = true
				look.Unsaved = append(look.Unsaved, core.UnsavedSession{SessionID: s.ID, Title: s.Title, Packed: true})
			}
		}
	}
	unsaved, err := a.Projects.UnsavedFiles(ctx, id)
	if err != nil {
		return fail(err)
	}
	for _, u := range unsaved {
		if packed[u.SessionID] {
			continue
		}
		look.Unsaved = append(look.Unsaved, core.UnsavedSession{SessionID: u.SessionID, Title: title[u.SessionID], Files: u.Files})
	}

	take := func(names []core.Attachment, open func(name string) (core.InFile, error)) []exportedFile {
		var out []exportedFile
		for _, n := range names {
			f, err := open(n.Name)
			if err != nil {
				continue // deleted long after its session
			}
			out = append(out, exportedFile{Name: n.Name, Size: n.Size, N: len(files)})
			files = append(files, f)
		}
		return out
	}
	ideas, err := a.Store.ListIdeas(ctx, id, false)
	if err != nil {
		return fail(err)
	}
	for _, i := range ideas {
		e := exportedIdea{Text: i.Text, Source: i.Source, Reason: i.Reason, CreatedAt: i.CreatedAt, Hold: i.Hold, Priority: i.Priority, Started: strings.TrimPrefix(i.SessionID, importedSession), Done: i.Done != ""}
		if i.SessionID != "" && !e.Done {
			line := []string{i.SessionID}
			for k := 0; k < len(line); k++ {
				for _, n := range next[line[k]] {
					if !slices.Contains(line, n) {
						line = append(line, n)
					}
				}
			}
			if e.Done, err = a.Projects.Handed(ctx, id, line...); err != nil {
				return fail(err)
			}
		}
		e.Files = take(i.Files, func(name string) (core.InFile, error) { return a.Attachments.IdeaFile(i.ID, name) })
		for _, id := range i.After {
			if k := slices.IndexFunc(ideas, func(o core.Idea) bool { return o.ID == id }); k >= 0 {
				e.After = append(e.After, k)
			}
		}
		m.Ideas = append(m.Ideas, e)
	}
	questions, err := a.Inbox.Open(ctx, id)
	if err != nil {
		return fail(err)
	}
	for _, q := range questions {
		m.Questions = append(m.Questions, exportedQuestion{Text: q.Text, Options: q.Options, OptionNotes: q.OptionNotes, Recommended: q.Recommended, Details: q.Details, AskedAt: q.AskedAt,
			Images: take(q.Images, func(name string) (core.InFile, error) { return a.Attachments.QuestionImage(q.ID, name) })})
	}
	look.Ideas, look.Questions = len(m.Ideas), len(m.Questions)

	var clusters []core.ClusterView
	if infra {
		if clusters, err = a.Deployments.Clusters(ctx); err != nil {
			return fail(err)
		}
	}
	for _, c := range clusters {
		if runs, err := a.Deployments.List(ctx, id, c.ID, 1); err != nil {
			return fail(err)
		} else if len(runs) > 0 {
			look.Clusters = append(look.Clusters, c.Name)
		}
		for _, s := range c.Secrets {
			if s.ProjectID == id && !slices.Contains(look.Secrets, s.Name) {
				look.Secrets = append(look.Secrets, s.Name)
			}
		}
	}
	m.LeftOut = look
	return m, files, look, nil
}

// ExportProject prepares the file of a project. write sends it; done has to be
// called in any case.
func (a *App) ExportProject(ctx context.Context, id string, infra bool) (name string, write func(io.Writer) error, done func(), err error) {
	if err := a.Disk.Refuse(ctx); err != nil {
		return "", nil, nil, err
	}
	dir, err := os.MkdirTemp(a.cfg.DataDir, movingPrefix)
	if err != nil {
		return "", nil, nil, err
	}
	done = func() { os.RemoveAll(dir) }
	defer func() {
		if err != nil {
			done()
		}
	}()
	m, files, _, err := a.gather(ctx, id, infra)
	if err != nil {
		return "", nil, nil, err
	}
	bundle := filepath.Join(dir, bundleName)
	if m.Branches, err = a.Projects.Bundle(ctx, id, bundle); err != nil {
		return "", nil, nil, err
	}
	p, err := a.Projects.Get(ctx, id)
	if err != nil {
		return "", nil, nil, err
	}
	m.Project.DefaultBranch = p.DefaultBranch
	write = func(w io.Writer) error {
		t := tar.NewWriter(w)
		put := func(name string, size int64, src io.Reader) error {
			if err := t.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: size, ModTime: m.ExportedAt, Format: tar.FormatPAX}); err != nil {
				return err
			}
			_, err := io.Copy(t, src)
			return err
		}
		b, err := json.MarshalIndent(m, "", " ")
		if err != nil {
			return err
		}
		if err := put(manifestName, int64(len(b)), bytes.NewReader(b)); err != nil {
			return err
		}
		f, err := os.Open(bundle)
		if err != nil {
			return err
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		if err := put(bundleName, fi.Size(), f); err != nil {
			return err
		}
		for n, in := range files {
			src, err := in.Open()
			if err != nil {
				return err
			}
			err = func() error {
				defer src.Close()
				f, ok := src.(interface{ Stat() (os.FileInfo, error) })
				if !ok {
					return fmt.Errorf("the size of the attached file %q is not known", in.Name)
				}
				fi, err := f.Stat()
				if err != nil {
					return err
				}
				return put("files/"+strconv.Itoa(n), fi.Size(), src)
			}()
			if err != nil {
				return err
			}
		}
		return t.Close()
	}
	return p.Slug + "-" + m.ExportedAt.Format("2006-01-02") + ".galactus.tar", write, done, nil
}

func badFile(format string, args ...any) error {
	return fmt.Errorf("%w: this is no usable export of a project: %s", core.ErrInvalid, fmt.Sprintf(format, args...))
}

// ImportProject makes a new project from a file. Nothing that is here already
// changes. The file is a user's, so nothing in it is taken as a path.
func (a *App) ImportProject(ctx context.Context, src io.Reader, in core.ImportProject) (core.ProjectImported, error) {
	var none core.ProjectImported
	if core.RequestID(ctx, "project") == "" {
		ctx = core.WithRequestKey(ctx, core.NewID())
	}
	id := core.RequestID(ctx, "project")
	if p, err := a.Projects.Get(ctx, id); err == nil {
		if _, err := a.Store.KVGet(ctx, nsImporting, id); errors.Is(err, core.ErrNotFound) {
			return core.ProjectImported{Project: p, Notes: []string{}}, nil // the first answer got lost
		}
		return none, fmt.Errorf("%w: this file is being imported already", core.ErrConflict)
	} else if !errors.Is(err, core.ErrNotFound) {
		return none, err
	}
	if err := a.Disk.Refuse(ctx); err != nil {
		return none, err
	}
	dir, err := os.MkdirTemp(a.cfg.DataDir, movingPrefix)
	if err != nil {
		return none, err
	}
	defer os.RemoveAll(dir)
	m, err := a.unpack(ctx, src, dir)
	if err != nil {
		return none, err
	}
	// It is complete now and does not depend on the page any more.
	ctx = context.WithoutCancel(ctx)

	out := core.ProjectImported{Notes: []string{}}
	note := func(format string, args ...any) { out.Notes = append(out.Notes, fmt.Sprintf(format, args...)) }
	x := m.Project
	if x.Isolated && len(in.Accounts) == 0 {
		return none, fmt.Errorf("%w: only certain accounts may work on this project. Choose which of yours", core.ErrInvalid)
	}
	name, err := core.ProjectName(cmp.Or(strings.TrimSpace(in.Name), x.Name))
	if err != nil {
		return none, err
	}
	// Agents read it. The ideas are judged when they go to one.
	if err := a.Sessions.Screen(ctx, core.GuardProject, "", "", name); err != nil {
		return none, err
	}
	create := core.CreateProject{Name: name, DefaultAgent: x.DefaultAgent, AITraces: x.AITraces, Audience: x.Audience,
		Delivery: x.Delivery, AutoPush: x.AutoPush, StandIn: x.StandIn, Isolated: x.Isolated}
	if x.Isolated {
		create.Accounts = in.Accounts
	}
	if known, err := a.Projects.Audiences(ctx); err == nil && create.Audience != "" && !slices.ContainsFunc(known, func(p core.AudienceProfile) bool { return p.ID == create.Audience }) {
		note("The audience %q does not exist here, so the default one is set.", create.Audience)
		create.Audience = ""
	}
	if err := a.Store.KVPut(ctx, nsImporting, id, []byte(a.boot)); err != nil {
		return none, err
	}
	out.Project, err = a.Projects.CreateFromBundle(ctx, create, filepath.Join(dir, bundleName), x.DefaultBranch)
	if err != nil {
		return none, errors.Join(err, a.Store.KVDelete(ctx, nsImporting, id))
	}
	held, err := a.importItems(ctx, id, dir, m)
	if err != nil {
		if _, drop := a.DeleteProject(ctx, id); drop != nil {
			a.log.Error("an import that failed left a project, which is deleted at the next start", "project", id, "error", drop)
			return none, err
		}
		return none, errors.Join(err, a.Store.KVDelete(ctx, nsImporting, id))
	}
	if err := a.Store.KVDelete(ctx, nsImporting, id); err != nil {
		return none, err
	}
	out.Ideas, out.Questions = len(m.Ideas), len(m.Questions)
	if in.Start {
		for _, idea := range held {
			if err := a.Inbox.HoldIdea(ctx, idea, false); err != nil {
				a.log.Warn("an imported idea stays kept for later", "idea", idea, "error", err)
			}
		}
	} else if len(held) > 0 {
		note("%d idea(s) are kept for later, so that nothing starts by itself. Let each one start under Ideas.", len(held))
	}

	switch {
	case x.GitHubRepo == "":
	case !in.Link:
		note("It is not linked to a GitHub repository. It was %s; its settings can link it.", x.GitHubRepo)
	default:
		if p, err := a.Projects.SetRepository(ctx, id, x.GitHubRepo); err != nil {
			note("It could not be linked to %s, which its settings can try again: %v", x.GitHubRepo, err)
		} else {
			out.Project = p
		}
	}
	if x.Pinned {
		note("It worked with one certain account. Until its settings name one here, Raincall picks among yours.")
	}
	if s := m.LeftOut.Secrets; len(s) > 0 {
		note("These secrets have to be entered again before it is deployed: %s.", strings.Join(s, ", "))
	}
	if c := m.LeftOut.Clusters; len(c) > 0 {
		note("It ran on %s and still does. The data there does not move; its backups have it.", strings.Join(c, ", "))
	}
	for _, u := range m.LeftOut.Unsaved {
		if u.Packed {
			note("The session %q was packed, so its files and commits were not in the file.", cmp.Or(u.Title, u.SessionID))
			continue
		}
		note("%d uncommitted file(s) of the session %q were not in the file.", u.Files, cmp.Or(u.Title, u.SessionID))
	}
	a.log.Info("project imported", "project", id, "ideas", out.Ideas, "questions", out.Questions)
	return out, nil
}

// unpack reads the archive into dir, under names of its own.
func (a *App) unpack(ctx context.Context, src io.Reader, dir string) (exported, error) {
	var m exported
	t := tar.NewReader(src)
	h, err := t.Next()
	if err != nil || h.Name != manifestName || h.Typeflag != tar.TypeReg {
		return m, badFile("it does not begin with %s", manifestName)
	}
	b, err := io.ReadAll(io.LimitReader(t, maxManifest+1))
	if err != nil {
		return m, badRead(err)
	}
	if len(b) > maxManifest || json.Unmarshal(b, &m) != nil || m.Format < 1 {
		return m, badFile("%s cannot be read", manifestName)
	}
	if m.Format > exportFormat {
		return m, fmt.Errorf("%w: a newer Raincall (%s) wrote this file. Update this one first", core.ErrInvalid, m.Galactus)
	}
	if len(m.Ideas)+len(m.Questions) > maxItems {
		return m, badFile("it has more than %d ideas and questions", maxItems)
	}
	want := 0
	for k, i := range m.Ideas {
		if slices.ContainsFunc(i.After, func(n int) bool { return n < 0 || n >= len(m.Ideas) || n == k }) {
			return m, badFile("an idea waits for one that is not there")
		}
		if strings.TrimSpace(i.Text) == "" || !i.Priority.Valid() || len(i.Files) > attach.MaxFiles {
			return m, badFile("an idea is not valid")
		}
		want += len(i.Files)
	}
	for _, q := range m.Questions {
		if strings.TrimSpace(q.Text) == "" || len(q.Images) > attach.MaxFiles || len(q.OptionNotes) > len(q.Options) {
			return m, badFile("a question is not valid")
		}
		want += len(q.Images)
	}
	if h, err = t.Next(); err != nil || h.Name != bundleName || h.Typeflag != tar.TypeReg || holes(h) {
		return m, badRead(cmp.Or(err, errors.New("the code is missing")))
	}
	if err := a.save(ctx, filepath.Join(dir, bundleName), t); err != nil {
		return m, err
	}
	for n := range want {
		h, err := t.Next()
		if err != nil || h.Name != "files/"+strconv.Itoa(n) || h.Typeflag != tar.TypeReg || holes(h) {
			return m, badRead(cmp.Or(err, fmt.Errorf("attached file %d is missing", n)))
		}
		if h.Size > attach.DefaultLimits.Size {
			return m, badFile("an attached file has %s, and at most %s are possible", attach.MB(h.Size), attach.MB(attach.DefaultLimits.Size))
		}
		if err := a.save(ctx, filepath.Join(dir, "file-"+strconv.Itoa(n)), t); err != nil {
			return m, err
		}
	}
	if _, err := t.Next(); err != io.EOF {
		return m, badFile("there is more in it than expected")
	}
	return m, nil
}

// holes reports a file that is longer than what the archive has of it: a few
// kilobytes could fill the disk. No export has one.
func holes(h *tar.Header) bool {
	for k := range h.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return true
		}
	}
	return false
}

// badRead tells a file that is cut off from an upload that broke off.
func badRead(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, tar.ErrHeader) {
		return badFile("it is cut off")
	}
	return fmt.Errorf("%w: reading the file: %w", core.ErrInvalid, err)
}

// save writes one file, and stops before the disk is full.
func (a *App) save(ctx context.Context, path string, src io.Reader) error {
	if err := a.Disk.Refuse(ctx); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		_, err := io.CopyN(f, src, 64<<20)
		if err == io.EOF {
			return f.Close()
		}
		if err != nil {
			return badRead(err)
		}
		if err := a.Disk.Refuse(ctx); err != nil {
			return err
		}
	}
}

// importItems stores the ideas and questions. Nobody is notified: they are no
// news. Every idea is kept for later; held are those that were not before.
func (a *App) importItems(ctx context.Context, project, dir string, m exported) (held []string, err error) {
	files := func(list []exportedFile) ([]core.InFile, error) {
		var out []core.InFile
		for _, f := range list {
			path := filepath.Join(dir, "file-"+strconv.Itoa(f.N))
			if f.N < 0 {
				return nil, badFile("an attached file is missing")
			}
			if _, err := os.Stat(path); err != nil {
				return nil, badFile("an attached file is missing")
			}
			out = append(out, core.InFile{Name: f.Name, Open: func() (io.ReadCloser, error) { return os.Open(path) }})
		}
		return out, nil
	}
	ids := make([]string, len(m.Ideas))
	for k := range ids {
		ids[k] = core.NewID()
	}
	for k, e := range m.Ideas {
		if e.Source == core.IdeaSourceOwn {
			// The file may say anything: this is judged like what a user
			// writes. The reason still tells that nobody asked for it.
			e.Source = "web"
		}
		i := core.Idea{ID: ids[k], ProjectID: project, Text: e.Text, Reason: e.Reason, Source: cmp.Or(e.Source, "web"), CreatedAt: e.CreatedAt, Hold: true, Priority: e.Priority, UserID: core.Actor(ctx)}
		if e.Started != "" || e.Done {
			// It does not start by itself a second time.
			i.SessionID = importedSession + e.Started
		}
		if e.Done {
			i.Done = core.IdeaDoneUser
		}
		for _, n := range e.After {
			i.After = append(i.After, ids[n])
		}
		in, err := files(e.Files)
		if err != nil {
			return nil, err
		}
		for _, f := range in { // judged now or never, see api.screenFiles
			if err := a.Sessions.ScreenFile(ctx, project, "", f); err != nil {
				return nil, err
			}
		}
		if len(in) > 0 {
			if i.Files, err = a.Attachments.KeepForIdea(i.ID, in); err != nil {
				return nil, err
			}
		}
		if i.SessionID != "" {
			i.Hold = e.Hold
		} else if !e.Hold {
			held = append(held, i.ID)
		}
		if err := a.Store.PutIdea(ctx, i); err != nil {
			return nil, err
		}
	}
	for _, e := range m.Questions {
		q := core.Question{ID: core.NewID(), ProjectID: project, Text: e.Text, Options: e.Options, OptionNotes: e.OptionNotes, Recommended: e.Recommended, Details: e.Details, AskedAt: e.AskedAt}
		in, err := files(e.Images)
		if err != nil {
			return nil, err
		}
		if len(in) > 0 {
			if q.Images, err = a.Attachments.KeepForQuestion(q.ID, in); err != nil {
				return nil, err
			}
		}
		if err := a.Store.PutQuestion(ctx, q); err != nil {
			return nil, err
		}
	}
	return held, nil
}

// keepImages gives the pictures of an imported question to the idea its
// answer becomes. One that is gone does not keep the user from answering.
func (a *App) keepImages(q core.Question) ([]core.Attachment, error) {
	var files []core.InFile
	for _, i := range q.Images {
		if f, err := a.Attachments.QuestionImage(q.ID, i.Name); err == nil {
			files = append(files, f)
		}
	}
	if len(files) == 0 {
		return nil, nil
	}
	return a.Attachments.KeepForIdea(q.ID, files)
}

// dropHalfImports deletes what imports left that a restart cut off: the user
// was told that they failed.
func (a *App) dropHalfImports(ctx context.Context) error {
	all, err := a.Store.KVList(ctx, nsImporting)
	if err != nil {
		return err
	}
	var errs []error
	for id, boot := range all {
		if string(boot) == a.boot {
			continue // going on right now
		}
		if _, err := a.DeleteProject(ctx, id); err != nil && !errors.Is(err, core.ErrNotFound) {
			errs = append(errs, err)
			continue
		}
		errs = append(errs, a.Store.KVDelete(ctx, nsImporting, id))
	}
	return errors.Join(errs...)
}

// clearMoving removes the folders of exports and imports that were cut off.
// Called before any begins.
func (a *App) clearMoving() {
	left, _ := filepath.Glob(filepath.Join(a.cfg.DataDir, movingPrefix+"*"))
	for _, dir := range left {
		os.RemoveAll(dir)
	}
}
