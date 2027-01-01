package discord

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/core"
)

// ------------------------------------------------------------------ notices

// deployPosted remembers what was posted for a deployment, so neither a bus
// repeat nor a restart posts it twice.
type deployPosted struct {
	Started bool      `json:"started"`
	Final   string    `json:"final"` // terminal state posted, if any
	T       time.Time `json:"t"`
}

func deployTerminal(s core.DeploymentState) bool {
	return s == core.DeployLive || s == core.DeployFailed || s == core.DeployRolledBack || s == core.DeployCanceled
}

func shortSHA(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	return c
}

func commitText(c string) string {
	if c == "" {
		return "the default branch tip"
	}
	return "`" + shortSHA(c) + "`"
}

// clusterLabel is "**name**", falling back to the ID when the cluster is gone.
func (b *Bot) clusterLabel(ctx context.Context, id string) string {
	c, err := b.deps.Deployments.Cluster(ctx, id)
	if err != nil {
		return "**" + shortID(id) + "**"
	}
	return "**" + c.Name + "**"
}

// onDeployment posts start, live, failure and revert of a deployment in the
// session thread, or the project channel when no session started it.
// Only what went wrong mentions the user, so that the phone notifies; a start
// and a success are posted silently.
func (b *Bot) onDeployment(ctx context.Context, d core.Deployment) {
	if b.deps.Deployments == nil || d.ID == "" {
		return
	}
	var rec deployPosted
	if _, err := b.kvGetJSON(ctx, nsDeploy, d.ID, &rec); err != nil {
		b.log.Warn("kv get", "err", err)
		return
	}
	terminal := deployTerminal(d.State)
	if rec.Final != "" || (!terminal && rec.Started) {
		return
	}
	cluster := b.clusterLabel(ctx, d.ClusterID)
	var text string
	switch d.State {
	case core.DeployLive:
		text = fmt.Sprintf("✅ %s is live on %s.", commitText(d.Commit), cluster)
		if d.URL != "" {
			text += " " + d.URL
		}
	case core.DeployFailed:
		reason := strings.TrimSpace(d.Error)
		if reason == "" {
			reason = "no reason given; see the log in the web UI"
		}
		text = fmt.Sprintf("❌ Deployment of %s to %s failed: %s", commitText(d.Commit), cluster, truncate(reason, 800))
	case core.DeployRolledBack:
		text = fmt.Sprintf("↩️ %s was rolled back to %s.", cluster, commitText(d.Commit))
	case core.DeployCanceled:
		text = fmt.Sprintf("🚫 Deployment of %s to %s was canceled.", commitText(d.Commit), cluster)
	default:
		text = fmt.Sprintf("🚀 Deployment of %s to %s started.", commitText(d.Commit), cluster)
	}
	alert := terminal && d.State != core.DeployLive
	if alert {
		by := d.SessionID
		if by == "" && b.deps.Deliveries != nil {
			if all, err := b.deps.Deliveries(ctx, d.ProjectID, 200); err == nil {
				by = core.ShippedBy(d, all)
			}
		}
		var start string
		start, alert = b.callForSession(ctx, by, d.ProjectID)
		text = start + " " + text
	}
	b.record(ctx, histEntry{Key: "dep:" + d.ID, T: orNow(d.EndedAt, orNow(d.StartedAt, b.now())), Kind: histDeploy,
		ProjectID: d.ProjectID, SessionID: d.SessionID, Text: deployHistText(cluster, d)})

	var err error
	if d.SessionID != "" {
		_, err = b.postToSession(ctx, d.SessionID, []string{text}, alert)
		if errors.Is(err, core.ErrNotFound) && d.ProjectID != "" {
			_, err = b.postToProject(ctx, d.ProjectID, []string{text}, alert)
		}
	} else if d.ProjectID != "" {
		_, err = b.postToProject(ctx, d.ProjectID, []string{text}, alert)
	}
	if err != nil {
		b.log.Warn("post deployment", "deployment", d.ID, "err", err)
		return
	}
	rec.Started = true
	if terminal {
		rec.Final = string(d.State)
	}
	rec.T = b.now()
	if err := b.kvPutJSON(ctx, nsDeploy, d.ID, rec); err != nil {
		b.log.Warn("kv put", "err", err)
	}
}

func deployHistText(cluster string, d core.Deployment) string {
	return fmt.Sprintf("%s → %s: %s", commitText(d.Commit), strings.ReplaceAll(cluster, "**", ""), d.State)
}

// ------------------------------------------------------------ confirmation

// pendingConfirm is an action waiting for its confirm button. It lives in
// KV so a restart between showing and clicking does not lose it.
type pendingConfirm struct {
	Action    string    `json:"action"` // "deploy" or "rollback"
	ProjectID string    `json:"project_id"`
	ClusterID string    `json:"cluster_id"`
	UserID    string    `json:"user_id"`
	Expires   time.Time `json:"expires"`
}

