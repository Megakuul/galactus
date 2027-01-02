package discord

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/core"
)

// agentKinds are the agent CLIs a session can run, in the order offered.
var agentKinds = []core.AgentKind{core.AgentClaude, core.AgentCodex, core.AgentGemini, core.AgentAntigravity}

// commandDefs lists the slash commands. Commands whose service is not
// configured are not registered at all, rather than offered and refused.
func (b *Bot) commandDefs() []*dg.ApplicationCommand {
	// Zero means only administrators see the commands. The guild owner is
	// one; everyone else does not even get them offered. The user check in
	// allowedInteraction is still what enforces access.
	adminOnly := int64(0)
	guildOnly := &[]dg.InteractionContextType{dg.InteractionContextGuild}
	str := func(name, desc string, req, auto bool) *dg.ApplicationCommandOption {
		return &dg.ApplicationCommandOption{Type: dg.ApplicationCommandOptionString, Name: name, Description: desc, Required: req, Autocomplete: auto}
	}
	minZero := 0.0
	cmd := func(name, desc string, opts ...*dg.ApplicationCommandOption) *dg.ApplicationCommand {
		return &dg.ApplicationCommand{
			Name: name, Description: desc, Options: opts,
			DefaultMemberPermissions: &adminOnly, Contexts: guildOnly,
		}
	}
	var agents []*dg.ApplicationCommandOptionChoice
	for _, a := range agentKinds {
		agents = append(agents, &dg.ApplicationCommandOptionChoice{Name: string(a), Value: string(a)})
	}
	cmds := []*dg.ApplicationCommand{
		cmd("idea", "Write an idea down",
			&dg.ApplicationCommandOption{Type: dg.ApplicationCommandOptionString, Name: "text", Description: "The idea", Required: true, MaxLength: 4000},
			str("project", "Project (default: this channel's project, else unsorted)", false, true)),
		cmd("new", "Start a session",
			str("project", "Project", true, true),
			&dg.ApplicationCommandOption{Type: dg.ApplicationCommandOptionString, Name: "prompt", Description: "What the agent should do", Required: true, MaxLength: 4000},
			&dg.ApplicationCommandOption{Type: dg.ApplicationCommandOptionString, Name: "agent", Description: "Agent (default: the project's)", Choices: agents}),
		cmd("projects", "List projects"),
		cmd("sessions", "List sessions",
			str("project", "Only this project", false, true),
			&dg.ApplicationCommandOption{Type: dg.ApplicationCommandOptionBoolean, Name: "all", Description: "Include closed sessions"}),
		cmd("status", "Open questions, running sessions, nodes"),
		cmd("digest", "What happened since you last looked",
			&dg.ApplicationCommandOption{Type: dg.ApplicationCommandOptionInteger, Name: "hours", Description: "Look back this many hours instead", MinValue: &minZero}),
		cmd("quiet", "Quiet hours: no pings at night (no options: show)",
			str("from", "Start, e.g. 22:00, or off", false, false),
			str("to", "End, e.g. 07:00", false, false),
			str("timezone", "IANA zone, e.g. Europe/Zurich (default: as before, else UTC)", false, false)),
		cmd("nodes", "List nodes with capacity and load"),
		cmd("limit", "Set a node's limits for galactus jobs",
			str("node", "Node", true, true),
			&dg.ApplicationCommandOption{Type: dg.ApplicationCommandOptionNumber, Name: "cores", Description: "Cores (may be fractional)", Required: true, MinValue: &minZero},
			str("memory", "Memory, e.g. 16G or 512M", true, false)),
		cmd("pause", "Pause a node: no new jobs, running ones frozen", str("node", "Node", true, true)),
		cmd("resume", "Resume a paused node", str("node", "Node", true, true)),
		cmd("interrupt", "Interrupt a session's current turn", str("session", "Session (default: this thread's)", false, true)),
		cmd("pr", "Ship a session's work: push it to the default branch, or open its pull request",
			str("session", "Session (default: this thread's)", false, true),
			str("title", "Pull request title (default: session title)", false, false)),
	}
	if b.deps.Accounts != nil {
		cmds = append(cmds,
			cmd("usage", "Model accounts with usage and limits"),
			cmd("handoff", "Continue this thread's session on another account, provider or model",
				str("account", "Account (default: the session's own, to change only the model)", false, true),
				str("model", "Model, as the agent's CLI names it (default: keep it)", false, false),
				str("session", "Session (default: this thread's)", false, true)))
	}
	if b.deps.Deployments != nil {
		cmds = append(cmds,
			cmd("deploy", "Deploy the default branch tip to a cluster",
				str("cluster", "Cluster", true, true),
				str("project", "Project (default: this channel's)", false, true)),
			cmd("rollback", "Return a project's services in a cluster to the version before the live one",
				str("cluster", "Cluster", true, true),
				str("project", "Project", true, true)),
			cmd("clusters", "List the clusters"),
			cmd("deployments", "Recent deployments",
				str("project", "Only this project", false, true),
				str("cluster", "Only this cluster", false, true)))
	}
	return cmds
}

