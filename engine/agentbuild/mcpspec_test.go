// Structured-spec connection behavior (issue #4): parallel dial,
// ConnectTimeout bounds, and hard-failure cleanup.
package agentbuild

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// fakeStreamableServer serves the minimal streamable-HTTP handshake over
// plain JSON responses. initialize sleeps for the configured delay so the
// test can tell parallel from sequential dials apart.
func fakeStreamableServer(t *testing.T, delay time.Duration) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var initialises atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			// The delay simulates a slow handshake but ends with the
			// request context, so srv.Close never waits on a stuck handler.
			if delay > 0 {
				select {
				case <-time.After(delay):
				case <-r.Context().Done():
					return
				}
			}
			initialises.Add(1)
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"protocolVersion":"2024-11-05","serverInfo":{"name":"fake"}}}`, req.ID)
		case "tools/list":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"tools":[{"name":"ping","description":"p","inputSchema":{"type":"object"}}]}}`, req.ID)
		default:
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":"ok"}]}}`, req.ID)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &initialises
}

// Given two servers whose initialize each sleeps 400ms, When
// ConnectMCPStructured dials them, Then both connect well under the
// 800ms a sequential loop would take and the clients keep spec order
// regardless of completion order.
func TestConnectMCPStructuredDialsInParallel(t *testing.T) {
	srvA, initA := fakeStreamableServer(t, 400*time.Millisecond)
	srvB, initB := fakeStreamableServer(t, 400*time.Millisecond)

	specs := []MCPServerSpec{
		{Name: "b-first", Transport: MCPHTTP, URL: srvB.URL},
		{Name: "a-second", Transport: MCPHTTP, URL: srvA.URL},
	}
	start := time.Now()
	tools, clients, err := ConnectMCPStructured(t.Context(), zerolog.Nop(), specs, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	for _, c := range clients {
		_ = c.Close()
	}
	if initA.Load() != 1 || initB.Load() != 1 {
		t.Fatalf("initialize counts: a=%d b=%d", initA.Load(), initB.Load())
	}
	if len(clients) != 2 || clients[0].Name() != "b-first" || clients[1].Name() != "a-second" {
		t.Fatalf("clients must keep spec order: %v", clients)
	}
	if len(tools) == 0 {
		t.Fatal("no tools assembled")
	}
	if elapsed >= 800*time.Millisecond {
		t.Fatalf("parallel dial took %v; sequential would be ~800ms", elapsed)
	}
}

// Given a server that never answers, When ConnectMCPStructured dials
// it, Then the spec's ConnectTimeout bounds the attempt — a hard
// failure naming the spec for a required server, a skip for an
// Optional one alongside a healthy server.
func TestConnectMCPStructuredConnectTimeout(t *testing.T) {
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done() // never answer; leave when the client aborts
	}))
	// CloseClientConnections first: aborted handshakes can leave the
	// handler parked on the request context, and a plain Close would wait.
	t.Cleanup(func() {
		hang.CloseClientConnections()
		hang.Close()
	})

	t.Run("required fails fast", func(t *testing.T) {
		specs := []MCPServerSpec{{Name: "hang", Transport: MCPHTTP, URL: hang.URL, ConnectTimeout: 250 * time.Millisecond}}
		start := time.Now()
		_, _, err := ConnectMCPStructured(t.Context(), zerolog.Nop(), specs, nil, nil)
		if err == nil {
			t.Fatal("hanging required server must fail")
		}
		if !strings.Contains(err.Error(), "mcp spec hang") {
			t.Fatalf("err = %v", err)
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("ConnectTimeout not honored: %v", time.Since(start))
		}
	})
	t.Run("optional is skipped", func(t *testing.T) {
		ok, _ := fakeStreamableServer(t, 0)
		specs := []MCPServerSpec{
			{Name: "hang", Transport: MCPHTTP, URL: hang.URL, Optional: true, ConnectTimeout: 250 * time.Millisecond},
			{Name: "ok", Transport: MCPHTTP, URL: ok.URL},
		}
		_, clients, err := ConnectMCPStructured(t.Context(), zerolog.Nop(), specs, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range clients {
			_ = c.Close()
		}
		if len(clients) != 1 || clients[0].Name() != "ok" {
			t.Fatalf("clients = %v, want only the healthy server", clients)
		}
	})
}

// writeStdioResponder writes a shell script that records its pid and then
// answers initialize/tools/list line by line, and returns the pid-file path.
func writeStdioResponder(t *testing.T) (script, pidFile string) {
	t.Helper()
	pidFile = filepath.Join(t.TempDir(), "pid")
	script = filepath.Join(t.TempDir(), "responder.sh")
	src := `#!/bin/sh
echo $$ > @PIDFILE@
while IFS= read -r line; do
	id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
	case "$line" in
	*initialize*) printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2024-11-05","serverInfo":{"name":"responder"}}}\n' "$id" ;;
	*) printf '{"jsonrpc":"2.0","id":%s,"result":{"tools":[]}}\n' "$id" ;;
	esac
done
`
	if err := os.WriteFile(script, []byte(strings.ReplaceAll(src, "@PIDFILE@", pidFile)), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, pidFile
}

// waitPidGone polls until the pid recorded in the file no longer exists
// (the transport's close kills the child and waits, so a surviving pid
// means the client was never closed).
func waitPidGone(t *testing.T, pidFile string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	pid := 0
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidFile); err == nil {
			if v, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && v > 0 {
				pid = v
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatalf("responder never recorded its pid in %s", pidFile)
	}
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return // process gone: closed and reaped
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pid %d still alive after %v", pid, within)
}

// Given a batch where one spec fails hard after another already
// connected, When ConnectMCPStructured fails, Then the clients it
// opened are closed — their stdio processes must not survive the
// failed build.
func TestConnectMCPStructuredHardFailureClosesConnectedServers(t *testing.T) {
	script, pidFile := writeStdioResponder(t)
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(closed.Close)

	specs := []MCPServerSpec{
		// Command/Args split (not "sh <path>" as one word): CommandWithEnv
		// shell-quotes words, and a space-bearing command word would be
		// quoted into a single nonexistent executable.
		{Name: "good", Transport: MCPStdio, Command: "sh", Args: []string{script}},
		{Name: "bad", Transport: MCPHTTP, URL: closed.URL},
	}
	_, _, err := ConnectMCPStructured(t.Context(), zerolog.Nop(), specs, nil, nil)
	if err == nil {
		t.Fatal("the unreachable required server must fail the batch")
	}
	waitPidGone(t, pidFile, 5*time.Second)
}

// Given a spec without ConnectTimeout and a caller ctx with a deadline,
// When the handshake against a slow server runs, Then the caller's
// deadline governs and bounds the connect.
func TestMCPSpecConnectTimeoutZeroUsesCallerContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	srv, _ := fakeStreamableServer(t, 10*time.Second)
	_, _, err := ConnectMCPStructured(ctx, zerolog.Nop(),
		[]MCPServerSpec{{Name: "slow", Transport: MCPHTTP, URL: srv.URL}}, nil, nil)
	if err == nil {
		t.Fatal("caller deadline must bound the handshake")
	}
}
