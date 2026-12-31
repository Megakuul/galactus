package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/core"
)

// What the project chat does with ideas, after its answer is stored.

// ideaOrder is one idea in an answer: a new one, or with Change what is to be
// done with one that exists. Then the Idea has only what changes, and the
// names of the files to add.
type ideaOrder struct {
	core.Idea
	Change bool `json:"change,omitempty"`
	// Ref is what the other ideas of the answer call a new one.
	Ref string `json:"ref,omitempty"`
	// Ranked and Ordered: Priority and After are to be set, also to nothing.
	Ranked  bool     `json:"ranked,omitempty"`
	Ordered bool     `json:"ordered,omitempty"`
	Keep    *bool    `json:"keep,omitempty"`   // Hold
	Finish  *bool    `json:"finish,omitempty"` // Done
	Without []string `json:"without,omitempty"`
	To      string   `json:"to,omitempty"` // the project it moves to
	Remove  bool     `json:"remove,omitempty"`
	Start   string   `json:"start,omitempty"` // "yes" or "anyway"
	// Unclear is what of the opening tag was not understood.
	Unclear []string `json:"unclear,omitempty"`
}

// parseOrder reads the attributes of an opening tag.
func parseOrder(attrs, text string) ideaOrder {
	o := ideaOrder{Idea: core.Idea{Text: text}}
	for _, m := range ideaAttr.FindAllStringSubmatch(attrs, -1) {
		name, value := m[1], strings.TrimSpace(m[2])
		yes, no := value == "yes", value == "no"
		ok := true
		switch name {
		case "id":
			o.ID, o.Change = value, true
		case "ref":
			o.Ref = value
		case "priority":
			p := core.Priority(value)
			if value == "normal" {
				p = core.PriorityNormal
			}
			if ok = p.Valid(); ok {
				o.Priority, o.Ranked = p, true
			}
		case "after":
			o.Ordered = true
			o.After = append(o.After, strings.FieldsFunc(value, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })...)
		case "file":
			if value != "" {
				o.Files = append(o.Files, core.Attachment{Name: value})
			}
		case "without":
			if value != "" {
				o.Without = append(o.Without, value)
			}
		case "hold":
			if ok = yes || no; ok {
				o.Keep = &yes
			}
		case "done":
			if ok = yes || no; ok {
				o.Finish = &yes
			}
		case "project":
			o.To = value
		case "remove":
			o.Remove, ok = yes, yes || no
		case "start":
			if ok = yes || no || value == "anyway"; ok && !no {
				o.Start = value
			}
		default:
			ok = false
		}
		if !ok {
			o.Unclear = append(o.Unclear, m[0])
		}
	}
	return o
}

// ideaKeeper is what *inbox.Inbox has beyond core.Inbox.
type ideaKeeper interface {
	EditIdea(ctx context.Context, ideaID, userID, text string, files []core.Attachment) (core.Idea, error)
	ArrangeIdeas(ctx context.Context, after map[string][]string, remove []string) map[string]error
	FinishIdea(ctx context.Context, ideaID string, done bool) error
	Ahead(ctx context.Context) (map[string][]core.IdeaAhead, error)
}

// planIdeas gives the new ideas of the answer, which become the user's own,
// the IDs they will have, puts each behind those it waits for, and says what
// is left out.
func (c *chatRun) planIdeas(ctx context.Context) (orders []ideaOrder, problem string) {
	var fresh, changes []ideaOrder
	for _, o := range c.ideas {
		if o.Change {
			changes = append(changes, o)
		} else {
			fresh = append(fresh, o)
		}
	}
	var problems []string
	if n := len(fresh) - maxChatIdeas; n > 0 {
		fresh = fresh[:maxChatIdeas]
		problems = append(problems, fmt.Sprintf("Only the first %d ideas were written down; %d are missing.", maxChatIdeas, n))
	}
	if n := len(changes) - maxChatChanges; n > 0 {
		changes = changes[:maxChatChanges]
		problems = append(problems, fmt.Sprintf("Only the first %d ideas were changed; %d are missing.", maxChatChanges, n))
	}
	refs := map[string]string{}
	for i := range fresh {
		o := &fresh[i]
		o.ID, o.ProjectID, o.UserID, o.Source = core.NewID(), c.project.ID, core.Actor(ctx), "chat"
		if o.Ref != "" {
			refs[o.Ref] = o.ID
		}
	}
	for _, list := range [][]ideaOrder{fresh, changes} {
		for i := range list {
			for k, name := range list[i].After {
				if id := refs[name]; id != "" {
					list[i].After[k] = id
				}
			}
		}
	}
	// An idea can only wait for one that is there already.
	for len(fresh) > 0 {
		k := slices.IndexFunc(fresh, func(o ideaOrder) bool {
			return !slices.ContainsFunc(fresh, func(f ideaOrder) bool { return slices.Contains(o.After, f.ID) })
		})
		if k < 0 { // in a circle: the first goes without what makes it one
			k = 0
			fresh[k].After = slices.DeleteFunc(fresh[k].After, func(id string) bool {
				return slices.ContainsFunc(fresh, func(f ideaOrder) bool { return f.ID == id })
			})
			problems = append(problems, fmt.Sprintf("The new ideas wait for each other, so none would ever start. “%s” was written down without that and is kept for later.", fresh[k].Title()))
			keep := true
			fresh[k].Keep = &keep
		}
		orders = append(orders, fresh[k])
		fresh = slices.Delete(fresh, k, k+1)
	}
	return append(orders, changes...), strings.Join(problems, "\n")
}

