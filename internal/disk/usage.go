package disk

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// usageAge is how old a measurement of what uses the disk may be. Walking
// through all of it takes a small server a while.
const usageAge = 10 * time.Minute

// Place is a kind of data and where it is. A directory of one place inside
// another counts for the inner one only.
type Place struct {
	Kind core.DiskKind
	Dirs []string
}

// Usage returns the last measurement of what uses the disk and starts a new
// one in the background when that is old, or with refresh.
func (g *Guard) Usage(_ context.Context, refresh bool) (core.DiskUsage, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Places != nil && !g.usage.Measuring && (refresh || time.Since(g.usage.MeasuredAt) > usageAge) {
		g.usage.Measuring = true
		go g.measure()
	}
	return g.usage, nil
}

func (g *Guard) measure() {
	places := g.Places()
	inner := map[string]bool{}
	for _, p := range places {
		for i, d := range p.Dirs {
			// Where it really is: a part is on further disks, behind links.
			if real, err := filepath.EvalSymlinks(d); err == nil {
				d, p.Dirs[i] = real, real
			}
			inner[d] = true
		}
	}
	seen := map[fileID]bool{}
	var kinds []core.DiskKindUsage
	var sum uint64
	for _, p := range places {
		k := core.DiskKindUsage{Kind: p.Kind}
		for _, d := range p.Dirs {
			k.Bytes += size(d, inner, seen)
		}
		sum += k.Bytes
		kinds = append(kinds, k)
	}
	// The rest: the system, the database, everything that is not ours.
	rest := core.DiskKindUsage{Kind: core.DiskSystem}
	disks := []string{g.dir}
	if g.Extra != nil {
		disks = append(disks, g.Extra()...)
	}
	var used uint64
	for _, d := range disks {
		if free, total, err := g.Free(d); err == nil {
			used += total - free
		}
	}
	if used > sum {
		rest.Bytes = used - sum
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.usage = core.DiskUsage{Kinds: append(kinds, rest), MeasuredAt: time.Now()}
}

// size is the space dir takes, without the places inside it. What cannot be
// read counts nothing. A file with several names counts once.
func size(dir string, inner map[string]bool, seen map[fileID]bool) (sum uint64) {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && path != dir && inner[path] {
			return fs.SkipDir
		}
		fi, err := os.Lstat(path)
		if err != nil {
			return nil
		}
		n, id, linked := blocks(fi)
		if linked {
			if seen[id] {
				return nil
			}
			seen[id] = true
		}
		sum += n
		return nil
	})
	return sum
}
