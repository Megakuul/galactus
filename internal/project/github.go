package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// githubClient is the minimal REST client Galactus needs: create a
// repository, find, create and update pull requests.
type githubClient struct {
	base  string
	token string
	http  *http.Client
	// installation: the token is that of an app where it is installed, so
	// there is no user behind it. nil for a user's token.
	installation *core.GitHubInstallation
}

// github is a client with the token for repo ("owner/name", or an owner
// alone); "" takes the main token.
func (s *Service) github(ctx context.Context, repo string) (*githubClient, error) {
	tok, err := s.token(ctx, repo)
	if err != nil {
		return nil, err
	}
	if tok == "" {
		if owner, _, _ := strings.Cut(repo, "/"); owner != "" && s.hasApps() {
			return nil, fmt.Errorf("no access to the GitHub repositories of %s: install the GitHub App there, or set a token under Settings > Integrations", owner)
		}
		return nil, errors.New("no GitHub token configured: set one, or a GitHub App, in the console under Settings > Integrations (or github_token_file in the configuration)")
	}
	return s.githubWith(tok), nil
}

func (s *Service) githubWith(token string) *githubClient {
	hc := s.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	return &githubClient{base: strings.TrimRight(s.GitHubAPI, "/"), token: token, http: hc}
}

// GitHubLogin asks GitHub who token authenticates as (GET /user) and
// returns the login. With an empty token the one in force is checked. The
// error of a token GitHub refuses carries GitHub's message and wraps
// core.ErrInvalid; any other failure (network, GitHub down) does not. The
// token is in neither.
func (s *Service) GitHubLogin(ctx context.Context, token string) (string, error) {
	if token == "" {
		gh, err := s.github(ctx, "")
		if err != nil {
			return "", err
		}
		token = gh.token
	}
	var me struct {
		Login string `json:"login"`
	}
	if err := s.githubWith(token).do(ctx, http.MethodGet, "/user", nil, &me); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden) {
			return "", fmt.Errorf("%w: GitHub did not accept the token: %s", core.ErrInvalid, scrubToken(ae.Message, token))
		}
		return "", errors.New(scrubToken(err.Error(), token))
	}
	if me.Login == "" {
		return "", errors.New("github: GET /user returned no login")
	}
	return me.Login, nil
}

type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("github: %d %s", e.Status, e.Message)
}

func (c *githubClient) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("github %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
			Errors  []struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		json.Unmarshal(data, &e)
		msg := e.Message
		for _, x := range e.Errors {
			if x.Message != "" {
				msg += ": " + x.Message
			}
		}
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return &apiError{Status: resp.StatusCode, Message: msg}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// createRepo creates a private, empty repository under owner (the token's
// user or an organisation) and returns "owner/name".
func (c *githubClient) createRepo(ctx context.Context, owner, name, description string) (string, error) {
	personal := false
	if c.installation != nil {
		personal = c.installation.Personal
	} else {
		var me struct {
			Login string `json:"login"`
		}
		if err := c.do(ctx, http.MethodGet, "/user", nil, &me); err != nil {
			return "", err
		}
		personal = strings.EqualFold(me.Login, owner)
	}
	path := "/orgs/" + url.PathEscape(owner) + "/repos"
	if personal {
		path = "/user/repos"
	}
	in := map[string]any{"name": name, "description": description, "private": true, "auto_init": false}
	var out struct {
		FullName string `json:"full_name"`
	}
	if err := c.do(ctx, http.MethodPost, path, in, &out); err != nil {
		var ae *apiError
		if c.installation != nil && errors.As(err, &ae) && ae.Status == http.StatusForbidden {
			if personal {
				return "", invalid("GitHub does not let the app create repositories in the personal account %s: create %s/%s on GitHub and link it, or set a personal access token under Settings > Integrations", owner, owner, name)
			}
			return "", invalid("GitHub does not let the app create repositories for %s: give it the permission Administration (read and write) and accept the change there", owner)
		}
		if errors.As(err, &ae) && ae.Status == http.StatusUnprocessableEntity {
			// Above all: the name is taken.
			return "", invalid("GitHub did not create the repository %s/%s: %s", owner, name, ae.Message)
		}
		return "", fmt.Errorf("create repository %s/%s: %w", owner, name, err)
	}
	if !validRepo(out.FullName) {
		return "", fmt.Errorf("create repository: unexpected full_name %q", out.FullName)
	}
	return out.FullName, nil
}

type ghPull struct {
	Number  int    `json:"number"`
	HTMLURL string `json:"html_url"`
	Title   string `json:"title"`
	Head    struct {
		Ref string `json:"ref"`
	} `json:"head"`
}

func (p ghPull) core() core.PullRequest {
	return core.PullRequest{Number: p.Number, URL: p.HTMLURL, Branch: p.Head.Ref, Title: p.Title}
}

// upsertPR updates the open pull request of branch or creates one.
func (c *githubClient) upsertPR(ctx context.Context, repo, branch, base, title, body string) (core.PullRequest, error) {
	open, err := c.openPulls(ctx, repo, branch)
	if err != nil {
		return core.PullRequest{}, err
	}
	var pr ghPull
	if len(open) > 0 {
		in := map[string]any{"title": title, "body": body}
		if err := c.do(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", repo, open[0].Number), in, &pr); err != nil {
			return core.PullRequest{}, err
		}
	} else {
		in := map[string]any{"title": title, "body": body, "head": branch, "base": base}
		if err := c.do(ctx, http.MethodPost, "/repos/"+repo+"/pulls", in, &pr); err != nil {
			return core.PullRequest{}, err
		}
	}
	return pr.core(), nil
}
