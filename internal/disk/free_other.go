//go:build !unix

package disk

import "errors"

func free(string) (free, total uint64, err error) {
	return 0, 0, errors.New("free space can only be read on Unix")
}
