package settings

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/megakuul/galactus/internal/config"
)

// model3dKeyFile holds the key of the image-to-3D service (internal/model3d).
const model3dKeyFile = "model3d-key"

func (s *Store) Model3DKey() (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	key, err := config.Secret(filepath.Join(s.dir, model3dKeyFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read the key for 3D models: %w", err)
	}
	return key, nil
}

// SetModel3DKey stores the key; "" removes it.
func (s *Store) SetModel3DKey(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(s.dir, model3dKeyFile)
	if key == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("settings: %w", err)
		}
		return nil
	}
	return writeAtomic(path, []byte(key+"\n"))
}

func (s *Store) Model3DLimitCents() int { return s.Get().Model3DLimitCents }

func (s *Store) SetModel3DLimitCents(cents int) error {
	return s.Update(func(v *Values) { v.Model3DLimitCents = cents })
}
