package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// What a project keeps can be on any disk (package storage), and is brought
// from one to another while its sessions work (package diskroom):
//
//   - repo.git is moved. Only git processes of galactusd use it, those that
//     change it under the project's lock.
//   - A snapshot and a copy for the project chat are made again from the
//     working tree and from repo.git, so they are deleted and appear where
//     there is room.
//   - A working tree is moved with its session, which has to stand still.

// newRepoDir makes the empty directory of repo.git, in place of an earlier one.
func (s *Service) newRepoDir(p core.Project) error {
	if _, err := s.disks.Remove(context.Background(), s.repoDir(p)); err != nil {
		return err
	}
	return s.disks.Mkdir(s.repoDir(p))
}

// reading notes a git process that works in dir until the result is called.
func (s *Service) reading(dir string) func() {
	s.mu.Lock()
	for s.frozen[dir] != nil {
		again := s.frozen[dir]
		s.mu.Unlock()
		<-again
		s.mu.Lock()
	}
	defer s.mu.Unlock()
	s.readers[dir]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.readers[dir]--; s.readers[dir] <= 0 {
			delete(s.readers, dir)
		}
	}
}

// repoWait is how long WhileRepoRests tries, repoHold how long it keeps git
// processes from starting at a time while it waits for those that run. A
// process may wait for one that is kept back, so it lets go in between.
var repoWait, repoHold = 30 * time.Second, 2 * time.Second

// WhileRepoRests calls do while no git process works in the project's
// repository; one that is to start waits. do must run none itself. It gives up
// with core.ErrConflict after a while.
func (s *Service) WhileRepoRests(ctx context.Context, projectID string, do func() error) error {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	for end := time.Now().Add(repoWait); ; {
		rested, err := s.whileFrozen(ctx, s.repoDir(p), do)
		if rested || err != nil {
			return err
		}
		if time.Now().After(end) {
			return fmt.Errorf("%w: the repository of %s is in use", core.ErrConflict, p.Name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(repoHold / 4):
		}
	}
}

// whileFrozen keeps git processes from starting in dir and calls do once those
// that run have ended. Not rested: they did not within repoHold.
func (s *Service) whileFrozen(ctx context.Context, dir string, do func() error) (rested bool, err error) {
	again := make(chan struct{})
	s.mu.Lock()
	s.frozen[dir] = again
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.frozen, dir)
		s.mu.Unlock()
		close(again)
	}()
	for end := time.Now().Add(repoHold); ; {
		s.mu.Lock()
		n := s.readers[dir]
		s.mu.Unlock()
		if n == 0 {
			return true, do()
		}
		if time.Now().After(end) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// WhileLocked calls do while nothing in galactusd works on the repository or
// a working tree of the project, but for processes that only read.
func (s *Service) WhileLocked(ctx context.Context, projectID string, do func() error) error {
	unlock := s.lock(projectID)
	defer unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return do()
}

// DropCopy deletes a snapshot or a copy for the project chat, by the path
// Copies names. It is made again when it is needed, on the disk with the most
// room. The caller makes sure that nobody reads the copy of a chat.
func (s *Service) DropCopy(ctx context.Context, projectID, path string) (freed int64, err error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return 0, err
	}
	parent := filepath.Dir(path)
	if parent != filepath.Join(s.projectDir(p), "snapshots") && parent != filepath.Join(s.projectDir(p), "look") {
		return 0, invalid("%q is no copy", path)
	}
	unlock := s.lock(p.ID)
	defer unlock()
	return s.disks.Remove(ctx, path)
}

// Data is what a project has on the disks.
type Data struct {
	Repos     []string          // repo.git first, then those it replaced
	Trees     map[string]string // by Session.Checkout()
	Snapshots map[string]string // the same
	Looks     map[string]string // by the key of LookCopy
}

// DataDirs lists it.
func (s *Service) DataDirs(p core.Project) Data {
	d := Data{Trees: map[string]string{}, Snapshots: map[string]string{}, Looks: map[string]string{}}
	dir := s.projectDir(p)
	if _, err := os.Lstat(s.repoDir(p)); err == nil {
		d.Repos = append(d.Repos, s.repoDir(p))
	}
	old, _ := filepath.Glob(filepath.Join(dir, "repo.git.before-*"))
	d.Repos = append(d.Repos, old...)
	list := func(sub, suffix string, into map[string]string) {
		entries, err := os.ReadDir(filepath.Join(dir, sub))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			s.warn("project: listing what is on the disks", "project", p.Slug, "err", err)
		}
		for _, e := range entries {
			key, ok := strings.CutSuffix(e.Name(), suffix)
			if ok && !strings.HasPrefix(e.Name(), ".") && !strings.HasSuffix(e.Name(), ".commit") {
				into[key] = filepath.Join(dir, sub, e.Name())
			}
		}
	}
	list("sessions", "", d.Trees)
	list("snapshots", ".git", d.Snapshots)
	list("look", "", d.Looks)
	return d
}
