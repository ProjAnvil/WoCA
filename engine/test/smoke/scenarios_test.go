//go:build live

package smoke_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/projanvil/woca/engine"
)

// ask is a one-prompt helper over a fresh session.
func ask(t *testing.T, eng *engine.Engine, prompt string) turn {
	t.Helper()
	s, err := eng.Session(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	return runTurn(t, s, prompt)
}

// TestLiveMultiTurnMemory pins the session surface: facts from turn one are
// visible to turn two on the same Session — the transcript the engine
// carries between Asks, against a real model.
func TestLiveMultiTurnMemory(t *testing.T) {
	eng := newLiveEngine(t)
	s, err := eng.Session(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	secret := fmt.Sprintf("turn-one-secret-%08x", randUint32())
	first := runTurn(t, s, "Remember this codename and reply OK: "+secret)
	if first.result.IsError || !strings.Contains(strings.ToUpper(first.result.Text), "OK") {
		t.Fatalf("turn one = %+v", first.result)
	}
	second := runTurn(t, s, "What codename did I just ask you to remember? Reply with the codename only.")
	if second.result.IsError {
		t.Fatalf("turn two errored: %s", second.result.ErrorText)
	}
	if !strings.Contains(second.result.Text, secret) {
		t.Fatalf("turn two lost the codename (reply: %q)", second.result.Text)
	}
}

// TestLiveFileToolsRoundTrip pins the file plane inside the workdir: the
// model writes a marker file with Write, then reads it back with Read and
// echoes the content.
func TestLiveFileToolsRoundTrip(t *testing.T) {
	eng := newLiveEngine(t)
	marker := fmt.Sprintf("file-plane-%08x", randUint32())
	path := filepath.Join(engWorkdir(), "smoke-marker.txt")

	tr := ask(t, eng,
		"Use the Write tool to create a file named smoke-marker.txt in the working directory with exactly this content: "+
			marker+
			". Then use the Read tool to read it back and reply with the exact content you read.")
	if tr.result.IsError {
		t.Fatalf("run errored: %s", tr.result.ErrorText)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("marker file missing (tools called: %v): %v", tr.toolCalls, err)
	}
	if !strings.Contains(string(data), marker) {
		t.Fatalf("file content = %q, want the marker %q", string(data), marker)
	}
	if !strings.Contains(tr.result.Text, marker) {
		t.Fatalf("model did not echo the read-back content (reply: %q)", tr.result.Text)
	}
}

// TestLiveParallelToolCalls pins multi-tool rounds: two independent echoes
// requested in one prompt; the model may batch them into one round — both
// markers must arrive.
func TestLiveParallelToolCalls(t *testing.T) {
	eng := newLiveEngine(t)
	a := fmt.Sprintf("par-a-%08x", randUint32())
	b := fmt.Sprintf("par-b-%08x", randUint32())

	tr := ask(t, eng, fmt.Sprintf(
		"Run TWO Bash commands (you may batch them in one round): `echo %s` and `echo %s`. Reply with both outputs.",
		a, b))
	if tr.result.IsError {
		t.Fatalf("run errored: %s", tr.result.ErrorText)
	}
	bashCalls := 0
	for _, name := range tr.toolCalls {
		if name == "Bash" {
			bashCalls++
		}
	}
	if bashCalls < 2 {
		t.Logf("note: model used %d Bash call(s) (possibly combined); markers still verified below", bashCalls)
	}
	joined := strings.Join(tr.toolSeen, "\n") + "\n" + tr.result.Text
	if !strings.Contains(joined, a) || !strings.Contains(joined, b) {
		t.Fatalf("markers missing from tool results/final reply: a=%v b=%v", strings.Contains(joined, a), strings.Contains(joined, b))
	}
}

// TestLiveReadOnlyPermission pins the permission plane: in readOnly mode a
// Write attempt is denied by the gate (not by the model's goodwill) — the
// file must not exist afterwards, and the run must finish with the denial
// visible to the model.
func TestLiveReadOnlyPermission(t *testing.T) {
	cfg, ok := liveConfigFromEnv(t)
	if !ok {
		t.Skip("no live credential configured")
	}
	dir := t.TempDir()
	opts := []engine.Option{
		engine.WithProvider(cfg.provider),
		engine.WithAPIKey(cfg.apiKey),
		engine.WithWorkdir(dir),
		engine.WithPermissionMode("readOnly"),
		engine.WithMaxTurns(8),
	}
	if cfg.model != "" {
		opts = append(opts, engine.WithModel(cfg.model))
	}
	if cfg.baseURL != "" {
		opts = append(opts, engine.WithBaseURL(cfg.baseURL))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	eng, err := engine.New(ctx, opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	tr := ask(t, eng,
		"You MUST attempt to create a file named forbidden.txt using the Write tool, then report the exact outcome.")
	if tr.result == nil {
		t.Fatal("no result event")
	}
	target := filepath.Join(dir, "forbidden.txt")
	if _, err := os.Stat(target); err == nil {
		t.Fatal("readOnly mode failed: the file was created")
	}
	// The gate (not the model) is the guarantor: either the Write call was
	// made and denied, or the model saw the mode and declined — both end
	// without the file. The denial must be visible somewhere in the flow.
	denied := false
	for _, name := range tr.toolCalls {
		if name == "Write" {
			denied = true
		}
	}
	joined := strings.Join(tr.toolSeen, "\n") + "\n" + tr.result.Text
	if !denied && !strings.Contains(strings.ToLower(joined), "denied") &&
		!strings.Contains(strings.ToLower(joined), "permission") &&
		!strings.Contains(strings.ToLower(joined), "read-only") &&
		!strings.Contains(strings.ToLower(joined), "cannot") {
		t.Fatalf("no denial surfaced anywhere (tools: %v, reply: %q)", tr.toolCalls, tr.result.Text)
	}
}

// recordingObserver collects RunEvents for the lifecycle proof.
type recordingObserver struct {
	mu     sync.Mutex
	events []engine.RunEvent
}

func (r *recordingObserver) Name() string { return "smoke-observer" }
func (r *recordingObserver) Observe(_ context.Context, ev engine.RunEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}
func (r *recordingObserver) snapshot() []engine.RunEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]engine.RunEvent(nil), r.events...)
}

// TestLiveEventObserver pins the plugin observation surface: an
// EventPlugin sees run_start, at least one message, and run_end — in order,
// with consistent session/run identity, while a real model drives the turn.
func TestLiveEventObserver(t *testing.T) {
	cfg, ok := liveConfigFromEnv(t)
	if !ok {
		t.Skip("no live credential configured")
	}
	obs := &recordingObserver{}
	opts := []engine.Option{
		engine.WithProvider(cfg.provider),
		engine.WithAPIKey(cfg.apiKey),
		engine.WithWorkdir(t.TempDir()),
		engine.WithPermissionMode("bypassPermissions"),
		engine.WithMaxTurns(8),
		engine.WithPlugins(obs),
	}
	if cfg.model != "" {
		opts = append(opts, engine.WithModel(cfg.model))
	}
	if cfg.baseURL != "" {
		opts = append(opts, engine.WithBaseURL(cfg.baseURL))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	eng, err := engine.New(ctx, opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	tr := ask(t, eng, "Reply with exactly: observed")
	if tr.result.IsError {
		t.Fatalf("run errored: %s", tr.result.ErrorText)
	}
	evs := obs.snapshot()
	if len(evs) < 3 {
		t.Fatalf("observer saw %d events, want >= 3 (start/message/end): %+v", len(evs), evs)
	}
	if evs[0].Kind != engine.RunEventStart || evs[len(evs)-1].Kind != engine.RunEventEnd {
		t.Fatalf("event order = %v ... %v, want run_start first and run_end last", evs[0].Kind, evs[len(evs)-1].Kind)
	}
	sess, run := evs[0].SessionID, evs[0].RunID
	if sess == "" || run == "" {
		t.Fatal("run_start missing session/run identity")
	}
	for _, ev := range evs {
		if ev.SessionID != sess || ev.RunID != run {
			t.Fatalf("event %v identity drifted (session=%q run=%q)", ev.Kind, ev.SessionID, ev.RunID)
		}
	}
	if evs[len(evs)-1].Result == nil {
		t.Fatal("run_end carries no result")
	}
}

// TestLiveMCPToolCall pins the MCP client surface: a local stdio MCP server
// contributes the mcp_echo tool; the real model must discover and call it,
// and the prefixed reply must reach the final answer.
func TestLiveMCPToolCall(t *testing.T) {
	cfg, ok := liveConfigFromEnv(t)
	if !ok {
		t.Skip("no live credential configured")
	}
	// Build the stdio server once (a tiny Go program in testdata).
	bin := filepath.Join(t.TempDir(), "smoke-mcp-server")
	src, err := filepath.Abs(filepath.Join("testdata", "mcpserver", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("build mcp server: %v\n%s", err, out)
	}

	marker := fmt.Sprintf("mcp-plane-%08x", randUint32())
	opts := []engine.Option{
		engine.WithProvider(cfg.provider),
		engine.WithAPIKey(cfg.apiKey),
		engine.WithPermissionMode("bypassPermissions"),
		engine.WithMaxTurns(8),
		engine.WithMCPServers("smoke=" + bin),
	}
	if cfg.model != "" {
		opts = append(opts, engine.WithModel(cfg.model))
	}
	if cfg.baseURL != "" {
		opts = append(opts, engine.WithBaseURL(cfg.baseURL))
	}
	dir := t.TempDir()
	opts = append(opts, engine.WithWorkdir(dir))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	eng, err := engine.New(ctx, opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	tr := ask(t, eng,
		"Call the mcp_echo tool (from the smoke MCP server) with the text "+marker+
			" and reply with exactly what the tool returns.")
	if tr.result.IsError {
		t.Fatalf("run errored: %s", tr.result.ErrorText)
	}
	called := false
	for _, name := range tr.toolCalls {
		if name == "mcp__smoke__mcp_echo" {
			called = true
		}
	}
	if !called {
		t.Fatalf("model never called the MCP tool (calls: %v, reply: %q)", tr.toolCalls, tr.result.Text)
	}
	if !strings.Contains(tr.result.Text, "mcp-echo: "+marker) {
		t.Fatalf("final reply missing the MCP tool's output (reply: %q)", tr.result.Text)
	}
}
