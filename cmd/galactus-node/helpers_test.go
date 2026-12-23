package main

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// slow stretches what waitFor waits; newTestVM sets it for emulated machines.
var slow time.Duration = 1

func waitFor(t *testing.T, what string, d time.Duration, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(d * slow); !ok(); time.Sleep(time.Second) {
		if time.Now().After(end) {
			t.Fatalf("timed out: %s", what)
		}
	}
}

// stepper logs with the time since it was made.
func stepper(t *testing.T) func(format string, a ...any) {
	started := time.Now()
	return func(format string, a ...any) {
		t.Helper()
		t.Logf("[%3.0fs] %s", time.Since(started).Seconds(), fmt.Sprintf(format, a...))
	}
}

// syncBuffer is written by one goroutine and read by another.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
