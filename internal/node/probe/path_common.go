package probe

import "path/filepath"

// existingPath walks up to the nearest path that exists; the work directory
// may not have been created yet when the first probe runs.
func existingPath(path string) string {
	path, _ = filepath.Abs(path)
	for {
		if p, err := filepath.EvalSymlinks(path); err == nil {
			return p
		}
		parent := filepath.Dir(path)
		if parent == path {
			return path
		}
		path = parent
	}
}
