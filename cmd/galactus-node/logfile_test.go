package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLogFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "node.log")
	l, err := openLogFile(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"one\n", "two\n", "three\n", "a line longer than the limit\n", "last\n"} {
		if n, err := l.Write([]byte(s)); n != len(s) || err != nil {
			t.Fatal(n, err)
		}
	}
	l.f.Close()
	if l, err = openLogFile(path, 10); err != nil {
		t.Fatal(err)
	}
	l.Write([]byte("more\n"))
	l.f.Close()
	cur, _ := os.ReadFile(path)
	old, _ := os.ReadFile(path + ".1")
	if string(cur) != "last\nmore\n" || string(old) != "a line longer than the limit\n" {
		t.Errorf("current %q, older %q", cur, old)
	}
}
