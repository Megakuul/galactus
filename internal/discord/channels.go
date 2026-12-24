package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/core"
)

// ---------------------------------------------------------------- KV helpers

func (b *Bot) kvGet(ctx context.Context, ns, key string) (string, error) {
	v, err := b.deps.Store.KVGet(ctx, ns, key)
	if errors.Is(err, core.ErrNotFound) {
		return "", nil
	}
	return string(v), err
}

func (b *Bot) kvPut(ctx context.Context, ns, key, val string) error {
	return b.deps.Store.KVPut(ctx, ns, key, []byte(val))
}

func (b *Bot) kvDel(ctx context.Context, ns, key string) {
	if err := b.deps.Store.KVDelete(ctx, ns, key); err != nil && !errors.Is(err, core.ErrNotFound) {
		b.log.Warn("kv delete", "ns", ns, "key", key, "err", err)
	}
}

func (b *Bot) kvGetJSON(ctx context.Context, ns, key string, v any) (bool, error) {
	raw, err := b.deps.Store.KVGet(ctx, ns, key)
	if errors.Is(err, core.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, v)
}

func (b *Bot) kvPutJSON(ctx context.Context, ns, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return b.deps.Store.KVPut(ctx, ns, key, raw)
}

// keyFor finds the key whose value is val (reverse lookup in a small map).
func (b *Bot) keyFor(ctx context.Context, ns, val string) (string, error) {
	m, err := b.deps.Store.KVList(ctx, ns)
	if err != nil {
		return "", err
	}
	for k, v := range m {
		if string(v) == val {
			return k, nil
		}
	}
	return "", nil
}

// ------------------------------------------------------------------- routing

// channelKind tells what a channel is to the bot.
type channelKind int

const (
	chUnknown channelKind = iota
	chInbox
	chProject
	chThread
)

func (b *Bot) classify(ctx context.Context, channelID string) (channelKind, string, error) {
	inbox, err := b.kvGet(ctx, nsMeta, "inbox")
	if err != nil {
		return chUnknown, "", err
	}
	if inbox != "" && inbox == channelID {
		return chInbox, "", nil
	}
	sid, err := b.kvGet(ctx, nsThreadSession, channelID)
	if err != nil {
		return chUnknown, "", err
	}
	if sid != "" {
		return chThread, sid, nil
	}
	pid, err := b.keyFor(ctx, nsProjectChan, channelID)
	if err != nil {
		return chUnknown, "", err
	}
	if pid != "" {
		return chProject, pid, nil
	}
	return chUnknown, "", nil
}

// forgetChannel drops every mapping that points at a channel the user
// deleted, so the next use creates a fresh one.
func (b *Bot) forgetChannel(ctx context.Context, id string) {
	b.chMu.Lock()
	defer b.chMu.Unlock()
	b.forgetChannelLocked(ctx, id)
}

func (b *Bot) forgetChannelLocked(ctx context.Context, id string) {
	for _, k := range []string{"category", "inbox"} {
		if v, _ := b.kvGet(ctx, nsMeta, k); v == id {
			b.kvDel(ctx, nsMeta, k)
		}
	}
	if pid, _ := b.keyFor(ctx, nsProjectChan, id); pid != "" {
		b.kvDel(ctx, nsProjectChan, pid)
	}
	if sid, _ := b.kvGet(ctx, nsThreadSession, id); sid != "" {
		b.kvDel(ctx, nsThreadSession, id)
		b.kvDel(ctx, nsSessionThread, sid)
	}
}

// ----------------------------------------------------------------- structure

// syncChannels drops mappings to channels that no longer exist (deleted
// while the bot was offline) and creates channels for all live projects.
func (b *Bot) syncChannels(ctx context.Context) error {
	api := b.getAPI()
	b.chMu.Lock()
	defer b.chMu.Unlock()
	chans, err := api.GuildChannels(b.cfg.GuildID)
	if err != nil {
		return err
	}
	exists := map[string]bool{}
	for _, c := range chans {
		exists[c.ID] = true
	}
	for _, k := range []string{"category", "inbox"} {
		if v, _ := b.kvGet(ctx, nsMeta, k); v != "" && !exists[v] {
			b.kvDel(ctx, nsMeta, k)
		}
	}
	mapped, err := b.deps.Store.KVList(ctx, nsProjectChan)
	if err != nil {
		return err
	}
	for pid, cid := range mapped {
		if !exists[string(cid)] {
			b.kvDel(ctx, nsProjectChan, pid)
		}
	}
	if _, err := b.ensureInboxLocked(ctx, chans); err != nil {
		return err
	}
	projects, err := b.deps.Projects.List(ctx)
	if err != nil {
		return err
	}
	for _, p := range projects {
		if p.Archived {
			// Marked here as well, for archives the bus did not deliver.
			if err := b.markArchivedLocked(ctx, p); err != nil {
				b.log.Warn("mark archived", "project", p.ID, "err", err)
			}
			continue
		}
		if _, err := b.ensureProjectChannelLocked(ctx, p, chans); err != nil {
			b.log.Warn("project channel", "project", p.ID, "err", err)
		}
	}
	return nil
}

