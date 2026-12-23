//go:build unix

package disk

import "syscall"

// free counts what this user can still write, which is less than what is
// free where the file system keeps blocks for root.
func free(path string) (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), uint64(st.Blocks) * uint64(st.Bsize), nil
}
