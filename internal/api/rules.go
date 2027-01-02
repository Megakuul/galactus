package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/core"
)

// maxRules bounds the rules written in the console, in bytes: they are read
// with every turn, and Codex gets them on its command line.
const maxRules = 32 << 10

// Rules backs /settings/rules: what every agent is told in every project.
type Rules struct {
	// Get returns the text and the repository in force, "" for none.
	Get func() (text, repo string)
	// Set stores both; sessions that are open get them at their next turn.
	Set func(text, repo string) error
	// Fixed: the server's configuration names the repository.
	Fixed bool
	// Check says why a repository cannot be used.
	Check func(ctx context.Context, repo string) error
	// Problem is what is wrong with the one in force, "" for nothing.
	Problem func(ctx context.Context) string
}

type rulesView struct {
	Text       string `json:"text"`
	Repository string `json:"repository"`
	// RepositoryFixed: it is set in the server's configuration, not here.
	RepositoryFixed bool   `json:"repository_fixed"`
	MaxBytes        int    `json:"max_bytes"`
	Problem         string `json:"problem,omitempty"`
}

func (s *Server) getRules(w http.ResponseWriter, r *http.Request) {
	c := s.deps.Rules
	if c == nil {
		missing(w, "rules for all projects")
		return
	}
	v := rulesView{RepositoryFixed: c.Fixed, MaxBytes: maxRules, Problem: c.Problem(r.Context())}
	v.Text, v.Repository = c.Get()
	writeJSON(w, http.StatusOK, v)
}

// repoName accepts the address of a repository on GitHub for its owner/name.
func repoName(s string) string {
	s = strings.TrimSpace(s)
	for _, p := range []string{"https://", "http://", "www.", "github.com/", "git@github.com:"} {
		s = strings.TrimPrefix(s, p)
	}
	return strings.TrimSuffix(strings.TrimSuffix(s, "/"), ".git")
}

// forAll refuses somebody who wants to change what agents are told or held to in
// every project, where others than they decide what is delivered: the work of an
// owner follows it without asking. Whoever runs the installation, its
// longest-serving administrator, may.
func (s *Server) forAll(r *http.Request) error {
	if s.access.Operator(r.Context()) == currentUser(r).ID {
		return nil
	}
	all, err := s.deps.Projects.List(r.Context())
	if err != nil {
		return err
	}
	for _, p := range all {
		if err := s.approvals.ByHand(r.Context(), p.ID); err != nil {
			return fmt.Errorf("this holds in all projects, also in %s: %w. The administrator who has been here longest can change it", p.Name, err)
		}
	}
	return nil
}

// putRules changes the fields that are given.
func (s *Server) putRules(w http.ResponseWriter, r *http.Request) {
	c := s.deps.Rules
	if c == nil {
		missing(w, "rules for all projects")
		return
	}
	if err := s.forAll(r); err != nil {
		s.writeErr(w, r, err)
		return
	}
	var in struct {
		Text       *string `json:"text"`
		Repository *string `json:"repository"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	text, repo := c.Get()
	err := func() error {
		if in.Text != nil {
			text = strings.TrimSpace(strings.ReplaceAll(*in.Text, "\r\n", "\n"))
			if len(text) > maxRules {
				return fmt.Errorf("%w: the rules have %d KB, more than the %d KB that fit. Agents read them with every turn; keep what belongs to one project in its repository", core.ErrInvalid, len(text)>>10, maxRules>>10)
			}
			if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
				return fmt.Errorf("%w: the rules are not plain text", core.ErrInvalid)
			}
		}
		if in.Repository != nil {
			next := repoName(*in.Repository)
			switch {
			case next == repo:
			case c.Fixed:
				return fmt.Errorf("%w: the repository is set in the server's configuration", core.ErrConflict)
			case next != "":
				if err := c.Check(r.Context(), next); err != nil {
					return err
				}
			}
			repo = next
		}
		if c.Fixed {
			repo = "" // not a choice made here
		}
		return c.Set(text, repo)
	}()
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.getRules(w, r)
}