// onProject keeps the channel list current without waiting for the next
// reconcile: a new project gets its channel at once, an archived one is
// marked (not deleted: its history stays readable).
func (b *Bot) onProject(ctx context.Context, p core.Project) {
	if p.ID == "" {
		return
	}
	b.chMu.Lock()
	defer b.chMu.Unlock()
	var err error
	if p.Archived {
		err = b.markArchivedLocked(ctx, p)
	} else {
		if _, err = b.ensureProjectChannelLocked(ctx, p, nil); err == nil {
			err = b.unmarkArchivedLocked(ctx, p)
		}
	}
	if err != nil {
		b.log.Warn("project update", "project", p.ID, "err", err)
	}
}

const archivedPrefix = "📦 Archived · "

func projectTopic(p core.Project) string {
	topic := p.Name
	if p.GitHubRepo != "" {
		topic += " (" + p.GitHubRepo + ")"
	}
	return truncate(topic, 900) + " · " + projectMarker(p.ID)
}

// markArchivedLocked marks the channel once: topic prefix and a notice. The
// marker stays in the topic, so the channel is adopted again if the project
// is unarchived.
func (b *Bot) markArchivedLocked(ctx context.Context, p core.Project) error {
	ch, err := b.kvGet(ctx, nsProjectChan, p.ID)
	if err != nil || ch == "" {
		return err
	}
	if done, err := b.kvGet(ctx, nsArchived, p.ID); err != nil || done != "" {
		return err
	}
	api := b.getAPI()
	if _, err := api.EditChannel(ch, &dg.ChannelEdit{Topic: archivedPrefix + projectTopic(p)}); err != nil {
		if isUnknown(err) {
			b.forgetChannelLocked(ctx, ch)
			return nil
		}
		return err
	}
	if _, err := api.Send(ch, &dg.MessageSend{
		Content:         "📦 **Project archived.** No new posts will appear here; the history stays.",
		AllowedMentions: noMentions(),
	}); err != nil {
		b.log.Warn("archive notice", "err", err)
	}
	return b.kvPut(ctx, nsArchived, p.ID, b.now().UTC().Format(time.RFC3339))
}

func (b *Bot) unmarkArchivedLocked(ctx context.Context, p core.Project) error {
	done, err := b.kvGet(ctx, nsArchived, p.ID)
	if err != nil || done == "" {
		return err
	}
	ch, err := b.kvGet(ctx, nsProjectChan, p.ID)
	if err != nil {
		return err
	}
	if ch != "" {
		if _, err := b.getAPI().EditChannel(ch, &dg.ChannelEdit{Topic: projectTopic(p)}); err != nil && !isUnknown(err) {
			return err
		}
	}
	b.kvDel(ctx, nsArchived, p.ID)
	return nil
}

// ensureCategoryLocked returns the "galactus" category, adopting one with
// that name if the KV entry is gone, and moves orphaned bot channels back
// into it when it had to be recreated.
func (b *Bot) ensureCategoryLocked(ctx context.Context, chans []*dg.Channel) (string, error) {
	if id, err := b.kvGet(ctx, nsMeta, "category"); err != nil || id != "" {
		return id, err
	}
	api := b.getAPI()
	var id string
	for _, c := range chans {
		if c.Type == dg.ChannelTypeGuildCategory && strings.EqualFold(c.Name, categoryName) {
			id = c.ID
			break
		}
	}
	if id == "" {
		c, err := api.CreateChannel(b.cfg.GuildID, dg.GuildChannelCreateData{Name: categoryName, Type: dg.ChannelTypeGuildCategory})
		if err != nil {
			return "", fmt.Errorf("create category: %w", err)
		}
		id = c.ID
	}
	if err := b.kvPut(ctx, nsMeta, "category", id); err != nil {
		return "", err
	}
	// Channels whose category was deleted by hand are left without a parent.
	ours := map[string]bool{}
	if v, _ := b.kvGet(ctx, nsMeta, "inbox"); v != "" {
		ours[v] = true
	}
	if m, err := b.deps.Store.KVList(ctx, nsProjectChan); err == nil {
		for _, v := range m {
			ours[string(v)] = true
		}
	}
	for _, c := range chans {
		if ours[c.ID] && c.ParentID == "" {
			if _, err := api.EditChannel(c.ID, &dg.ChannelEdit{ParentID: id}); err != nil {
				b.log.Warn("move channel into category", "channel", c.ID, "err", err)
			}
		}
	}
	return id, nil
}

