// Optional MCP server specs (issue #1 item 5, spec §6.2): a broken
// optional server is skipped at build — the engine boots and the turn
// runs; a required one still fails engine.New. Plus the assembly-lifecycle
// contracts from issue #4: Close releases the MCP clients, and concurrent
// assemblies share no unsynchronized process state.
package engine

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
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/projanvil/woca/engine/agentbuild"
)

// TestOptionalMCPServerDoesNotBlockBoot: Given a broken MCP server marked
// Optional, When the session builds and asks, Then the broken server is
// skipped at build — the engine boots and the turn runs.
func TestOptionalMCPServerDoesNotBlockBoot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv, requests := captureAnthropic(t, func(int64) string { return textReply("ok") })

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := NewSession(ctx,
		WithProvider("anthropic"), WithModel("claude-sonnet-4-5"), WithAPIKey("k"), WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
		WithMCPServerSpecs(agentbuild.MCPServerSpec{
			Name: "bad", Transport: agentbuild.MCPStdio, Command: "exit 1", Optional: true,
		}),
	)
	if err != nil {
		t.Fatalf("an optional broken server must not block boot: %v", err)
	}
	defer s.Close()
	evs, err := s.Ask(ctx, "hi")
	if err != nil {
		t.Fatal(err)
	}
	for range evs {
	}
	if len(requests()) == 0 {
		t.Fatal("no provider request captured")
	}
}

// TestRequiredMCPServerFailureFailsNew: Given the same broken server NOT
// marked Optional, When NewSession builds, Then construction fails.
func TestRequiredMCPServerFailureFailsNew(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv, _ := captureAnthropic(t, func(int64) string { return textReply("ok") })

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, err := NewSession(ctx,
		WithProvider("anthropic"), WithModel("claude-sonnet-4-5"), WithAPIKey("k"), WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
		WithMCPServerSpecs(agentbuild.MCPServerSpec{
			Name: "bad", Transport: agentbuild.MCPStdio, Command: "exit 1",
		}),
	)
	if err == nil {
		t.Fatal("a required broken server must fail engine.New")
	}
}

// writeMCPResponder writes a stdio JSON-RPC responder that records its pid,
// for observing client teardown as process death.
func writeMCPResponder(t *testing.T) (script, pidFile string) {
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

func waitResponderDead(t *testing.T, pidFile string, within time.Duration) {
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
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("stdio server pid %d survived the engine's Close", pid)
}

// TestEngineCloseShutsDownMCPClients: Given the assembly owning the
// clients it connected, When Engine.Close runs, Then the connected stdio
// server's
// child process dies — Close is the clients' single release point (before
// issue #4's fix the child outlived every engine rebuild).
func TestEngineCloseShutsDownMCPClients(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv, _ := captureAnthropic(t, func(int64) string { return textReply("ok") })
	script, pidFile := writeMCPResponder(t)

	e, err := New(t.Context(),
		WithProvider("anthropic"), WithModel("claude-sonnet-4-5"), WithAPIKey("k"), WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
		WithMCPServerSpecs(agentbuild.MCPServerSpec{
			Name: "responder", Transport: agentbuild.MCPStdio, Command: "sh", Args: []string{script},
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	waitResponderDead(t, pidFile, 5*time.Second)
}

// TestConcurrentEngineNew: Given N engines assembled concurrently in one
// process (the Corpit shape, no host-side lock), When New runs in
// parallel over a shared MCP surface, Then all assemblies succeed — under
// -race this is the regression test for BuildAgent's process-global
// writes (issue #4).
func TestConcurrentEngineNew(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv, _ := captureAnthropic(t, func(int64) string { return textReply("ok") })
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "initialize" {
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"protocolVersion":"2024-11-05","serverInfo":{"name":"fake"}}}`, req.ID)
			return
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"tools":[]}}`, req.ID)
	}))
	t.Cleanup(mcpSrv.Close)

	const n = 4
	engines := make([]*Engine, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e, err := New(t.Context(),
				WithProvider("anthropic"), WithModel("claude-sonnet-4-5"), WithAPIKey("k"), WithBaseURL(srv.URL),
				WithWorkdir(t.TempDir()),
				WithMCPServerSpecs(agentbuild.MCPServerSpec{
					Name: "shared-surface", Transport: agentbuild.MCPHTTP, URL: mcpSrv.URL,
				}),
			)
			if err != nil {
				t.Errorf("concurrent assembly %d: %v", i, err)
				return
			}
			engines[i] = e
		}()
	}
	wg.Wait()
	for _, e := range engines {
		if e != nil {
			_ = e.Close()
		}
	}
}
