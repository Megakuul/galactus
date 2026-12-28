package project

// Audience profiles: who a project is written for (core.Project.Audience).
//
// A profile is an instruction document of about 40 lines that every agent
// CLI gets through the instruction layers, between the Galactus rules and
// the owner's defaults, plus the same procedures as Agent Skills
// (SKILL.md directories) for the session package to place where the CLI
// loads user-level skills (AgentPolicy). The document alone must be
// sufficient: skills are a convenience for CLIs that load them.
//
// Built-in profiles are embedded from audiences/<id>/profile.md and
// audiences/<id>/skills/<name>/SKILL.md. The owner's global configuration
// repository may ship audiences/<id>.md: for a built-in ID it replaces the
// document (the built-in skills stay), for any other ID it adds a profile.
// Front matter gives the name and description:
//
//	---
//	name: Teaching
//	description: Explanatory code for someone who is learning.
//	---
//	(markdown for the agent)
//
// docs/audiences.md has the reasoning and the sources.

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/megakuul/galactus/internal/core"
)

//go:embed audiences
var audiencesFS embed.FS

// DefaultAudience is the profile of a project that names none.
const DefaultAudience = "balanced"

// fullTests is the value of "testing" in a profile's front matter that makes its
// projects test thoroughly (core.AudienceProfile.FullTests).
const fullTests = "full"

// builtinAudienceIDs is the display order.
var builtinAudienceIDs = []string{DefaultAudience, "agents", "developers", "prototype", "production", "library"}

var audienceIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// audienceMigration is appended to every profile document: a project's
// audience can change, and the code written before does not.
const audienceMigration = "Code that predates this profile may follow another style. Bring it in line gradually, " +
	"in the files a task touches anyway; do not rewrite or restructure the project to match unless the user asks for it."

// SkillFile is one file of an Agent Skill, relative to a CLI's skills
// directory (e.g. "galactus-finish-task/SKILL.md").
type SkillFile struct {
	RelPath string `json:"rel_path"`
	Content string `json:"content"`
}

type audience struct {
	core.AudienceProfile
	doc string
	// inject is false for the built-in default, which adds nothing to the
	// agent's instructions: its document only explains that in the UI.
	inject bool
	skills []SkillFile
}

// parseAudienceDoc splits optional front matter (name, description, and
// testing: "full" for projects in production) from
// the markdown body.
func parseAudienceDoc(text string) (name, description, testing, body string) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return "", "", "", strings.TrimSpace(text)
	}
	head, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		return "", "", "", strings.TrimSpace(text)
	}
	for _, line := range strings.Split(head, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch strings.TrimSpace(k) {
		case "name":
			name = v
		case "description":
			description = v
		case "testing":
			testing = strings.ToLower(v)
		}
	}
	return name, description, testing, strings.TrimSpace(body)
}

var builtinAudiences = sync.OnceValue(func() []audience {
	var out []audience
	for _, id := range builtinAudienceIDs {
		raw, err := audiencesFS.ReadFile("audiences/" + id + "/profile.md")
		if err != nil {
			panic(err) // embedded at build time; TestBuiltinAudiences
		}
		name, desc, testing, body := parseAudienceDoc(string(raw))
		a := audience{
			AudienceProfile: core.AudienceProfile{ID: id, Name: name, Description: desc, FullTests: testing == fullTests},
			doc:             body,
			inject:          id != DefaultAudience,
		}
		root := "audiences/" + id + "/skills"
		_ = fs.WalkDir(audiencesFS, root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil // a profile without skills
			}
			b, err := audiencesFS.ReadFile(p)
			if err != nil {
				panic(err)
			}
			a.skills = append(a.skills, SkillFile{RelPath: strings.TrimPrefix(p, root+"/"), Content: string(b)})
			return nil
		})
		out = append(out, a)
	}
	return out
})