func (b *Bot) listIfNil(chans []*dg.Channel) ([]*dg.Channel, error) {
	if chans != nil {
		return chans, nil
	}
	return b.getAPI().GuildChannels(b.cfg.GuildID)
}

func (b *Bot) ensureInbox(ctx context.Context) (string, error) {
	b.chMu.Lock()
	defer b.chMu.Unlock()
	return b.ensureInboxLocked(ctx, nil)
}

func (b *Bot) ensureInboxLocked(ctx context.Context, chans []*dg.Channel) (string, error) {
	if id, err := b.kvGet(ctx, nsMeta, "inbox"); err != nil || id != "" {
		return id, err
	}
	chans, err := b.listIfNil(chans)
	if err != nil {
		return "", err
	}
	cat, err := b.ensureCategoryLocked(ctx, chans)
	if err != nil {
		return "", err
	}
	var id string
	for _, c := range chans {
		if c.Type == dg.ChannelTypeGuildText && strings.Contains(c.Topic, inboxMarker) {
			id = c.ID
			break
		}
	}
	if id == "" {
		c, err := b.getAPI().CreateChannel(b.cfg.GuildID, dg.GuildChannelCreateData{
			Name: inboxName, Type: dg.ChannelTypeGuildText, ParentID: cat,
			Topic: "Unsorted ideas and notices. " + inboxMarker,
		})
		if err != nil {
			return "", fmt.Errorf("create inbox channel: %w", err)
		}
		id = c.ID
	}
	return id, b.kvPut(ctx, nsMeta, "inbox", id)
}

const inboxMarker = "galactus:inbox"

// projectMarker is put in the channel topic so a channel can be adopted
// again if the KV entry is lost. The channel name is free for the user to
// change; the bot only goes by IDs.
func projectMarker(id string) string { return "galactus:project:" + id }

func (b *Bot) ensureProjectChannel(ctx context.Context, projectID string) (string, error) {
	if id, err := b.kvGet(ctx, nsProjectChan, projectID); err != nil || id != "" {
		return id, err
	}
	p, err := b.deps.Projects.Get(ctx, projectID)
	if err != nil {
		return "", err
	}
	b.chMu.Lock()
	defer b.chMu.Unlock()
	return b.ensureProjectChannelLocked(ctx, p, nil)
}

func (b *Bot) ensureProjectChannelLocked(ctx context.Context, p core.Project, chans []*dg.Channel) (string, error) {
	if id, err := b.kvGet(ctx, nsProjectChan, p.ID); err != nil || id != "" {
		return id, err
	}
	chans, err := b.listIfNil(chans)
	if err != nil {
		return "", err
	}
	cat, err := b.ensureCategoryLocked(ctx, chans)
	if err != nil {
		return "", err
	}
	marker := projectMarker(p.ID)
	var id string
	for _, c := range chans {
		if c.Type == dg.ChannelTypeGuildText && strings.Contains(c.Topic, marker) {
			id = c.ID
			break
		}
	}
	if id == "" {
		c, err := b.getAPI().CreateChannel(b.cfg.GuildID, dg.GuildChannelCreateData{
			Name: channelName(p), Type: dg.ChannelTypeGuildText, ParentID: cat,
			Topic: projectTopic(p),
		})
		if err != nil {
			return "", fmt.Errorf("create project channel: %w", err)
		}
		id = c.ID
	}
	return id, b.kvPut(ctx, nsProjectChan, p.ID, id)
}

func channelName(p core.Project) string {
	src := p.Slug
	if src == "" {
		src = p.Name
	}
	var sb strings.Builder
	for _, r := range strings.ToLower(src) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-' || r == '_':
			sb.WriteRune(r)
		case r == ' ' || r == '.':
			sb.WriteByte('-')
		}
	}
	name := strings.Trim(sb.String(), "-")
	if name == "" {
		name = "project-" + shortID(p.ID)
	}
	return truncate(name, 100)
}

