package settings

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	// model3dLoginFile holds the login to the image-to-3D service
	// (internal/model3d).
	model3dLoginFile = "model3d-login"
	// model3dKeyFile held an API key until D158. A login replaces it.
	model3dKeyFile = "model3d-key"
)

// Model3DLogin returns nil when there is none.
func (s *Store) Model3DLogin() ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, err := os.ReadFile(filepath.Join(s.dir, model3dLoginFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read the login for 3D models: %w", err)
	}
	return b, nil
}

// SetModel3DLogin stores the login; nil removes it.
func (s *Store) SetModel3DLogin(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(s.dir, model3dLoginFile)
	if len(b) == 0 {
		return remove(path)
	}
	if err := writeAtomic(path, b); err != nil {
		return err
	}
	return remove(filepath.Join(s.dir, model3dKeyFile))
}

func remove(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("settings: %w", err)
	}
	return nil
}

func (s *Store) Model3DLimit() int { return s.Get().Model3DLimit }

func (s *Store) SetModel3DLimit(credits int) error {
	return s.Update(func(v *Values) { v.Model3DLimit = credits })
}