// audiences returns the built-in profiles with the owner's replacements,
// then the owner's own profiles by ID. When the global configuration cannot
// be read the built-in ones are returned: a project must stay usable.
func (s *Service) audiences(ctx context.Context) []audience {
	out := append([]audience(nil), builtinAudiences()...)
	g, err := s.globalConfig(ctx)
	if err != nil || g == nil {
		return out
	}
	var extra []string
	for id := range g.audiences {
		extra = append(extra, id)
	}
	sort.Strings(extra)
	for _, id := range extra {
		name, desc, testing, body := parseAudienceDoc(g.audiences[id])
		if body == "" {
			continue
		}
		i := 0
		for i < len(out) && out[i].ID != id {
			i++
		}
		if i == len(out) {
			if name == "" {
				name = id
			}
			out = append(out, audience{AudienceProfile: core.AudienceProfile{ID: id, Name: name, Description: desc, FullTests: testing == fullTests}, doc: body, inject: true})
			continue
		}
		if name != "" {
			out[i].Name = name
		}
		if desc != "" {
			out[i].Description = desc
		}
		if testing != "" {
			out[i].FullTests = testing == fullTests
		}
		out[i].doc, out[i].inject = body, true
	}
	return out
}

// audienceFor resolves a stored profile ID. An empty or unknown ID (the
// owner removed a profile) is the default.
func (s *Service) audienceFor(ctx context.Context, id string) audience {
	all := s.audiences(ctx)
	for _, a := range all {
		if a.ID == id {
			return a
		}
	}
	return all[0]
}

// instructions is the document as agents get it.
func (a audience) instructions() string {
	if !a.inject {
		return a.doc
	}
	return a.doc + "\n\n" + audienceMigration
}

// section is the profile's part of the generated instructions, "" when the
// profile adds nothing.
func (a audience) section() string {
	if !a.inject {
		return ""
	}
	return "# Who this project is written for: " + a.Name + "\n\n" +
		"The user chose this profile for the project. It decides testing depth, comments, structure, " +
		"documentation, commit style and what \"done\" means here. The project's own instructions take precedence.\n\n" +
		a.instructions()
}

// Audiences lists the profiles a project can be given, in display order.
func (s *Service) Audiences(ctx context.Context) ([]core.AudienceProfile, error) {
	var out []core.AudienceProfile
	for _, a := range s.audiences(ctx) {
		out = append(out, a.AudienceProfile)
	}
	return out, nil
}

// AudienceInstructions returns the project's profile and the markdown its
// agents are given for it.
func (s *Service) AudienceInstructions(ctx context.Context, projectID string) (core.AudienceProfile, string, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return core.AudienceProfile{}, "", err
	}
	a := s.audienceFor(ctx, p.Audience)
	return a.AudienceProfile, a.instructions(), nil
}

// AudienceByID is AudienceInstructions for any profile, to preview one
// before it is selected.
func (s *Service) AudienceByID(ctx context.Context, id string) (core.AudienceProfile, string, error) {
	for _, a := range s.audiences(ctx) {
		if a.ID == id {
			return a.AudienceProfile, a.instructions(), nil
		}
	}
	return core.AudienceProfile{}, "", fmt.Errorf("%w: audience profile %q", core.ErrNotFound, id)
}

// TestsInFull reports whether a project tests thoroughly, because its profile
// is one for production.
func (s *Service) TestsInFull(ctx context.Context, projectID string) bool {
	p, err := s.store.GetProject(ctx, projectID)
	return err == nil && s.audienceFor(ctx, p.Audience).FullTests
}

// checkAudience validates a profile ID given by the user; "" is the default.
func (s *Service) checkAudience(ctx context.Context, id string) (string, error) {
	if id == "" {
		return DefaultAudience, nil
	}
	var ids []string
	for _, a := range s.audiences(ctx) {
		if a.ID == id {
			return id, nil
		}
		ids = append(ids, a.ID)
	}
	return "", invalid("unknown audience %q (known: %s)", id, strings.Join(ids, ", "))
}

// audienceFromPath maps "audiences/<id>.md" of the global configuration
// repository to the ID, "" for anything else.
func audienceFromPath(p string) string {
	if path.Dir(p) != "audiences" {
		return ""
	}
	id, ok := strings.CutSuffix(path.Base(p), ".md")
	if !ok || !audienceIDRe.MatchString(id) {
		return ""
	}
	return id
}