// ensureThread returns the thread of a session, creating it in the
// project channel if needed.
func (b *Bot) ensureThread(ctx context.Context, s core.Session) (string, error) {
	if id, err := b.kvGet(ctx, nsSessionThread, s.ID); err != nil || id != "" {
		return id, err
	}
	parent, err := b.ensureProjectChannel(ctx, s.ProjectID)
	if err != nil {
		return "", err
	}
	b.chMu.Lock()
	defer b.chMu.Unlock()
	if id, err := b.kvGet(ctx, nsSessionThread, s.ID); err != nil || id != "" {
		return id, err
	}
	th, err := b.getAPI().StartThread(parent, &dg.ThreadStart{
		Name:                threadName(s),
		AutoArchiveDuration: 10080, // a week: sessions outlive the default hour easily
		Type:                dg.ChannelTypeGuildPublicThread,
	})
	if isUnknown(err) {
		// The project channel was deleted by hand while we were away.
		b.forgetChannelLocked(ctx, parent)
		return "", fmt.Errorf("project channel vanished: %w", err)
	}
	if err != nil {
		return "", fmt.Errorf("create thread: %w", err)
	}
	if err := b.kvPut(ctx, nsSessionThread, s.ID, th.ID); err != nil {
		return "", err
	}
	if err := b.kvPut(ctx, nsThreadSession, th.ID, s.ID); err != nil {
		return "", err
	}
	intro := fmt.Sprintf("Session `%s` · %s", shortID(s.ID), s.Agent)
	if s.Branch != "" {
		intro += " · branch `" + s.Branch + "`"
	}
	intro += "\n-# Messages here go to the agent."
	if _, err := b.getAPI().Send(th.ID, &dg.MessageSend{Content: intro, AllowedMentions: noMentions()}); err != nil {
		b.log.Warn("thread intro", "err", err)
	}
	return th.ID, nil
}

// postToProject posts to a project's channel, recreating it once if it was
// deleted by hand.
func (b *Bot) postToProject(ctx context.Context, projectID string, chunks []string, mention bool) ([]*dg.Message, error) {
	for attempt := 0; ; attempt++ {
		ch, err := b.ensureProjectChannel(ctx, projectID)
		if err != nil {
			return nil, err
		}
		msgs, err := b.sendChunks(ch, chunks, nil, mention)
		if isUnknown(err) && attempt == 0 && len(msgs) == 0 {
			b.forgetChannel(ctx, ch)
			continue
		}
		return msgs, err
	}
}

func threadName(s core.Session) string {
	name := strings.TrimSpace(firstLine(s.Title))
	if name == "" {
		name = "session " + shortID(s.ID)
	}
	return truncate(name, 100)
}

// postToSession posts content to the session's thread, recreating the
// thread once if it was deleted by hand.
func (b *Bot) postToSession(ctx context.Context, sessionID string, chunks []string, mention bool) ([]*dg.Message, error) {
	return b.postToSessionFile(ctx, sessionID, chunks, mention, nil)
}

func (b *Bot) postToSessionFile(ctx context.Context, sessionID string, chunks []string, mention bool, file *attachment) ([]*dg.Message, error) {
	var files []attachment
	if file != nil {
		files = append(files, *file)
	}
	for attempt := 0; ; attempt++ {
		s, err := b.deps.Sessions.Get(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		th, err := b.ensureThread(ctx, s)
		if err != nil {
			return nil, err
		}
		msgs, err := b.sendChunks(th, chunks, nil, mention, files...)
		if isUnknown(err) && attempt == 0 && len(msgs) == 0 {
			b.forgetChannel(ctx, th)
			continue
		}
		return msgs, err
	}
}

// attachment is a file uploaded with a message. It holds bytes, not a
// reader, so a retry can send it again.
type attachment struct {
	Name, ContentType string
	Data              []byte
}

// sendChunks posts the chunks in order; components and files go on the
// last one. Without mention they are silent messages: Discord would otherwise
// still notify whoever has all messages of the channel turned on.
func (b *Bot) sendChunks(channelID string, chunks []string, comps []dg.MessageComponent, mention bool, files ...attachment) ([]*dg.Message, error) {
	var out []*dg.Message
	for i, c := range chunks {
		m := &dg.MessageSend{Content: c, AllowedMentions: b.mentions(mention)}
		if !mention {
			m.Flags = dg.MessageFlagsSuppressNotifications
		}
		if i == len(chunks)-1 {
			m.Components = comps
			for _, f := range files {
				m.Files = append(m.Files, &dg.File{Name: f.Name, ContentType: f.ContentType, Reader: bytes.NewReader(f.Data)})
			}
		}
		msg, err := b.getAPI().Send(channelID, m)
		if err != nil {
			return out, err
		}
		out = append(out, msg)
	}
	return out, nil
}

// mentions never allows @everyone or roles: agent text is untrusted and
// may contain them. During quiet hours the user is not pinged either; the
// "<@user>" text still renders, it just does not notify.
func (b *Bot) mentions(user bool) *dg.MessageAllowedMentions {
	if user && !b.quietNow() {
		return &dg.MessageAllowedMentions{Users: []string{b.cfg.UserID}}
	}
	return noMentions()
}

func noMentions() *dg.MessageAllowedMentions {
	return &dg.MessageAllowedMentions{Parse: []dg.AllowedMentionType{}}
}

func (b *Bot) userMention() string { return "<@" + b.cfg.UserID + ">" }
