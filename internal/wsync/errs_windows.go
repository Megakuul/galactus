package wsync

import "syscall"

var errNotDir error = syscall.ERROR_PATH_NOT_FOUND

// Windows has no FIFOs in a directory tree to block on.
const openNonblock = 0
