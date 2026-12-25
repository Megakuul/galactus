package main

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/store"
)

// As a systemd service without a unit for the installer, galactusd would take
// the installation of a machine with it. Told to stop, it asks systemd for
// time, goes on working, and stops when the installation is over.
func TestStopWaitsForInstall(t *testing.T) {
	needBinary(t)
	d := writeConfig(t, nil)
	dir := filepath.Join(d.dataDir, "deploy", "install", "m1")
	for _, p := range []string{dir, filepath.Join(d.dataDir, "deploy", "install-requests"), filepath.Join(d.dataDir, "deploy", "logs")} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	prog := filepath.Join(t.TempDir(), "installer")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\ntouch \"$0.on\"\nwhile [ -e \"$0\" ]; do sleep 0.05; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	req, _ := json.Marshal(map[string]any{"program": prog, "boot_id": strings.TrimSpace(string(boot))})
	if err := os.WriteFile(filepath.Join(d.dataDir, "deploy", "install-requests", "m1.json"), req, 0o600); err != nil {
		t.Fatal(err)
	}
	rec, _ := json.Marshal(map[string]any{"id": "m1", "name": "box", "host": "192.0.2.9", "state": "installing", "started_at": time.Now()})
	st, err := store.Open(filepath.Join(d.dataDir, "galactus.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.KVPut(t.Context(), "deploy.machines", "m1", rec); err != nil {
		t.Fatal(err)
	}
	st.Close()
	runner := exec.Command(binary, "run-install", d.dataDir)
	if err := runner.Start(); err != nil {
		t.Fatal(err)
	}
	defer runner.Wait()
	defer os.Remove(prog) // first, or a failed test waits for it without an end
	waitFor(t, "the installer", 10*time.Second, func() bool { _, err := os.Stat(prog + ".on"); return err == nil })

	sockDir, err := os.MkdirTemp("/tmp", "gx") // short: a socket's path is limited
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sock := filepath.Join(sockDir, "n")
	ln, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	said := func() string {
		buf := make([]byte, 512)
		ln.SetReadDeadline(time.Now().Add(20 * time.Second))
		n, err := ln.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		return string(buf[:n])
	}
	logs := &syncBuffer{}
	cmd := exec.Command("sh", "-c", `SYSTEMD_EXEC_PID=$$ exec "$0" -config "$1"`, binary, d.config)
	cmd.Env = append(os.Environ(), "NOTIFY_SOCKET="+sock, "GALACTUS_CONFIG=")
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	defer cmd.Process.Kill()
	defer func() {
		if t.Failed() {
			t.Log(logs.String())
		}
	}()
	if s := said(); s != "READY=1" {
		t.Fatalf("%q", s)
	}
	cmd.Process.Signal(syscall.SIGTERM)
	if s := said(); !strings.Contains(s, "EXTEND_TIMEOUT_USEC=") || !strings.Contains(s, "until the installation of box is over") {
		t.Fatalf("told to stop, it says %q", s)
	}
	select {
	case err := <-exited:
		t.Fatalf("it stopped: %v", err)
	case <-time.After(time.Second):
	}
	os.Remove(prog)
	if s := said(); s != "STOPPING=1" {
		t.Errorf("after the installation: %q", s)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("it does not stop")
	}
	if b, _ := os.ReadFile(filepath.Join(d.dataDir, "deploy", "logs", "m1.log")); !strings.Contains(string(b), "done: box is a node") {
		t.Errorf("log:\n%s", b)
	}
}
