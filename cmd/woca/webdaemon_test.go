package main

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func freeLocalAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

// Given a free loopback address, When web start, status, a second
// start on the same address, restart on a new address, and stop run in
// sequence, Then each succeeds, with the second start reporting the
// already-running daemon.
func TestWebDaemonLifecycle(t *testing.T) {
	isolateEnv(t)
	addr := freeLocalAddr(t)

	if err := execCmd(t, "web", "start", "--addr", addr); err != nil {
		t.Fatal(err)
	}
	if err := execCmd(t, "web", "status"); err != nil {
		t.Fatal(err)
	}
	// A second start reports the already-running daemon.
	if err := execCmd(t, "web", "start", "--addr", addr); err != nil {
		t.Fatal(err)
	}
	addr2 := freeLocalAddr(t)
	if err := execCmd(t, "web", "restart", "--addr", addr2); err != nil {
		t.Fatal(err)
	}
	if err := execCmd(t, "web", "stop"); err != nil {
		t.Fatal(err)
	}
}

// Given a web.json record whose pid is this test process, When web
// status runs, Then it reports the daemon running; given a record
// pointing at a spawned sleep process, When web stop runs, Then it
// kills that process.
func TestWebStatusAndStopWithRecords(t *testing.T) {
	home := isolateEnv(t)
	dataDir := filepath.Join(home, ".woca")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRecord := func(pid int, addr string) {
		t.Helper()
		rec := map[string]any{"pid": pid, "addr": addr, "started": time.Now().Format(time.RFC3339)}
		data, _ := json.Marshal(rec)
		if err := os.WriteFile(filepath.Join(dataDir, "web.json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// A record whose pid is this test process: status reports running.
	writeRecord(os.Getpid(), "127.0.0.1:3998")
	if err := execCmd(t, "web", "status"); err != nil {
		t.Fatal(err)
	}

	// A record pointing at a spawned sleep process: stop kills it.
	sleep := exec.Command("sleep", "30")
	if err := sleep.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sleep.Process.Kill(); _ = sleep.Wait() }()
	writeRecord(sleep.Process.Pid, "127.0.0.1:3998")
	if err := execCmd(t, "web", "stop"); err != nil {
		t.Fatal(err)
	}
}

// fakeOpenAICustomToolFlow streams one tool call for the given tool/args on
// the first request and plain text afterwards.

// Given a REPL run over a fake OpenAI server, When the /web command
// starts the GUI and its endpoints are exercised, Then the output
// announces the GUI address and the quota, thinking, settings,
// claude-env, and plugins endpoints all answer 200 (and the plugin
// install/reinstall closures execute).
