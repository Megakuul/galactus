//go:build !windows

package wsync

import "syscall"

// errNotDir is what lstat returns when a parent of a listed path has become
// a file; such a path is simply gone.
var errNotDir error = syscall.ENOTDIR

// openNonblock keeps opening a path that has just become a FIFO from
// blocking until a writer shows up.
const openNonblock = syscall.O_NONBLOCK