// fileIdeas does what the orders say, as the user of ctx, and returns the
// ideas with what was done, and what went wrong, "" when nothing did. A new
// idea that is in the inbox already is left as it is. Files are names in
// user's chat until then.
func (m *Manager) fileIdeas(ctx context.Context, projectID, user string, orders []ideaOrder) (did []core.ChatIdea, problem string) {
	if len(orders) == 0 {
		return nil, ""
	}
	there, err := m.deps.Inbox.Ideas(ctx, projectID, false)
	if err != nil {
		m.log.Error("session: cannot read the ideas for a project chat", "project", projectID, "err", err)
		return nil, fmt.Sprintf("Nothing was done with the ideas: %v", err)
	}
	f := &ideaFiler{m: m, projectID: projectID, user: user, have: map[string]core.Idea{}}
	for _, i := range there {
		f.have[i.ID] = i
	}
	do := func(change bool, what func(context.Context, ideaOrder) (core.ChatIdea, bool)) {
		for _, o := range orders {
			if o.Change != change {
				continue
			}
			if idea, ok := what(ctx, o); ok {
				did = append(did, idea)
			}
		}
	}
	do(false, f.add)
	f.arrange(ctx, orders)
	do(true, f.change)
	// Last: whether an idea may start depends on all the rest.
	for _, o := range orders {
		if o.Start == "" || f.arranged[o.ID] != nil || o.Remove {
			continue
		}
		i, err := m.deps.Inbox.GetIdea(ctx, o.ID)
		if f.have[o.ID].ID == "" || err != nil || !f.start(ctx, i, o.Start == "anyway") {
			continue // said by start, or by what came before
		}
		k := slices.IndexFunc(did, func(d core.ChatIdea) bool { return d.ID == o.ID })
		if k < 0 {
			did, k = append(did, core.ChatIdea{ID: i.ID, Text: i.Text, Priority: i.Priority, Change: o.Change}), len(did)
		}
		if did[k].Note != "" {
			did[k].Note += ", "
		}
		did[k].Note += "session started"
	}
	if len(f.problems) > 0 {
		m.log.Warn("session: a project chat could not do everything with the ideas", "project", projectID, "problems", f.problems)
	}
	return did, strings.Join(f.problems, "\n")
}

type ideaFiler struct {
	m               *Manager
	projectID, user string
	have            map[string]core.Idea // by ID
	arranged        map[string]error     // why one was not removed or put in order
	problems        []string
}

// arrange sets what the ideas that exist wait for and removes others, all at
// once: the answer describes what it wants, not the way there.
func (f *ideaFiler) arrange(ctx context.Context, orders []ideaOrder) {
	after := map[string][]string{}
	var remove []string
	for _, o := range orders {
		if _, ok := f.have[o.ID]; !ok || !o.Change {
			continue
		}
		if o.Remove {
			remove = append(remove, o.ID)
		} else if o.Ordered {
			after[o.ID] = o.After
		}
	}
	if keeper, ok := f.m.deps.Inbox.(ideaKeeper); ok && len(after)+len(remove) > 0 {
		f.arranged = keeper.ArrangeIdeas(ctx, after, remove)
	}
}

func (f *ideaFiler) problem(i core.Idea, format string, args ...any) {
	f.problems = append(f.problems, "“"+i.Title()+"”: "+fmt.Sprintf(format, args...)+".")
}

func (f *ideaFiler) unclear(o ideaOrder, i core.Idea) {
	if len(o.Unclear) > 0 {
		f.problem(i, "the agent asked for something that does not exist: %s", strings.Join(o.Unclear, " "))
	}
}

