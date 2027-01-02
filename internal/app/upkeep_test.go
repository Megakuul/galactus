package app

import (
	"context"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/storage"
)

// What a stop cut off goes, and nothing beside it.
func TestClearLeftovers(t *testing.T) {
	dir := t.TempDir()
	gone := []string{
		".sync-1/p.pack", ".global-config-2/HEAD", "projects/.look-3/r/HEAD", "projects/web/.relink-4/repo.git/HEAD",
		"projects/web/look/.tmp-5/main.go", "projects/web/repo.git/objects/pack/tmp_pack_a1",
		"projects/web/repo.git/objects/ab/tmp_obj_x", "projects/web/snapshots/s.git/objects/pack/.tmp-pack-1.pack",
		"packed/s/.tmp-6", "artifacts/s/upload-7", "attachments/ideas/i/.upload-8", "deploy/cluster/.tmp-9", "settings/.settings.json.tmp-1",
	}
	stays := []string{
		"galactus.db", "projects/web/look/u/main.go", "projects/web/look/u.commit", "projects/web/repo.git/objects/pack/pack-a1.pack",
		"projects/web/repo.git/objects/ab/cdef", "projects/web/sessions/s/.tmp-mine", "projects/web/snapshots/s.git/objects/pack/pack-1.pack",
		"packed/s/part-000001.tar.gz", "artifacts/s/files/upload-report.pdf", "attachments/ideas/i/a.png", "deploy/cluster/p-c.tar", "settings/settings.json",
	}
	for _, f := range slices.Concat(gone, stays) {
		f = filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, nil, 0o400); err != nil { // as git makes them
			t.Fatal(err)
		}
	}
	a := &App{cfg: config.Config{DataDir: dir}, ctx: context.Background(), log: slog.Default()}
	a.clearLeftovers(storage.New(dir, ""))
	var left []string
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			left = append(left, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(left)
	slices.Sort(stays)
	if !slices.Equal(left, stays) {
		t.Errorf("left:\n%q\nwant:\n%q", left, stays)
	}
}