const confirmTTL = 5 * time.Minute

const (
	cidConfirm = "c:y:" // c:y:<token>
	cidCancel  = "c:n:" // c:n:<token>
)

func (b *Bot) newConfirm(ctx context.Context, i *dg.Interaction, action, projectID, clusterID string) (string, time.Time, error) {
	token := core.NewID()
	exp := b.now().Add(confirmTTL)
	err := b.kvPutJSON(ctx, nsConfirm, token, pendingConfirm{
		Action: action, ProjectID: projectID, ClusterID: clusterID,
		UserID: interactionUser(i), Expires: exp,
	})
	return token, exp, err
}

func confirmButtons(token, label string) []dg.MessageComponent {
	return []dg.MessageComponent{dg.ActionsRow{Components: []dg.MessageComponent{
		dg.Button{Label: label, Style: dg.DangerButton, CustomID: cidConfirm + token},
		dg.Button{Label: "Cancel", Style: dg.SecondaryButton, CustomID: cidCancel + token},
	}}}
}

var (
	errConfirmGone    = errors.New("this confirmation expired or was already used")
	errConfirmNotYour = errors.New("this confirmation belongs to someone else")
)

// takeConfirm consumes a confirmation. Only the user who asked for it can
// take it, once, before it expires.
func (b *Bot) takeConfirm(ctx context.Context, token, user string) (pendingConfirm, error) {
	b.cfMu.Lock()
	defer b.cfMu.Unlock()
	var pc pendingConfirm
	ok, err := b.kvGetJSON(ctx, nsConfirm, token, &pc)
	if err != nil {
		return pc, err
	}
	if !ok {
		return pc, errConfirmGone
	}
	if user == "" || pc.UserID != user {
		return pc, errConfirmNotYour
	}
	b.kvDel(ctx, nsConfirm, token)
	if !b.now().Before(pc.Expires) {
		return pc, errConfirmGone
	}
	return pc, nil
}

func (b *Bot) updateMessage(i *dg.Interaction, content string) {
	empty := []dg.MessageComponent{}
	if err := b.getAPI().Respond(i, &dg.InteractionResponse{
		Type: dg.InteractionResponseUpdateMessage,
		Data: &dg.InteractionResponseData{Content: truncate(content, msgLimit), Components: empty, AllowedMentions: noMentions()},
	}); err != nil {
		b.log.Warn("respond", "err", err)
	}
}

func (b *Bot) onConfirm(i *dg.Interaction, token string, yes bool) {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	pc, err := b.takeConfirm(ctx, token, interactionUser(i))
	switch {
	case errors.Is(err, errConfirmNotYour):
		b.ephemeral(i, "⚠️ "+err.Error()+".")
		return
	case err != nil:
		b.updateMessage(i, "⌛ "+capitalise(err.Error())+". Run the command again.")
		return
	case !yes:
		b.updateMessage(i, "Cancelled.")
		return
	case b.deps.Deployments == nil:
		b.updateMessage(i, "Deployments are not configured.")
		return
	}
	if err := b.getAPI().Respond(i, &dg.InteractionResponse{Type: dg.InteractionResponseDeferredMessageUpdate}); err != nil {
		b.log.Warn("defer", "err", err)
		return
	}
	var content string
	switch pc.Action {
	case "deploy":
		content = b.doDeploy(ctx, pc.ProjectID, pc.ClusterID)
	case "rollback":
		content = b.doRollback(ctx, pc.ProjectID, pc.ClusterID)
	default:
		content = "⚠️ Unknown action."
	}
	empty := []dg.MessageComponent{}
	content = truncate(content, msgLimit)
	if err := b.getAPI().EditResponse(i, &dg.WebhookEdit{Content: &content, Components: &empty}); err != nil {
		b.log.Warn("edit response", "err", err)
	}
}