func (f *ideaFiler) add(ctx context.Context, o ideaOrder) (core.ChatIdea, bool) {
	i := o.Idea
	if _, ok := f.have[i.ID]; !ok {
		// Before the idea is there: it may be started the moment it is.
		var lost []string
		if i.Files, lost = f.m.takeChatFiles(f.projectID, f.user, i); len(lost) > 0 {
			f.problem(i, "it is written down without %s: attach it to the idea itself", strings.Join(lost, ", "))
		}
		i.Hold = o.Keep != nil && *o.Keep
		got, err := f.m.deps.Inbox.AddIdea(ctx, i)
		if errors.Is(err, core.ErrInvalid) && len(i.After) > 0 {
			// Not lost, and not started before what it was to wait for.
			f.problem(i, "it is kept for later, because its order could not be set: %v", err)
			i.After, i.Hold = nil, true
			got, err = f.m.deps.Inbox.AddIdea(ctx, i)
		}
		if err != nil {
			f.problem(i, "it could not be written down: %v", err)
			if f.m.deps.IdeaFiles != nil && len(i.Files) > 0 {
				_ = f.m.deps.IdeaFiles.DropIdea(i.ID)
			}
			return core.ChatIdea{}, false
		}
		i = got
		f.have[i.ID] = i
	} else {
		i = f.have[i.ID]
	}
	f.unclear(o, i)
	var notes []string
	if len(i.After) > 0 {
		notes = append(notes, f.waits(i.After))
	}
	if i.Hold {
		notes = append(notes, "kept for later")
	}
	return core.ChatIdea{ID: i.ID, Text: i.Text, Priority: i.Priority, Note: strings.Join(notes, ", ")}, true
}

func (f *ideaFiler) waits(ids []string) string {
	if len(ids) == 0 {
		return "waits for no other"
	}
	var names []string
	for _, id := range ids {
		if i, ok := f.have[id]; ok {
			names = append(names, "“"+i.Title()+"”")
		} else {
			names = append(names, "an idea of another project")
		}
	}
	return "waits for " + strings.Join(names, " and ")
}

func (f *ideaFiler) change(ctx context.Context, o ideaOrder) (core.ChatIdea, bool) {
	i, ok := f.have[o.ID]
	if !ok {
		// Only ideas of this chat's project, whatever else the ID names.
		f.problems = append(f.problems, fmt.Sprintf("Nothing was changed: the project has no idea with the ID %q.", o.ID))
		return core.ChatIdea{}, false
	}
	keeper, ok := f.m.deps.Inbox.(ideaKeeper)
	if !ok {
		f.problem(i, "ideas cannot be changed here")
		return core.ChatIdea{}, false
	}
	f.unclear(o, i)
	var notes []string
	try := func(what, note string, err error) bool {
		if err != nil {
			f.problem(i, "%s: %s", what, reasonOf(err))
			return false
		}
		if note != "" {
			notes = append(notes, note)
		}
		return true
	}
	result := func() (core.ChatIdea, bool) {
		if now, err := f.m.deps.Inbox.GetIdea(ctx, i.ID); err == nil {
			i = now
			f.have[i.ID] = i
		}
		return core.ChatIdea{ID: i.ID, Text: i.Text, Priority: i.Priority, Change: true, Note: strings.Join(notes, ", ")}, len(notes) > 0
	}
	if o.Remove {
		if try("it could not be removed", "removed", f.arranged[i.ID]) {
			if f.m.deps.IdeaFiles != nil {
				if err := f.m.deps.IdeaFiles.DropIdea(i.ID); err != nil {
					f.m.log.Warn("session: the files of a removed idea could not be deleted", "idea", i.ID, "err", err)
				}
			}
		}
		return core.ChatIdea{ID: i.ID, Text: i.Text, Priority: i.Priority, Change: true, Note: strings.Join(notes, ", ")}, len(notes) > 0
	}
	if o.Text != "" || len(o.Files) > 0 || len(o.Without) > 0 {
		notes = append(notes, f.edit(ctx, keeper, i, o)...)
	}
	if o.Ranked {
		p := o.Priority
		name := string(p)
		if p == core.PriorityNormal {
			name = "normal"
		}
		try("its priority could not be set", name+" priority", f.m.deps.Inbox.PrioritizeIdea(ctx, i.ID, p))
	}
	if o.Ordered && !try("what it waits for stays as it was", f.waits(o.After), f.arranged[i.ID]) {
		// It must not start before what it was to wait for.
		if o.Keep != nil && !*o.Keep || o.Start != "" {
			f.problem(i, "so it was not started or let go either")
			if o.Keep != nil && !*o.Keep {
				o.Keep = nil
			}
		}
	}
	if o.Keep != nil {
		note := "may start by itself"
		if *o.Keep {
			note = "kept for later"
		}
		try("it could not be kept or let go", note, f.m.deps.Inbox.HoldIdea(ctx, i.ID, *o.Keep))
	}
	if o.Finish != nil {
		note := "not done any more"
		if *o.Finish {
			note = "marked as done"
		}
		try("it could not be marked", note, keeper.FinishIdea(ctx, i.ID, *o.Finish))
	}
	if o.To != "" {
		to, err := f.m.ideaTarget(ctx, o.To)
		if err == nil {
			err = f.m.deps.Inbox.MoveIdea(ctx, i.ID, to.ID)
		}
		try("it could not be moved", "moved to "+to.Name, err)
	}
	return result()
}

