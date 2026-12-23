//go:build !linux && !darwin

package storage

import "errors"

func Stat(string) (Space, error) { return Space{}, errors.ErrUnsupported }