type cmdOpts map[string]*dg.ApplicationCommandInteractionDataOption

func optsOf(d dg.ApplicationCommandInteractionData) cmdOpts {
	m := cmdOpts{}
	for _, o := range d.Options {
		m[o.Name] = o
	}
	return m
}

func (o cmdOpts) str(name string) string {
	if v, ok := o[name]; ok {
		if s, ok := v.Value.(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func (o cmdOpts) num(name string) float64 {
	if v, ok := o[name]; ok {
		if f, ok := v.Value.(float64); ok {
			return f
		}
	}
	return 0
}

func (o cmdOpts) flag(name string) bool {
	if v, ok := o[name]; ok {
		if f, ok := v.Value.(bool); ok {
			return f
		}
	}
	return false
}

func (b *Bot) handleCommand(i *dg.Interaction) {
	d, ok := i.Data.(dg.ApplicationCommandInteractionData)
	if !ok {
		return
	}
	o := optsOf(d)
	switch d.Name {
	case "idea":
		b.cmdIdea(i, o)
	case "projects":
		b.cmdProjects(i)
	case "sessions":
		b.cmdSessions(i, o)
	case "status":
		b.cmdStatus(i)
	case "nodes":
		b.cmdNodes(i)
	case "limit":
		b.cmdLimit(i, o)
	case "pause":
		b.cmdPause(i, o, true)
	case "resume":
		b.cmdPause(i, o, false)
	case "interrupt":
		b.cmdInterrupt(i, o)
	case "pr":
		b.cmdPR(i, o)
	case "new":
		b.cmdNew(i, o)
	case "digest":
		b.cmdDigest(i, o)
	case "quiet":
		b.cmdQuiet(i, o)
	case "usage":
		b.cmdUsage(i)
	case "handoff":
		b.cmdHandoff(i, o)
	case "deploy":
		b.cmdDeploy(i, o)
	case "rollback":
		b.cmdRollback(i, o)
	case "clusters":
		b.cmdClusters(i)
	case "deployments":
		b.cmdDeployments(i, o)
	default:
		b.ephemeral(i, "Unknown command.")
	}
}

func (b *Bot) respondEphemeral(i *dg.Interaction, content string, comps []dg.MessageComponent) {
	err := b.getAPI().Respond(i, &dg.InteractionResponse{
		Type: dg.InteractionResponseChannelMessageWithSource,
		Data: &dg.InteractionResponseData{Content: truncate(content, msgLimit), Components: comps, Flags: dg.MessageFlagsEphemeral, AllowedMentions: noMentions()},
	})
	if err != nil {
		b.log.Warn("respond", "err", err)
	}
}

// resolveProject accepts an ID (what autocomplete sends), a slug or a name.
func (b *Bot) resolveProject(ctx context.Context, s string) (core.Project, error) {
	if p, err := b.deps.Projects.Get(ctx, s); err == nil {
		return p, nil
	}
	all, err := b.deps.Projects.List(ctx)
	if err != nil {
		return core.Project{}, err
	}
	for _, p := range all {
		if strings.EqualFold(p.Slug, s) || strings.EqualFold(p.Name, s) {
			return p, nil
		}
	}
	return core.Project{}, fmt.Errorf("no project %q", s)
}

// resolveSession accepts an ID or ID prefix; empty means the session of the
// thread the command was used in.
func (b *Bot) resolveSession(ctx context.Context, i *dg.Interaction, s string) (core.Session, error) {
	if s == "" {
		sid, err := b.kvGet(ctx, nsThreadSession, i.ChannelID)
		if err != nil {
			return core.Session{}, err
		}
		if sid == "" {
			return core.Session{}, fmt.Errorf("name a session, or use the command in a session thread")
		}
		s = sid
	}
	if ses, err := b.deps.Sessions.Get(ctx, s); err == nil {
		return ses, nil
	}
	all, err := b.deps.Sessions.List(ctx, "")
	if err != nil {
		return core.Session{}, err
	}
	var hit []core.Session
	for _, ses := range all {
		if strings.HasPrefix(ses.ID, s) {
			hit = append(hit, ses)
		}
	}
	if len(hit) != 1 {
		return core.Session{}, fmt.Errorf("no unique session %q", s)
	}
	return hit[0], nil
}

func (b *Bot) cmdIdea(i *dg.Interaction, o cmdOpts) {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	var pid string
	if p := o.str("project"); p != "" {
		proj, err := b.resolveProject(ctx, p)
		if err != nil {
			b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
			return
		}
		pid = proj.ID
	} else if kind, id, err := b.classify(ctx, i.ChannelID); err == nil {
		switch kind {
		case chProject:
			pid = id
		case chThread:
			if s, err := b.deps.Sessions.Get(ctx, id); err == nil {
				pid = s.ProjectID
			}
		}
	}
	idea, err := b.deps.Inbox.AddIdea(ctx, core.Idea{ProjectID: pid, Text: o.str("text"), Source: "discord", UserID: b.operator(ctx)})
	if err != nil {
		b.respondEphemeral(i, "⚠️ Could not save the idea: "+err.Error(), nil)
		return
	}
	content, comps := b.ideaFollowup(ctx, idea)
	b.respondEphemeral(i, content, comps)
}

func (b *Bot) cmdProjects(i *dg.Interaction) {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	ps, err := b.liveProjects(ctx)
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	var lines []string
	for _, p := range ps {
		l := "• **" + p.Name + "**"
		if ch, _ := b.kvGet(ctx, nsProjectChan, p.ID); ch != "" {
			l += " <#" + ch + ">"
		}
		if p.GitHubRepo != "" {
			l += " · " + p.GitHubRepo
		}
		lines = append(lines, l)
	}
	b.respondEphemeral(i, fitLines(fmt.Sprintf("**Projects** (%d)", len(ps)), lines, msgLimit), nil)
}

func (b *Bot) sessionLine(ctx context.Context, s core.Session, names map[string]string) string {
	title := s.Title
	if title == "" {
		title = shortID(s.ID)
	}
	mark, state := stateIcon(s.State), string(s.State)
	if s.State == core.SessionRunning && s.WaitsForRoom {
		mark, state = "⏳", "waits for room on the server"
	}
	l := fmt.Sprintf("• %s **%s** · %s", mark, truncate(title, 80), state)
	if n := names[s.ProjectID]; n != "" {
		l += " · " + n
	}
	if th, _ := b.kvGet(ctx, nsSessionThread, s.ID); th != "" {
		l += " <#" + th + ">"
	}
	return l + " `" + shortID(s.ID) + "`"
}

func stateIcon(s core.SessionState) string {
	switch s {
	case core.SessionRunning:
		return "▶️"
	case core.SessionWaiting:
		return "❓"
	case core.SessionIdle:
		return "💤"
	case core.SessionPaused:
		return "⏸️"
	case core.SessionLimited:
		return "⏳"
	case core.SessionFailed:
		return "❌"
	}
	return "⏹️"
}

func (b *Bot) projectNames(ctx context.Context) map[string]string {
	m := map[string]string{}
	if ps, err := b.deps.Projects.List(ctx); err == nil {
		for _, p := range ps {
			m[p.ID] = p.Name
		}
	}
	return m
}

func (b *Bot) cmdSessions(i *dg.Interaction, o cmdOpts) {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	var pid string
	if p := o.str("project"); p != "" {
		proj, err := b.resolveProject(ctx, p)
		if err != nil {
			b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
			return
		}
		pid = proj.ID
	}
	ss, err := b.deps.Sessions.List(ctx, pid)
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	sort.Slice(ss, func(a, c int) bool { return ss[a].UpdatedAt.After(ss[c].UpdatedAt) })
	names := b.projectNames(ctx)
	var lines []string
	for _, s := range ss {
		if s.State == core.SessionClosed && !o.flag("all") {
			continue
		}
		lines = append(lines, b.sessionLine(ctx, s, names))
	}
	b.respondEphemeral(i, fitLines(fmt.Sprintf("**Sessions** (%d)", len(lines)), lines, msgLimit), nil)
}

func nodeLine(n core.Node) string {
	if !n.Online {
		return fmt.Sprintf("• ⚫ **%s** offline", n.Name)
	}
	l := fmt.Sprintf("• 🟢 **%s** cpu %.0f%% · jobs %d · cores %.1f/%s · mem %s/%s",
		n.Name, n.Load.CPUPercent, n.Load.RunningJobs,
		n.Load.JobCores, coresStr(n.Limits.Cores),
		humanBytes(n.Load.JobMemoryBytes), memStr(n.Limits.MemoryBytes))
	if n.Limits.Paused {
		l += " · ⏸️ paused"
	}
	if n.Load.OnBattery {
		l += " · 🔋"
	}
	return l
}

func coresStr(c float64) string {
	if c == 0 {
		return "∞"
	}
	return fmt.Sprintf("%g", c)
}

func memStr(m uint64) string {
	if m == 0 {
		return "∞"
	}
	return humanBytes(m)
}

func (b *Bot) cmdNodes(i *dg.Interaction) {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	ns, err := b.deps.Nodes.List(ctx)
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	var lines []string
	for _, n := range ns {
		l := nodeLine(n)
		c := n.Capabilities
		l += fmt.Sprintf("\n  -# %s/%s · %d threads · %s", c.OS, c.Arch, c.CPU.Threads, humanBytes(c.MemoryBytes))
		if len(c.GPUs) > 0 {
			l += fmt.Sprintf(" · %d GPU", len(c.GPUs))
		}
		lines = append(lines, l)
	}
	b.respondEphemeral(i, fitLines(fmt.Sprintf("**Nodes** (%d)", len(ns)), lines, msgLimit), nil)
}

func (b *Bot) cmdStatus(i *dg.Interaction) {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	var sb strings.Builder
	names := b.projectNames(ctx)

	qs, err := b.deps.Inbox.Open(ctx, "")
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	var ql []string
	for _, q := range qs {
		l := "• " + truncate(firstLine(q.Text), 100)
		if n := names[q.ProjectID]; n != "" {
			l = "• [" + n + "] " + truncate(firstLine(q.Text), 100)
		}
		if name, mine := b.addressee(ctx, q.For); !mine {
			l += " (for " + plainName(name) + ")"
		}
		var rec questionPost
		if ok, _ := b.kvGetJSON(ctx, nsQuestion, q.ID, &rec); ok && len(rec.MessageIDs) > 0 {
			l += fmt.Sprintf(" [→](https://discord.com/channels/%s/%s/%s)", b.cfg.GuildID, rec.ChannelID, rec.MessageIDs[0])
		}
		ql = append(ql, l)
	}
	sb.WriteString(fitLines(fmt.Sprintf("**Open questions** (%d)", len(qs)), ql, 800))

	ss, err := b.deps.Sessions.List(ctx, "")
	if err == nil {
		var sl []string
		for _, s := range ss {
			switch s.State {
			case core.SessionRunning, core.SessionWaiting, core.SessionLimited:
				sl = append(sl, b.sessionLine(ctx, s, names))
			}
		}
		sb.WriteString("\n\n")
		sb.WriteString(fitLines(fmt.Sprintf("**Active sessions** (%d)", len(sl)), sl, 600))
	}

	ns, err := b.deps.Nodes.List(ctx)
	if err == nil {
		var nl []string
		for _, n := range ns {
			if n.Online {
				nl = append(nl, nodeLine(n))
			}
		}
		sb.WriteString("\n\n")
		sb.WriteString(fitLines(fmt.Sprintf("**Nodes online** (%d/%d)", len(nl), len(ns)), nl, 500))
	}
	b.respondEphemeral(i, sb.String(), nil)
}

func (b *Bot) cmdLimit(i *dg.Interaction, o cmdOpts) {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	mem, err := parseBytes(o.str("memory"))
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	cores := o.num("cores")
	if cores < 0 {
		b.respondEphemeral(i, "⚠️ cores must not be negative", nil)
		return
	}
	n, err := b.deps.Nodes.Get(ctx, o.str("node"))
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	l := n.Limits
	l.Cores, l.MemoryBytes = cores, mem
	if err := b.deps.Nodes.SetLimits(ctx, n.ID, l); err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	b.respondEphemeral(i, fmt.Sprintf("**%s** limited to %s cores and %s.", n.Name, coresStr(cores), memStr(mem)), nil)
}

func (b *Bot) cmdPause(i *dg.Interaction, o cmdOpts, pause bool) {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	n, err := b.deps.Nodes.Get(ctx, o.str("node"))
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	l := n.Limits
	l.Paused = pause
	if err := b.deps.Nodes.SetLimits(ctx, n.ID, l); err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	verb := "resumed"
	if pause {
		verb = "paused"
	}
	b.respondEphemeral(i, fmt.Sprintf("**%s** %s.", n.Name, verb), nil)
}

func (b *Bot) cmdInterrupt(i *dg.Interaction, o cmdOpts) {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	s, err := b.resolveSession(ctx, i, o.str("session"))
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	if err := b.deps.Sessions.Interrupt(ctx, s.ID); err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	b.respondEphemeral(i, "Interrupted "+threadName(s)+".", nil)
}

func (b *Bot) cmdPR(i *dg.Interaction, o cmdOpts) {
	ctx, cancel := b.ctx(callTimeout)
	s, err := b.resolveSession(ctx, i, o.str("session"))
	cancel()
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	// Pushing and talking to GitHub takes longer than 3 s.
	if err := b.getAPI().Respond(i, &dg.InteractionResponse{
		Type: dg.InteractionResponseDeferredChannelMessageWithSource,
		Data: &dg.InteractionResponseData{Flags: dg.MessageFlagsEphemeral},
	}); err != nil {
		b.log.Warn("defer", "err", err)
		return
	}
	ctx, cancel = b.ctx(startTimeout)
	defer cancel()
	title := o.str("title")
	if title == "" {
		title = s.Title
	}
	if title == "" {
		title = "Session " + shortID(s.ID)
	}
	// The project decides what delivering means: a push onto the default
	// branch, or a pull request. A Projects without Deliver (tests) only
	// knows pull requests.
	const body = "Opened from Discord via Galactus."
	var d core.Delivery
	if dl, ok := b.deps.Projects.(deliverer); ok {
		d, err = dl.Deliver(ctx, s.ProjectID, s.Checkout(), s.ID, title, body)
	} else {
		var pr core.PullRequest
		pr, err = b.deps.Projects.OpenPR(ctx, s.ProjectID, s.ID, title, body)
		d = core.Delivery{Mode: core.DeliveryPullRequest, PR: &pr, URL: pr.URL}
	}
	content := ""
	switch {
	case err != nil:
		content = "⚠️ Could not ship: " + err.Error()
	case d.PR != nil:
		content = fmt.Sprintf("Pull request #%d: %s", d.PR.Number, d.PR.URL)
	case d.Unchanged:
		content = fmt.Sprintf("Nothing to ship: %s already contains `%s`.", d.Branch, shortCommit(d.Commit))
	default:
		content = strings.TrimSpace(fmt.Sprintf("Shipped `%s` to %s\n%s", shortCommit(d.Commit), d.Branch, d.URL))
	}
	content = truncate(content, msgLimit)
	if err := b.getAPI().EditResponse(i, &dg.WebhookEdit{Content: &content}); err != nil {
		b.log.Warn("edit response", "err", err)
	}
}

// cmdNew starts a session straight from the phone.
func (b *Bot) cmdNew(i *dg.Interaction, o cmdOpts) {
	ctx, cancel := b.ctx(callTimeout)
	p, err := b.resolveProject(ctx, o.str("project"))
	cancel()
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	if p.Archived {
		b.respondEphemeral(i, "⚠️ "+p.Name+" is archived.", nil)
		return
	}
	prompt := o.str("prompt")
	agent := core.AgentKind(o.str("agent"))
	b.deferred(i, func(ctx context.Context) string {
		s, err := b.deps.Sessions.Start(ctx, core.StartSession{
			ProjectID: p.ID, Agent: agent,
			Title: truncate(firstLine(prompt), 80), Prompt: prompt,
		})
		if err != nil {
			return b.startFailedText(ctx, i, p.ID, err)
		}
		th, err := b.ensureThread(ctx, s)
		if err != nil {
			return fmt.Sprintf("Session `%s` started (%s); its thread could not be created: %v", shortID(s.ID), s.Agent, err)
		}
		return fmt.Sprintf("Session started (%s): <#%s>", s.Agent, th)
	})
}

// startFailedText is startFailed for responses that are edited in place.
func (b *Bot) startFailedText(ctx context.Context, i *dg.Interaction, projectID string, err error) string {
	msg := "⚠️ Could not start: " + noAccountText(err)
	if r, ok := b.accountReminder(ctx, i, projectID, err); ok {
		if b.addReminder(ctx, r) == nil {
			msg += "\n-# I will ping you then."
		}
	}
	return msg
}

func (b *Bot) cmdHandoff(i *dg.Interaction, o cmdOpts) {
	ctx, cancel := b.ctx(callTimeout)
	s, err := b.resolveSession(ctx, i, o.str("session"))
	var acc core.Account
	model := strings.TrimSpace(o.str("model"))
	if err == nil && b.deps.Accounts != nil {
		id := o.str("account")
		if id == "" {
			id = s.AccountID
			if model == "" {
				err = errors.New("name an account, a model, or both")
			}
		}
		if err == nil {
			acc, err = b.deps.Accounts.Get(ctx, id)
		}
	}
	if err == nil && (len(model) > 100 || strings.HasPrefix(model, "-") || strings.ContainsAny(model, "\r\n")) {
		err = errors.New("that is not a model name")
	}
	cancel()
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	b.deferredFor(i, handoffTimeout, func(ctx context.Context) string {
		ns, err := b.deps.Sessions.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: acc.ID, Model: model})
		if err != nil {
			return "⚠️ Handoff failed: " + noAccountText(err)
		}
		th, err := b.ensureThread(ctx, ns)
		if err != nil {
			return fmt.Sprintf("Handed off to %s (%s) as session `%s`.", acc.Label, acc.Provider, shortID(ns.ID))
		}
		return fmt.Sprintf("Handed off to **%s** (%s). The new session continues from the written handover, queued messages included: <#%s>", acc.Label, acc.Provider, th)
	})
}

func pct(p float64) string {
	if p < 0 {
		return "?"
	}
	return fmt.Sprintf("%.0f%%", p)
}

func (b *Bot) cmdUsage(i *dg.Interaction) {
	if b.deps.Accounts == nil {
		b.respondEphemeral(i, "Accounts are not available.", nil)
		return
	}
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	as, err := b.deps.Accounts.List(ctx)
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	rank := map[core.AgentKind]int{}
	for n, k := range agentKinds {
		rank[k] = n
	}
	sort.SliceStable(as, func(a, c int) bool { return rank[as[a].Provider] < rank[as[c].Provider] })
	now := b.now()
	var lines []string
	for _, a := range as {
		u := a.Usage
		l := fmt.Sprintf("• **%s** (%s)", a.Label, a.Provider)
		if !u.NoWindow {
			l += " · window " + pct(u.WindowPercent)
		}
		if u.WindowResets.After(now) {
			l += " resets <t:" + fmt.Sprint(u.WindowResets.Unix()) + ":R>"
		}
		if !u.NoWeekly {
			l += " · week " + pct(u.WeeklyPercent)
		}
		if u.WeeklyResets.After(now) {
			l += " resets <t:" + fmt.Sprint(u.WeeklyResets.Unix()) + ":R>"
		}
		if u.LimitedUntil.After(now) {
			l += " · ⏳ " + strings.TrimSpace(a.MainQuota()+" limited until ") + " " + discordTime(u.LimitedUntil)
		} else if resets := a.HeadroomResets(now); len(resets) > 0 {
			l += " · ⏳ kept free until " + discordTime(slices.MaxFunc(resets, time.Time.Compare))
		}
		for _, m := range a.UsedUpModels(now) {
			l += fmt.Sprintf(" · ⏳ %s used up until %s", m.Name, discordTime(m.LimitedUntil))
		}
		if a.Headroom > 0 {
			l += fmt.Sprintf(" · keeps %d%% free", a.Headroom)
		}
		if u.ActiveSessions > 0 {
			l += fmt.Sprintf(" · %d session%s", u.ActiveSessions, plural(u.ActiveSessions))
		}
		if a.NeedsLogin {
			l += " · 🔑 needs login"
		}
		if a.Disabled {
			l += " · disabled"
		}
		lines = append(lines, l)
	}
	b.respondEphemeral(i, fitLines(fmt.Sprintf("**Accounts** (%d)", len(as)), lines, msgLimit), nil)
}

// ------------------------------------------------------------- autocomplete

func (b *Bot) handleAutocomplete(i *dg.Interaction) {
	d, ok := i.Data.(dg.ApplicationCommandInteractionData)
	if !ok {
		return
	}
	var focused *dg.ApplicationCommandInteractionDataOption
	for _, o := range d.Options {
		if o.Focused {
			focused = o
		}
	}
	if focused == nil {
		return
	}
	typed, _ := focused.Value.(string)
	typed = strings.ToLower(strings.TrimSpace(typed))
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	var choices []*dg.ApplicationCommandOptionChoice
	add := func(name, value string) {
		if len(choices) < 25 && (typed == "" || strings.Contains(strings.ToLower(name), typed) || strings.HasPrefix(value, typed)) {
			choices = append(choices, &dg.ApplicationCommandOptionChoice{Name: truncate(name, 100), Value: value})
		}
	}
	switch focused.Name {
	case "project":
		if ps, err := b.liveProjects(ctx); err == nil {
			for _, p := range ps {
				add(p.Name, p.ID)
			}
		}
	case "node":
		if ns, err := b.deps.Nodes.List(ctx); err == nil {
			for _, n := range ns {
				state := "offline"
				if n.Online {
					state = "online"
				}
				add(n.Name+" ("+state+")", n.ID)
			}
		}
	case "session":
		if ss, err := b.deps.Sessions.List(ctx, ""); err == nil {
			sort.Slice(ss, func(a, c int) bool { return ss[a].UpdatedAt.After(ss[c].UpdatedAt) })
			for _, s := range ss {
				if s.State != core.SessionClosed {
					add(threadName(s)+" · "+string(s.State), s.ID)
				}
			}
		}
	case "account":
		if b.deps.Accounts != nil {
			if as, err := b.deps.Accounts.List(ctx); err == nil {
				for _, a := range as {
					if !a.Disabled && !a.NeedsLogin {
						add(fmt.Sprintf("%s (%s) · window %s", a.Label, a.Provider, pct(a.Usage.WindowPercent)), a.ID)
					}
				}
			}
		}
	case "cluster":
		if b.deps.Deployments != nil {
			if cs, err := b.deps.Deployments.Clusters(ctx); err == nil {
				for _, c := range cs {
					add(c.Name, c.Name)
				}
			}
		}
	}
	err := b.getAPI().Respond(i, &dg.InteractionResponse{
		Type: dg.InteractionApplicationCommandAutocompleteResult,
		Data: &dg.InteractionResponseData{Choices: choices},
	})
	if err != nil {
		b.log.Warn("autocomplete", "err", err)
	}
}
