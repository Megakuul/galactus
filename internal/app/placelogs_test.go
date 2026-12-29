package app

import (
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/storage"
)

func TestPlaceShared(t *testing.T) {
	root := t.TempDir()
	cfg := config.Config{DataDir: filepath.Join(root, "data")}
	further := filepath.Join(root, "disks", "a", "galactus")
	dir, small := filepath.Join(cfg.DataDir, "deploy", "cluster"), cfg.JobLogsDir()
	for _, d := range []string{further, dir, small} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	disks := storage.New(cfg.DataDir, filepath.Join(root, "disks"))
	if runtime.GOOS != "linux" || disks.Emptier() == "" {
		t.Skip("needs Linux and some free space")
	}
	if err := os.WriteFile(filepath.Join(dir, "p-1.tar"), make([]byte, placeLeast+1), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &App{log: slog.New(slog.DiscardHandler)}
	for range 2 { // two starts
		a.placeShared(cfg, disks)
		if disks.On(dir) != further || disks.On(small) != "" {
			t.Fatalf("%q, %q", disks.On(dir), disks.On(small))
		}
		if fi, err := os.Stat(filepath.Join(dir, "p-1.tar")); err != nil || fi.Size() != placeLeast+1 {
			t.Fatalf("the file: %v", err)
		}
	}
	if disks.On(filepath.Join(cfg.DataDir, "attachments")) != further {
		t.Error("a new directory is on the main disk")
	}
}
