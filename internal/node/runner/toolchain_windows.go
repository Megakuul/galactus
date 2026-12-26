package runner

import (
	"context"
	"io"
	"os"

	"github.com/megakuul/galactus/internal/node/winenv"
)

// See package winenv for what of this was seen on Windows.
func platformToolchain() *pkgToolchain {
	return &pkgToolchain{
		detect: winenv.Detect,
		ensure: func(ctx context.Context, tree, cacheDir string, note func(string), out io.Writer) (map[string]string, error) {
			return winenv.Ensure(ctx, winenv.Options{
				Tree: tree, CacheDir: cacheDir, Env: os.Environ(), Exec: winenv.Run, Note: note, Output: out,
			})
		},
	}
}