func capitalise(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// --------------------------------------------------------------- commands

func (b *Bot) noDeployments(i *dg.Interaction) bool {
	if b.deps.Deployments == nil {
		b.respondEphemeral(i, "Deployments are not configured.", nil)
		return true
	}
	return false
}

// projectFor is the named project, else the project of the channel or
// session thread the command was used in.
func (b *Bot) projectFor(ctx context.Context, i *dg.Interaction, name string) (core.Project, error) {
	if name != "" {
		return b.resolveProject(ctx, name)
	}
	kind, id, err := b.classify(ctx, i.ChannelID)
	if err != nil {
		return core.Project{}, err
	}
	switch kind {
	case chProject:
		return b.deps.Projects.Get(ctx, id)
	case chThread:
		s, err := b.deps.Sessions.Get(ctx, id)
		if err != nil {
			return core.Project{}, err
		}
		return b.deps.Projects.Get(ctx, s.ProjectID)
	}
	return core.Project{}, errors.New("name a project, or use the command in a project channel")
}

// lastLive is the latest live deployment of the project in the cluster.
func (b *Bot) lastLive(ctx context.Context, projectID, clusterID string) (core.Deployment, bool) {
	ds, err := b.deps.Deployments.List(ctx, projectID, clusterID, 20)
	if err != nil {
		return core.Deployment{}, false
	}
	for _, d := range ds {
		if d.State == core.DeployLive {
			return d, true
		}
	}
	return core.Deployment{}, false
}

func (b *Bot) cmdDeploy(i *dg.Interaction, o cmdOpts) {
	if b.noDeployments(i) {
		return
	}
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	c, err := b.deps.Deployments.Cluster(ctx, o.str("cluster"))
	if err != nil {
		b.respondEphemeral(i, "⚠️ Unknown cluster: "+err.Error(), nil)
		return
	}
	p, err := b.projectFor(ctx, i, o.str("project"))
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	if p.Archived {
		b.respondEphemeral(i, "⚠️ "+p.Name+" is archived.", nil)
		return
	}
	// What runs in a cluster is for real, so it is always asked.
	token, exp, err := b.newConfirm(ctx, i, "deploy", p.ID, c.ID)
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	branch := p.DefaultBranch
	if branch == "" {
		branch = "default branch"
	}
	var sb strings.Builder
	sb.WriteString("⚠️ **Deploy?**\n")
	fmt.Fprintf(&sb, "Project: **%s**\nCluster: **%s**\n", p.Name, c.Name)
	fmt.Fprintf(&sb, "Commit: tip of `%s`, resolved when the deployment starts", branch)
	if d, ok := b.lastLive(ctx, p.ID, c.ID); ok {
		fmt.Fprintf(&sb, " (live now: `%s`)", shortSHA(d.Commit))
	}
	fmt.Fprintf(&sb, "\n-# Its data is backed up first. This button expires <t:%d:R>.", exp.Unix())
	b.respondEphemeral(i, sb.String(), confirmButtons(token, "Deploy"))
}

// deferred answers within Discord's 3 s with a "thinking" ephemeral reply
// and fills it in with the result of fn.
func (b *Bot) deferred(i *dg.Interaction, fn func(ctx context.Context) string) {
	b.deferredFor(i, startTimeout, fn)
}

func (b *Bot) deferredFor(i *dg.Interaction, d time.Duration, fn func(ctx context.Context) string) {
	if err := b.getAPI().Respond(i, &dg.InteractionResponse{
		Type: dg.InteractionResponseDeferredChannelMessageWithSource,
		Data: &dg.InteractionResponseData{Flags: dg.MessageFlagsEphemeral},
	}); err != nil {
		b.log.Warn("defer", "err", err)
		return
	}
	ctx, cancel := b.ctx(d)
	defer cancel()
	content := truncate(fn(ctx), msgLimit)
	if err := b.getAPI().EditResponse(i, &dg.WebhookEdit{Content: &content}); err != nil {
		b.log.Warn("edit response", "err", err)
	}
}

func deployErr(what string, err error) string {
	if errors.Is(err, core.ErrConflict) {
		return "⚠️ " + what + ": the project's services there are busy with another deployment, rollback, move or backup."
	}
	return "⚠️ " + what + ": " + err.Error()
}

func (b *Bot) where(ctx context.Context, projectID string) string {
	if ch, err := b.ensureProjectChannel(ctx, projectID); err == nil {
		return " Progress is posted in <#" + ch + ">."
	}
	return ""
}

func (b *Bot) doDeploy(ctx context.Context, projectID, clusterID string) string {
	// No session and no Ref: the tip of the default branch (core contract).
	out, err := b.deploySetup.Deploy(ctx, core.DeployRequest{ProjectID: projectID, Cluster: clusterID})
	if err != nil {
		return deployErr("Could not deploy", err)
	}
	if x := out.Session; x != nil {
		text := "🛠️ The project does not say yet what it runs. A session prepares it and then deploys it"
		if th, err := b.ensureThread(ctx, *x); err == nil {
			return text + ": <#" + th + ">"
		}
		return text + fmt.Sprintf(" (`%s`).", shortID(x.ID))
	}
	d := *out.Deployment
	cluster := b.clusterLabel(ctx, d.ClusterID)
	return fmt.Sprintf("🚀 Deploying %s to %s.%s", commitText(d.Commit), cluster, b.where(ctx, projectID))
}

func (b *Bot) doRollback(ctx context.Context, projectID, clusterID string) string {
	d, err := b.deps.Deployments.Rollback(ctx, projectID, clusterID, "")
	if err != nil {
		return deployErr("Could not roll back", err)
	}
	cluster := b.clusterLabel(ctx, d.ClusterID)
	return fmt.Sprintf("↩️ Rolling back %s.%s", cluster, b.where(ctx, projectID))
}

func (b *Bot) cmdRollback(i *dg.Interaction, o cmdOpts) {
	if b.noDeployments(i) {
		return
	}
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	c, err := b.deps.Deployments.Cluster(ctx, o.str("cluster"))
	if err != nil {
		b.respondEphemeral(i, "⚠️ Unknown cluster: "+err.Error(), nil)
		return
	}
	p, err := b.projectFor(ctx, i, o.str("project"))
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	live, ok := b.lastLive(ctx, p.ID, c.ID)
	if !ok {
		b.respondEphemeral(i, fmt.Sprintf("Nothing to roll back: %s has no live deployment in %s.", p.Name, c.Name), nil)
		return
	}
	token, exp, err := b.newConfirm(ctx, i, "rollback", p.ID, c.ID)
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	var sb strings.Builder
	sb.WriteString("↩️ **Roll back?**\n")
	fmt.Fprintf(&sb, "Project: **%s**\nCluster: **%s**\n", p.Name, c.Name)
	fmt.Fprintf(&sb, "Live now: `%s` since %s; returns to the version that ran before it.\n", shortSHA(live.Commit), discordTime(orNow(live.EndedAt, live.StartedAt)))
	fmt.Fprintf(&sb, "-# Data is not touched. This button expires <t:%d:R>.", exp.Unix())
	b.respondEphemeral(i, sb.String(), confirmButtons(token, "Roll back"))
}

func deployIcon(s core.DeploymentState) string {
	switch s {
	case core.DeployLive:
		return "✅"
	case core.DeployFailed:
		return "❌"
	case core.DeployRolledBack:
		return "↩️"
	case core.DeployCanceled:
		return "🚫"
	}
	return "⏳"
}

func (b *Bot) cmdClusters(i *dg.Interaction) {
	if b.noDeployments(i) {
		return
	}
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	cs, err := b.deps.Deployments.Clusters(ctx)
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	names := b.projectNames(ctx)
	var lines []string
	for _, c := range cs {
		l := fmt.Sprintf("• **%s** · %d machine%s · %d service%s", c.Name, len(c.Machines), plural(len(c.Machines)), len(c.Services), plural(len(c.Services)))
		for _, m := range c.Machines {
			if !m.Reachable {
				l += "\n  🔴 " + m.Name + " does not answer"
			}
		}
		if ds, err := b.deps.Deployments.List(ctx, "", c.ID, 1); err == nil && len(ds) > 0 {
			d := ds[0]
			l += fmt.Sprintf("\n  -# last: %s %s `%s` %s", deployIcon(d.State), names[d.ProjectID], shortSHA(d.Commit), discordTime(d.StartedAt))
		}
		lines = append(lines, l)
	}
	b.respondEphemeral(i, fitLines(fmt.Sprintf("**Clusters** (%d)", len(cs)), lines, msgLimit), nil)
}

func (b *Bot) cmdDeployments(i *dg.Interaction, o cmdOpts) {
	if b.noDeployments(i) {
		return
	}
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	var pid, cid string
	if s := o.str("project"); s != "" {
		p, err := b.resolveProject(ctx, s)
		if err != nil {
			b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
			return
		}
		pid = p.ID
	}
	if s := o.str("cluster"); s != "" {
		c, err := b.deps.Deployments.Cluster(ctx, s)
		if err != nil {
			b.respondEphemeral(i, "⚠️ Unknown cluster: "+err.Error(), nil)
			return
		}
		cid = c.ID
	}
	ds, err := b.deps.Deployments.List(ctx, pid, cid, 15)
	if err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	names := b.projectNames(ctx)
	cnames := map[string]string{}
	if cs, err := b.deps.Deployments.Clusters(ctx); err == nil {
		for _, c := range cs {
			cnames[c.ID] = c.Name
		}
	}
	var lines []string
	for _, d := range ds {
		l := fmt.Sprintf("• %s `%s` %s → **%s** · %s · %s", deployIcon(d.State), shortSHA(d.Commit), names[d.ProjectID], cnames[d.ClusterID], d.State, discordTime(d.StartedAt))
		if d.State == core.DeployFailed && d.Error != "" {
			l += "\n  -# " + truncate(firstLine(d.Error), 150)
		}
		lines = append(lines, l)
	}
	b.respondEphemeral(i, fitLines(fmt.Sprintf("**Deployments** (%d)", len(ds)), lines, msgLimit), nil)
}
