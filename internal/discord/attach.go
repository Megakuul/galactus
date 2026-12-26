package discord

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	dg "github.com/bwmarrin/discordgo"
)

// fileAdder is optionally implemented by core.Sessions: it copies a file
// into the session's working tree and returns the path the agent sees.
type fileAdder interface {
	AddFile(ctx context.Context, sessionID, name string, r io.Reader) (string, error)
}

// discordCDNHosts are the only hosts attachments are fetched from. A
// message's attachment URL is set by Discord, but the allowlist keeps the
// bot from ever being a fetcher for arbitrary URLs (internal services of
// the control plane included).
var discordCDNHosts = []string{"cdn.discordapp.com", "media.discordapp.net"}

const (
	// maxAttachmentBytes caps one download. Discord's own upload limit for
	// a server without boosts is 10 MiB; Nitro users can send more.
	maxAttachmentBytes = 25 << 20
	downloadTimeout    = time.Minute
	maxRedirects       = 3
)

// fileRef is what the bot keeps of an attachment until it is fetched.
type fileRef struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Size int    `json:"size"`
}

func fileRefs(m *dg.Message) []fileRef {
	var out []fileRef
	for _, a := range m.Attachments {
		if a != nil && a.URL != "" {
			out = append(out, fileRef{Name: a.Filename, URL: a.URL, Size: a.Size})
		}
	}
	return out
}

func (b *Bot) downloadClient() *http.Client {
	return &http.Client{
		Timeout: downloadTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("too many redirects")
			}
			return b.checkURL(req.URL)
		},
	}
}

func (b *Bot) checkURL(u *url.URL) error {
	if u.Scheme != "https" {
		return fmt.Errorf("refusing %s URL", u.Scheme)
	}
	if !slices.Contains(b.cdnHosts, strings.ToLower(u.Hostname())) {
		return fmt.Errorf("refusing host %q: not Discord's CDN", u.Hostname())
	}
	return nil
}

// download fetches an attachment within the size cap.
func (b *Bot) download(ctx context.Context, f fileRef) ([]byte, error) {
	if f.Size > maxAttachmentBytes {
		return nil, fmt.Errorf("%s is larger than the %s taken from Discord; attach it in the console, which takes larger files", f.Name, humanBytes(maxAttachmentBytes))
	}
	u, err := url.Parse(f.URL)
	if err != nil {
		return nil, err
	}
	if err := b.checkURL(u); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := b.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAttachmentBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxAttachmentBytes {
		return nil, fmt.Errorf("%s is larger than the %s taken from Discord; attach it in the console, which takes larger files", f.Name, humanBytes(maxAttachmentBytes))
	}
	return data, nil
}

// safeName keeps only the base name; the session decides where it goes.
func safeName(name string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "." || name == "/" || name == ".." || name == "" {
		return "attachment"
	}
	return name
}

// withFiles copies the attachments into the session when Sessions can take
// files, and replaces their URLs in text with the returned paths. Without
// that capability, or for a file that fails, the URL stays.
func (b *Bot) withFiles(ctx context.Context, sessionID, text string, refs []fileRef) string {
	adder, ok := b.deps.Sessions.(fileAdder)
	if !ok || len(refs) == 0 {
		return text
	}
	for _, f := range refs {
		var p string
		data, err := b.download(ctx, f)
		if err == nil {
			p, err = adder.AddFile(ctx, sessionID, safeName(f.Name), bytes.NewReader(data))
		}
		if err != nil {
			b.log.Warn("attachment", "name", f.Name, "err", err)
			text += fmt.Sprintf("\n(%s could not be copied into the session: %v)", f.Name, err)
			continue
		}
		ref := "attached file `" + p + "`"
		if strings.Contains(text, f.URL) {
			text = strings.Replace(text, f.URL, ref, 1)
		} else {
			text += "\n" + ref
		}
	}
	return text
}
