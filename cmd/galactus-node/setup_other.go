//go:build !windows

package main

import (
	"errors"

	"github.com/megakuul/galactus/internal/node/identity"
)

func defaultStateDir() (string, error) { return identity.DefaultStateDir() }

// serviceStateDir: the service runs as the user, with the user's node.
func serviceStateDir() (string, error) { return identity.DefaultStateDir() }

func startedByDoubleClick() bool { return false }

// runAsService: systemd and launchd run the helper like a terminal does.
func runAsService([]string) (bool, error) { return false, nil }

func cmdSetup([]string) error {
	return errors.New(`"galactus-node setup" is for Windows. Here, enrol with "galactus-node enrol" and then run "galactus-node service install"`)
}
