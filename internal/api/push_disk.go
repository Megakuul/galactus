package api

import (
	"encoding/json"
	"fmt"
	"net/url"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/megakuul/galactus/internal/core"
)

// A node whose disk is full takes no jobs. Its helper removes what Galactus
// left there within minutes; if that was not enough only its owner can help
// and is told once.
const (
	nsPushDisk = "api.push.disk" // node ID -> diskNotice

	diskNoticeAfter = 20 * time.Minute
	// A disk that hovers around the limit is told of once a day at most.
	diskNoticeAgain = 24 * time.Hour
)

type diskNotice struct {
	At time.Time `json:"at"`
	// Over: there was room again since.
	Over bool `json:"over,omitempty"`

	lowSince time.Time
}

// diskNotice is what is known about a node; only the bus loop uses it.
func (p *pusher) diskNotice(node string) *diskNotice {
	d := p.fullDisks[node]
	if d == nil {
		d = &diskNotice{}
		if raw, err := p.s.deps.Store.KVGet(p.s.ctx, nsPushDisk, node); err == nil {
			_ = json.Unmarshal(raw, d)
		}
		p.fullDisks[node] = d
	}
	return d
}

func (p *pusher) saveDiskNotice(node string, d *diskNotice) {
	raw, _ := json.Marshal(d)
	if err := p.s.deps.Store.KVPut(p.s.ctx, nsPushDisk, node, raw); err != nil {
		p.s.log.Warn("api: storing that a full disk was announced failed", "node", node, "err", err)
	}
}

func (p *pusher) forNode(n core.Node) *pushPayload {
	if n.ID == "" || !n.Online || !n.Load.DiskLow {
		return nil
	}
	d, now := p.diskNotice(n.ID), p.s.now()
	if d.lowSince.IsZero() {
		d.lowSince = now
	}
	if now.Sub(d.lowSince) < diskNoticeAfter || !d.At.IsZero() && (!d.Over || now.Sub(d.At) < diskNoticeAgain) {
		return nil
	}
	d.At, d.Over = now, false
	p.saveDiskNotice(n.ID, d)
	return &pushPayload{
		Title:   "Disk of " + n.Name + " is full",
		Body:    truncate(fmt.Sprintf("%s runs no jobs until there is room again. Removing what Galactus no longer needs there was not enough: free some space on the machine.", n.Name), maxPushBody),
		URL:     "/nodes/" + url.PathEscape(n.ID),
		Tag:     "disk-" + n.ID,
		Kind:    "node",
		urgency: webpush.UrgencyNormal,
	}
}

// diskSettled returns the tag of the notice about a node that has room again.
func (p *pusher) diskSettled(n core.Node) []string {
	if n.ID == "" || !n.Online || n.Load.DiskLow {
		return nil
	}
	d := p.diskNotice(n.ID)
	d.lowSince = time.Time{}
	if d.At.IsZero() || d.Over {
		return nil
	}
	d.Over = true
	p.saveDiskNotice(n.ID, d)
	return []string{"disk-" + n.ID}
}