// edit changes the text and the files of an idea.
func (f *ideaFiler) edit(ctx context.Context, keeper ideaKeeper, i core.Idea, o ideaOrder) (notes []string) {
	if i.SessionID != "" {
		f.problem(i, "a session was started for it, so its text and files stay as they are. Write to the session instead")
		return nil
	}
	text := i.Text
	if o.Text != "" && o.Text != text {
		text = o.Text
		notes = append(notes, "text changed")
	}
	var files, dropped, added []core.Attachment
	for _, a := range i.Files {
		if slices.Contains(o.Without, a.Name) {
			dropped = append(dropped, a)
			notes = append(notes, "without "+a.Name)
		} else {
			files = append(files, a)
		}
	}
	for _, name := range o.Without {
		if !slices.ContainsFunc(dropped, func(a core.Attachment) bool { return a.Name == name }) {
			f.problem(i, "no file %s is attached to it", name)
		}
	}
	if len(o.Files) > 0 {
		var lost []string
		added, lost = f.m.takeChatFiles(f.projectID, f.user, core.Idea{ID: i.ID, Files: o.Files})
		if len(lost) > 0 {
			f.problem(i, "%s could not be attached: attach it to the idea itself", strings.Join(lost, ", "))
		}
		for _, a := range added {
			notes = append(notes, "with "+a.Name)
		}
		files = append(files, added...)
	}
	if len(notes) == 0 {
		return nil
	}
	if _, err := keeper.EditIdea(ctx, i.ID, core.Actor(ctx), text, files); err != nil {
		f.problem(i, "it could not be changed: %s", reasonOf(err))
		dropped, notes = added, nil
	}
	if len(dropped) > 0 && f.m.deps.IdeaFiles != nil {
		if err := f.m.deps.IdeaFiles.DropIdeaFiles(i.ID, dropped); err != nil {
			f.m.log.Warn("session: files of an idea could not be deleted", "idea", i.ID, "err", err)
		}
	}
	return notes
}

// start starts a session for an idea, as the console does.
func (f *ideaFiler) start(ctx context.Context, i core.Idea, anyway bool) bool {
	m := f.m
	idea, release, err := m.deps.Inbox.ClaimIdea(ctx, i.ID)
	if err != nil {
		f.problem(i, "it was not started: %s", reasonOf(err))
		return false
	}
	defer release()
	if k, ok := m.deps.Inbox.(ideaKeeper); ok && !anyway {
		ahead, err := k.Ahead(ctx)
		if err != nil {
			f.problem(i, "it was not started: %v", err)
			return false
		}
		if len(ahead[i.ID]) > 0 {
			f.problem(i, "it was not started: %s", core.AheadReason(idea.ProjectID, ahead[i.ID]))
			return false
		}
	}
	in := core.StartSession{ProjectID: idea.ProjectID, Title: idea.Title(), Prompt: idea.Text, IdeaID: idea.ID}
	if idea.Own() {
		in.Own = core.OwnIdea
	}
	if len(idea.Files) > 0 && m.deps.IdeaFiles != nil {
		var gone []string
		in.Files, gone = m.deps.IdeaFiles.ForIdea(idea)
		in.Prompt = attach.Mention(in.Prompt, nil, gone)
	}
	// Whoever wrote it answers for it, not who starts it.
	x, err := m.Start(core.WithAuthor(ctx, idea.UserID), in)
	if err != nil {
		f.problem(i, "it was not started: %v", err)
		return false
	}
	if err := m.deps.Inbox.AssignIdea(ctx, idea.ID, x.ID); err != nil {
		m.log.Error("session: a session started from a project chat but its idea could not be assigned", "idea", idea.ID, "session", x.ID, "err", err)
	}
	return true
}

