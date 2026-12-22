//go:build !linux

package winvm

import "errors"

const fileLock = "lock"

// errHost is returned by everything that would start or inspect a VM: the
// package compiles everywhere so the node helper can import it, but Windows
// VMs are a feature of Linux nodes (requirement R7.6).
var errHost = errors.New("winvm: Windows VMs can only be hosted on Linux nodes")

// ErrNoKVM is returned when the host cannot run hardware-accelerated guests.
var ErrNoKVM = errHost

func checkKVM() error                     { return errHost }
func checkCgroupControllers() error       { return errHost }
func lockDir(string) (func(), error)      { return nil, errHost }
func pidCommandContains(int, string) bool { return false }
func killPID(int) error                   { return errHost }
func lookPath(string) (string, error)     { return "", errHost }
