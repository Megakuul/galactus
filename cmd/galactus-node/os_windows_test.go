package main

import "os"

// No user signals on Windows: the helper's periodic check finds the change.
func reprobeNow(p *os.Process) {}