// ideaTarget finds a project of ctx's user by its name.
func (m *Manager) ideaTarget(ctx context.Context, name string) (core.Project, error) {
	all, err := m.deps.Projects.List(ctx)
	if err != nil {
		return core.Project{}, err
	}
	var found []core.Project
	for _, p := range all {
		if p.Archived || p.ID != name && !strings.EqualFold(p.Slug, name) && !strings.EqualFold(p.Name, name) {
			continue
		}
		if user := core.Actor(ctx); m.deps.Access != nil && user != "" && !m.deps.Access.MayUse(ctx, user, core.KindProject, p.ID) {
			continue
		}
		found = append(found, p)
	}
	switch len(found) {
	case 0:
		return core.Project{}, fmt.Errorf("you have no project called %q", name)
	case 1:
		return found[0], nil
	}
	return core.Project{}, fmt.Errorf("%d of your projects are called %q", len(found), name)
}

// reasonOf says it for a user: of a conflict only that it came too late.
func reasonOf(err error) string {
	if errors.Is(err, core.ErrConflict) {
		return "the work on it does not allow that now (" + err.Error() + ")"
	}
	return err.Error()
}

// ------------------------------------------------------------ what it knows

const (
	ideasFile = "ideas.md" // also its key among the files of sessions
	// maxIdeasFile bounds it; the newest ideas that are not done come first.
	maxIdeasFile = 2 << 20
)

type stagedIdea struct {
	core.Idea
	stage core.IdeaStage
}

// stagedIdeas returns all ideas of a project with how far each is, those that
// are done last.
func (m *Manager) stagedIdeas(ctx context.Context, projectID string) ([]stagedIdea, error) {
	ideas, err := m.deps.Inbox.Ideas(ctx, projectID, false)
	if err != nil {
		return nil, err
	}
	var stages map[string]core.IdeaStage
	if s, ok := m.deps.Inbox.(interface {
		Stages(ctx context.Context, projectID string) (map[string]core.IdeaStage, error)
	}); ok {
		if stages, err = s.Stages(ctx, projectID); err != nil {
			return nil, err
		}
	}
	out := make([]stagedIdea, 0, len(ideas))
	for _, i := range ideas {
		stage := stages[i.ID]
		if stage == "" {
			stage = core.IdeaNotStarted
			if i.SessionID != "" {
				stage = core.IdeaWorking
			}
		}
		out = append(out, stagedIdea{Idea: i, stage: stage})
	}
	last := func(i stagedIdea) int {
		if i.stage == core.IdeaFinished {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(out, func(a, b stagedIdea) int { return last(a) - last(b) })
	return out, nil
}

// facts is everything about an idea but its text.
func (i stagedIdea) facts() string {
	out := []string{map[core.IdeaStage]string{
		core.IdeaNotStarted:  "not started",
		core.IdeaWorking:     "a session works on it",
		core.IdeaPullRequest: "its session ended with a pull request, not known to be merged",
		core.IdeaStopped:     "its session ended without delivering",
		core.IdeaFinished:    "done",
	}[i.stage]}
	if i.Priority != core.PriorityNormal {
		out = append(out, string(i.Priority)+" priority")
	}
	if i.Hold && i.SessionID == "" {
		out = append(out, "kept for later")
	}
	if len(i.After) > 0 {
		out = append(out, "waits for "+strings.Join(i.After, ", "))
	}
	for _, f := range i.Files {
		out = append(out, "file "+f.Name)
	}
	return strings.Join(out, "; ")
}

// writeIdeas writes the ideas of a project in full for the project chat,
// which has to know the text it changes.
func (m *Manager) writeIdeas(ctx context.Context, projectID, dir string) (string, error) {
	ideas, err := m.stagedIdeas(ctx, projectID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# The ideas of the project\n")
	for k, i := range ideas {
		if b.Len() > maxIdeasFile {
			fmt.Fprintf(&b, "\n(%d more are left out)\n", len(ideas)-k)
			break
		}
		fmt.Fprintf(&b, "\n## Idea %s\n\n%s; %s\n\n%s\n", i.ID, i.CreatedAt.UTC().Format("2006-01-02 15:04"), i.facts(), "> "+strings.ReplaceAll(i.Text, "\n", "\n> "))
	}
	path := filepath.Join(dir, ideasFile)
	return path, os.WriteFile(path, []byte(b.String()), 0o600)
}
