package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/rs/zerolog"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/agents"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/skills"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/session"
	"github.com/projanvil/woca/internal/slashcmds"
)

// newTestServer builds a server from cfg and serves it for the test's
// lifetime — the construct-serve-cleanup dance every server test repeated
// inline. A nil Static gets an empty MapFS so the SPA handler never reads
// a missing embed.
func newTestServer(t *testing.T, cfg Config) *httptest.Server {
	t.Helper()
	if cfg.Static == nil {
		cfg.Static = fstest.MapFS{}
	}
	if cfg.Logger.GetLevel() == zerolog.NoLevel {
		cfg.Logger = zerolog.Nop()
	}
	s := New(cfg)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func newTestAgent(t *testing.T) *agent.Agent {
	t.Helper()
	// First response asks a question (interrupts), second answers in prose.
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "AskUserQuestion", Args: map[string]any{
					"questions": []any{
						map[string]any{"question": "pick one"},
					},
				}},
			}},
			messages.AI("thanks"),
		),
	)
	a, err := agent.New(agent.Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
		RecursionLimit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Given a run that parks on an ask-user interrupt,
// When its SSE stream is read and the question is answered,
// Then the stream is text/event-stream, a tool_call precedes an "ask"
// interrupt, and the answer resolves the run to done.
func TestRunStreamsAndResolvesInterrupt(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	runID, _ := createRun(t, ts.URL, "")

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/runs/"+runID+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content-type = %q, want text/event-stream", ct)
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)

	// Phase 1: read until the interrupt arrives.
	toolCallSeen := false
	interruptKind := ""
	for interruptKind == "" {
		ev, ok := readSSEEvent(sc)
		if !ok {
			t.Fatal("stream ended before interrupt")
		}
		switch ev.Type {
		case "tool_call":
			toolCallSeen = true
		case "interrupt":
			var payload struct {
				Kind string `json:"kind"`
			}
			if err := json.Unmarshal([]byte(ev.Data), &payload); err != nil {
				t.Fatalf("bad interrupt payload %q: %v", ev.Data, err)
			}
			interruptKind = payload.Kind
		}
	}
	if !toolCallSeen {
		t.Fatal("expected a tool_call event before the interrupt")
	}
	if interruptKind != "ask" {
		t.Fatalf("interrupt kind = %q, want ask", interruptKind)
	}

	// Phase 2: answer the question and read until the run finishes.
	if err := postJSON(t, ts.URL+"/api/runs/"+runID+"/answer", `{"answers":["A"]}`); err != nil {
		t.Fatal(err)
	}
	for {
		ev, ok := readSSEEvent(sc)
		if !ok {
			t.Fatal("stream ended before done")
		}
		switch ev.Type {
		case "done":
			return
		case "error":
			t.Fatalf("run failed: %s", ev.Data)
		}
	}
}

// Given a static FS with index.html and an asset,
// When /, /assets/app.js and a client-side route are fetched,
// Then each answers 200 with its content — the SPA fallback serving the
// shell for client-side routes.
func TestStaticServingAndSPAFallback(t *testing.T) {
	static := fstest.MapFS{
		"index.html":    &fstest.MapFile{Data: []byte("<!doctype html><html>app</html>")},
		"assets/app.js": &fstest.MapFile{Data: []byte("console.log('hi')")},
	}
	s := New(Config{Static: static, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	cases := []struct {
		path string
		want string
	}{
		{"/", "app"},
		{"/assets/app.js", "console.log"},
		{"/sessions/123", "app"}, // SPA fallback for client-side routes
	}
	for _, c := range cases {
		resp, err := http.Get(ts.URL + c.path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d", c.path, resp.StatusCode)
		}
		if !strings.Contains(string(body), c.want) {
			t.Fatalf("GET %s: body %q does not contain %q", c.path, body, c.want)
		}
	}
}

// Given a transcript with human, tool and AI messages,
// When it is saved and reloaded from the session store,
// Then the round trip preserves every message including the tool result's
// call id and content.
func TestSessionStoreRoundTrip(t *testing.T) {
	st := newSessionStore(t.TempDir())
	msgs := []messages.Message{
		messages.Human("hi"),
		{Role: messages.RoleTool, ToolCallID: "1", Content: "tool result"},
		messages.AI("done"),
	}
	if err := st.save(t.Context(), "s1", msgs, ""); err != nil {
		t.Fatal(err)
	}
	got := st.load(t.Context(), "s1")
	if len(got) != len(msgs) {
		t.Fatalf("len = %d, want %d", len(got), len(msgs))
	}
	if got[1].Role != messages.RoleTool || got[1].ToolCallID != "1" || got[1].Content != "tool result" {
		t.Fatalf("tool message not preserved: %+v", got[1])
	}
}

// Given a completed session holding a transcript and a goal sidecar,
// When the session is deleted (and a late save from the finished run and an
// unknown-id delete follow),
// Then the transcript, goal sidecar and index entry are all gone, the late
// save resurrects nothing, and deleting an unknown id stays idempotently
// 200.
func TestSessionDelete(t *testing.T) {
	dir := t.TempDir()
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop(), SessionDir: dir})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	runID, sessionID := createRun(t, ts.URL, "")
	driveToDone(t, ts.URL, runID)
	st := s.sessions
	st.saveGoal(sessionID, &agent.Goal{Objective: "x"})

	req, err := http.NewRequest(http.MethodDelete, ts.URL+"/api/sessions/"+sessionID, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE status = %d", resp.StatusCode)
	}

	for _, name := range []string{sessionID + ".jsonl", sessionID + ".goal.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s still exists after delete (err=%v)", name, err)
		}
	}
	if idx := st.loadIndex(); len(idx) != 0 {
		t.Fatalf("index should be empty after delete, got %+v", idx)
	}
	if list, err := st.list(); err != nil || len(list) != 0 {
		t.Fatalf("list after delete = %v (err %v), want empty", list, err)
	}

	// A run completing after its session was deleted must not resurrect it.
	if err := st.save(t.Context(), sessionID, []messages.Message{messages.Human("again")}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, sessionID+".jsonl")); !os.IsNotExist(err) {
		t.Fatal("late save resurrected a deleted session transcript")
	}

	// Deleting an unknown id still succeeds (idempotent).
	req2, err := http.NewRequest(http.MethodDelete, ts.URL+"/api/sessions/does-not-exist", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("DELETE unknown id status = %d, want 200", resp2.StatusCode)
	}
}

// Given the /goal command over HTTP (a plain-prose model keeps the loop
// benign),
// When free text, explicit verbs and flags-only are posted,
// Then free text sets the objective and starts a goal run (the exact input
// that used to 400 "unknown /goal subcommand"), explicit verbs keep
// priority (status summarizes, clear succeeds), and flags without an
// objective are a 400 usage error.
func TestGoalCommandFreeTextSetsObjective(t *testing.T) {
	// A plain-prose model keeps the background goal loop benign (no
	// AskUserQuestion interrupt that nothing would resolve).
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(messages.AI("cycle done")),
	)
	a, err := agent.New(agent.Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
		RecursionLimit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{Agent: a, Static: fstest.MapFS{}, Logger: zerolog.Nop(), SessionDir: t.TempDir()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	post := func(command string) (int, map[string]any) {
		body, _ := json.Marshal(map[string]string{"command": command})
		resp, err := http.Post(ts.URL+"/api/sessions/s1/goal", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// Free text (no "set" verb) is the objective — this exact input used to
	// 400 with `unknown /goal subcommand`.
	code, out := post("can you use this skill?")
	if code != http.StatusOK {
		t.Fatalf("free-text /goal status = %d, want 200 (out=%v)", code, out)
	}
	g, _ := out["goal"].(map[string]any)
	if g == nil || g["objective"] != "can you use this skill?" {
		t.Fatalf("free-text objective = %v", out["goal"])
	}
	if id, _ := out["run_id"].(string); id == "" {
		t.Fatalf("goal run not started: %v", out["run_id"])
	}

	// Explicit verbs keep priority over the free-text fallback.
	if code, out := post("status"); code != http.StatusOK || !strings.Contains(out["output"].(string), "goal [") {
		t.Fatalf("/goal status = %d %v, want goal summary", code, out["output"])
	}
	if code, _ := post("clear"); code != http.StatusOK {
		t.Fatalf("/goal clear status = %d", code)
	}

	// Flags without an objective are still a usage error.
	if code, out := post("--cycles 3"); code != http.StatusBadRequest {
		t.Fatalf("flags-only /goal status = %d, want 400 (out=%v)", code, out)
	}
}

// Given a completed run on a server whose WorkDir mirrors the real binary
// (workspace-tagged saves land in the listing index),
// When the transcript is fetched and sessions are listed,
// Then the persisted transcript carries the tool result, and the session
// appears in the list endpoint.
func TestSessionPersistenceAndList(t *testing.T) {
	dir := t.TempDir()
	// WorkDir mirrors the real binary (always resolved non-empty): saves are
	// tagged with the workspace, which puts them in the listing index.
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop(), SessionDir: dir, WorkDir: dir})
	// The transcript save fires after the done event (its ctx is
	// deliberately WithoutCancel): wait for it before t.TempDir cleanup,
	// same race as the SSE replay tests.
	saved := make(chan string, 4)
	s.sessions.testAfterSave = func(id string) { saved <- id }
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	runID, sessionID := createRun(t, ts.URL, "")
	driveToDone(t, ts.URL, runID)
	select {
	case <-saved:
	case <-time.After(10 * time.Second):
		t.Fatal("transcript save not completed")
	}

	// The transcript (including the tool result) is persisted under the session.
	resp, err := http.Get(ts.URL + "/api/sessions/" + sessionID)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		ID       string `json:"id"`
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.ID != sessionID {
		t.Fatalf("session id = %q, want %q", got.ID, sessionID)
	}
	foundTool := false
	for _, m := range got.Messages {
		if m.Role == "tool" {
			foundTool = true
		}
	}
	if !foundTool {
		t.Fatalf("transcript should contain a tool result, got roles: %+v", got.Messages)
	}

	// The session appears in the list endpoint.
	listResp, err := http.Get(ts.URL + "/api/sessions")
	if err != nil {
		t.Fatal(err)
	}
	defer listResp.Body.Close()
	var list []struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(listResp.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range list {
		if s.ID == sessionID {
			found = true
		}
	}
	if !found {
		t.Fatalf("session %q not found in list", sessionID)
	}
}

// Given a workspace tree with text, code, nested docs and node_modules,
// When GET /api/workspace renders the tree,
// Then the root is a dir with top-level files inline (small text with
// content, code without), docs nested with their content, and
// node_modules excluded.
func TestWorkspace(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("README.md", "# hello")
	mustWrite("main.go", "package main")
	mustWrite("docs/design.md", "## design")
	mustWrite("node_modules/dep/index.js", "// should be excluded")

	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop(), WorkDir: dir})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/workspace")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var root struct {
		Name     string `json:"name"`
		Kind     string `json:"kind"`
		Children []struct {
			Name     string `json:"name"`
			Kind     string `json:"kind"`
			Content  string `json:"content"`
			Children []struct {
				Name    string `json:"name"`
				Kind    string `json:"kind"`
				Content string `json:"content"`
			} `json:"children"`
		} `json:"children"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&root); err != nil {
		t.Fatal(err)
	}
	if root.Kind != "dir" {
		t.Fatalf("root kind = %q, want dir", root.Kind)
	}

	fileContent := map[string]string{}
	for _, c := range root.Children {
		if c.Kind == "file" {
			fileContent[c.Name] = c.Content
		}
		if c.Name == "node_modules" {
			t.Fatal("node_modules should be excluded")
		}
	}
	if fileContent["README.md"] != "# hello" {
		t.Fatalf("README.md content = %q, want %q", fileContent["README.md"], "# hello")
	}
	if got, ok := fileContent["main.go"]; !ok || got != "" {
		t.Fatalf("main.go should be listed without content, got %q (ok=%v)", got, ok)
	}

	foundDesign := false
	for _, c := range root.Children {
		if c.Name != "docs" {
			continue
		}
		for _, d := range c.Children {
			if d.Name == "design.md" && d.Content == "## design" {
				foundDesign = true
			}
		}
	}
	if !foundDesign {
		t.Fatal("docs/design.md not found with content")
	}
}

// Given text, binary and missing files plus a traversal path,
// When the workspace file endpoint fetches each,
// Then text files serve their content, the binary is 415, and missing and
// traversal paths are 404.
func TestWorkspaceFileEndpoint(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("main.go", "package main\n")
	write("img.png", "\x00\x01\x02binary")
	write("README.md", "# hello")

	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop(), WorkDir: dir})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	get := func(path string) (int, string) {
		resp, err := http.Get(ts.URL + "/api/workspace/file?path=" + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	if code, body := get("main.go"); code != http.StatusOK || !strings.Contains(body, "package main") {
		t.Fatalf("main.go: status %d body %s", code, body)
	}
	if code, body := get("README.md"); code != http.StatusOK || !strings.Contains(body, "# hello") {
		t.Fatalf("README.md: status %d body %s", code, body)
	}
	if code, _ := get("img.png"); code != http.StatusUnsupportedMediaType {
		t.Fatalf("img.png: status %d, want 415", code)
	}
	if code, _ := get("missing.go"); code != http.StatusNotFound {
		t.Fatalf("missing.go: status %d, want 404", code)
	}
	if code, _ := get("../escape.go"); code != http.StatusNotFound {
		t.Fatalf("traversal: status %d, want 404", code)
	}
}

// Given a legacy session (a transcript predating the store, folded into
// the index by startup reconcile) and one explicitly tagged with another
// workspace,
// When sessions are listed,
// Then the legacy entry falls back to the store's default workspace with
// its name derived, and the tagged entry reports its own workspace and
// name.
func TestSessionListGroupsByWorkspace(t *testing.T) {
	dir := t.TempDir()
	// Legacy session: a transcript with no metadata, present before the
	// store starts. Startup reconcile folds it into the index; the entry
	// carries no workspace, so it falls back to the store default.
	legacy := []messages.Message{messages.Human("old")}
	if err := session.Save(filepath.Join(dir, "legacy.jsonl"), legacy); err != nil {
		t.Fatal(err)
	}
	st := newSessionStore(dir)
	st.defaultWorkspace = "/tmp/current-project"
	// New session explicitly tagged with another workspace.
	if err := st.save(t.Context(), "tagged", []messages.Message{messages.Human("new")}, "/tmp/other-project"); err != nil {
		t.Fatal(err)
	}

	list, err := st.list()
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]sessionSummary{}
	for _, s := range list {
		byID[s.ID] = s
	}
	if byID["legacy"].Workspace != "/tmp/current-project" {
		t.Fatalf("legacy workspace = %q, want default", byID["legacy"].Workspace)
	}
	if byID["legacy"].WorkspaceName != "current-project" {
		t.Fatalf("legacy workspace name = %q", byID["legacy"].WorkspaceName)
	}
	if byID["tagged"].Workspace != "/tmp/other-project" || byID["tagged"].WorkspaceName != "other-project" {
		t.Fatalf("tagged workspace = %+v", byID["tagged"])
	}
}

// Given tilde, absolute, relative and ~user paths,
// When expandHomePath resolves them,
// Then only ~ and ~/ expand to the home dir; the rest pass through
// unchanged.
func TestExpandHomePath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	cases := map[string]string{
		"~":                home,
		"~/project":        home + "/project",
		"/abs/project":     "/abs/project",
		"relative/project": "relative/project",
		"~user/project":    "~user/project", // only ~ / ~/ are expanded
	}
	for in, want := range cases {
		if got := expandHomePath(in); got != want {
			t.Errorf("expandHomePath(%q) = %q, want %q", in, got, want)
		}
	}
}

// Given a session created with a tilde workspace,
// When the response is decoded,
// Then the workspace is expanded to the home dir and its name derives from
// the final path segment.
func TestCreateSessionExpandsTildeWorkspace(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	resp, err := http.Post(ts.URL+"/api/sessions", "application/json",
		strings.NewReader(`{"workspace":"~/my-project"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		SessionID     string `json:"session_id"`
		Workspace     string `json:"workspace"`
		WorkspaceName string `json:"workspace_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.SessionID == "" {
		t.Fatal("missing session_id")
	}
	if body.Workspace != home+"/my-project" {
		t.Fatalf("workspace = %q, want %q", body.Workspace, home+"/my-project")
	}
	if body.WorkspaceName != "my-project" {
		t.Fatalf("workspace_name = %q", body.WorkspaceName)
	}
}

// Given an agent with a registered skill and an agent definition,
// When completions are listed,
// Then every builtin slash command is present with its description, the
// skill is merged in beside them, and the agents list carries the
// definition.
func TestCompletionsEndpoint(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	s.agent.SetSkills([]skills.Skill{{Name: "commit", Description: "create a commit"}})
	s.agent.SetAgentDefinitions([]agents.Definition{{Name: "reviewer", Description: "code review"}})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/completions")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		Skills []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"skills"`
		Agents []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"agents"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}

	byName := map[string]string{}
	for _, e := range got.Skills {
		byName[e.Name] = e.Description
	}
	// Builtin slash commands (the TUI console's table) are all present…
	for _, c := range slashcmds.Builtin() {
		if byName[c.Name] != c.Description {
			t.Fatalf("builtin command %q missing from completions (got %q)", c.Name, byName[c.Name])
		}
	}
	// …and the agent's skills are merged in.
	if byName["commit"] != "create a commit" {
		t.Fatalf("skill commit missing: %+v", byName)
	}
	if len(got.Skills) != len(slashcmds.Builtin())+1 {
		t.Fatalf("skills count = %d, want %d", len(got.Skills), len(slashcmds.Builtin())+1)
	}
	if len(got.Agents) != 1 || got.Agents[0].Name != "reviewer" || got.Agents[0].Description != "code review" {
		t.Fatalf("agents = %+v", got.Agents)
	}
}

// Given a run posted with a base64 PNG attachment,
// When the run completes and an invalid MIME attachment follows,
// Then the persisted transcript carries the image block on the human
// message verbatim, and the invalid attachment is rejected 400 before the
// run starts.
func TestRunWithImageAttachment(t *testing.T) {
	dir := t.TempDir()
	s := New(Config{
		Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop(),
		SessionDir: dir,
	})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	// 1x1 red PNG.
	png := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	body := fmt.Sprintf(`{"prompt":"what is this?","attachments":[{"name":"shot.png","mime_type":"image/png","data":%q}]}`, png)
	resp, err := http.Post(ts.URL+"/api/runs", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		RunID     string `json:"run_id"`
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if created.RunID == "" {
		t.Fatal("no run id")
	}
	driveToDone(t, ts.URL, created.RunID)

	// The persisted transcript carries the image block on the human message.
	sess, err := http.Get(ts.URL + "/api/sessions/" + created.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Body.Close()
	var transcript struct {
		Messages []struct {
			Role          string `json:"role"`
			ContentBlocks []struct {
				Type     string `json:"type"`
				MimeType string `json:"mime_type"`
				Base64   string `json:"base64"`
			} `json:"content_blocks"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(sess.Body).Decode(&transcript); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range transcript.Messages {
		if m.Role != "human" {
			continue
		}
		for _, b := range m.ContentBlocks {
			if b.Type == "image" && b.MimeType == "image/png" && b.Base64 == png {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("human message should carry the image block, got %+v", transcript.Messages)
	}

	// Invalid attachments are rejected before the run starts.
	bad := `{"prompt":"x","attachments":[{"name":"a.exe","mime_type":"application/octet-stream","data":"YQ=="}]}`
	resp, err = http.Post(ts.URL+"/api/runs", "application/json", strings.NewReader(bad))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad attachment status = %d, want 400", resp.StatusCode)
	}
}

// Given a full run whose session belongs to a non-default workspace (the
// memory subsystem must agree with the panel),
// When the run completes and the turn prefetch fires,
// Then auto-retain records the episode on the REQUEST workspace resolved
// through the run ctx (not the agent-global field), and the prefetch Recall
// lands on that same workspace.
func TestRunScopesMemoryToSessionWorkspace(t *testing.T) {
	f := &fakeMemEngine{}
	a := newTestAgent(t)
	a.SetMemoryEngine(f)
	s := New(Config{Agent: a, Static: fstest.MapFS{}, Logger: zerolog.Nop(), WorkDir: "/ws/server"})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	body := `{"prompt":"how does auth work?","workspace":"/ws/session"}`
	resp, err := http.Post(ts.URL+"/api/runs", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		RunID     string `json:"run_id"`
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if created.RunID == "" {
		t.Fatal("no run id")
	}
	driveToDone(t, ts.URL, created.RunID)

	// RetainRun completes before the "done" event, so the episode is already
	// in: the Q/A material rides the episode (auto-retain never writes facts
	// directly — consolidation is the fact layer's only door).
	if ev := f.Events(); len(ev) != 1 || !strings.HasPrefix(ev[0], "/ws/session|") ||
		!strings.Contains(ev[0], "Q: how does auth work?") || !strings.HasSuffix(ev[0], "|success") {
		t.Fatalf("events = %v, want the retained episode in /ws/session", ev)
	}
	// Prefetch is asynchronous: poll for its Recall to land on the same
	// workspace the memory panel would query.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ws, _ := f.recordedRecall(); ws == "/ws/session" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, ws, _ := f.recordedRecall()
	t.Fatalf("prefetch recall workspace = %q, want /ws/session", ws)
}

// Given the health endpoint, When GET /api/health is served,
// Then it reports ok=true.
func TestHealth(t *testing.T) {
	s := New(Config{Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["ok"] != true {
		t.Fatalf("health = %v, want ok=true", body)
	}
}

// --- helpers ---

func createRun(t *testing.T, base, sessionID string) (string, string) {
	t.Helper()
	body := fmt.Sprintf(`{"prompt":"hi","session_id":%q}`, sessionID)
	resp, err := http.Post(base+"/api/runs", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var created struct {
		RunID     string `json:"run_id"`
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.RunID == "" {
		t.Fatal("empty run_id")
	}
	if created.SessionID == "" {
		t.Fatal("empty session_id")
	}
	return created.RunID, created.SessionID
}

// driveToDone subscribes to a run's SSE stream, answers the first interrupt,
// and blocks until the run reaches a terminal state.
func driveToDone(t *testing.T, base, runID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/runs/"+runID+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)

	for {
		ev, ok := readSSEEvent(sc)
		if !ok {
			t.Fatal("stream ended before interrupt")
		}
		if ev.Type == "interrupt" {
			var payload struct {
				Kind string `json:"kind"`
			}
			if err := json.Unmarshal([]byte(ev.Data), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Kind == "ask" {
				if err := postJSON(t, base+"/api/runs/"+runID+"/answer", `{"answers":["A"]}`); err != nil {
					t.Fatal(err)
				}
			} else if err := postJSON(t, base+"/api/runs/"+runID+"/answer", `{"approve":true}`); err != nil {
				t.Fatal(err)
			}
			break
		}
		if ev.Type == "done" || ev.Type == "error" {
			t.Fatalf("run ended before interrupt: %s %s", ev.Type, ev.Data)
		}
	}

	for {
		ev, ok := readSSEEvent(sc)
		if !ok {
			t.Fatal("stream ended before done")
		}
		if ev.Type == "done" {
			return
		}
		if ev.Type == "error" {
			t.Fatalf("run error: %s", ev.Data)
		}
	}
}

func postJSON(t *testing.T, url, body string) error {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("POST %s: status %d", url, resp.StatusCode)
	}
	return nil
}

// readSSEEvent reads one complete SSE event (an `event:` line followed by a
// `data:` line and a blank line).
func readSSEEvent(sc *bufio.Scanner) (struct {
	Type string
	Data string
}, bool) {
	var ev struct {
		Type string
		Data string
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event:"):
			ev.Type = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			ev.Data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		case line == "" && (ev.Type != "" || ev.Data != ""):
			return ev, true
		}
	}
	return ev, false
}

// Given the queued-input endpoint over an unknown run and a parked run,
// When input is posted,
// Then the unknown run is 404, empty text is 400, and valid text queues
// with ok=true and queued=1.
func TestQueueInputEndpoint(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	// Unknown run.
	resp, err := http.Post(ts.URL+"/api/runs/run-999/input", "application/json", strings.NewReader(`{"text":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown run status = %d, want 404", resp.StatusCode)
	}

	// Create a run (it will interrupt on AskUserQuestion and park).
	body, _ := json.Marshal(map[string]string{"prompt": "ask me"})
	resp, err = http.Post(ts.URL+"/api/runs", "application/json", bytesReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		RunID string `json:"run_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if created.RunID == "" {
		t.Fatal("no run id")
	}

	// Empty text is rejected.
	resp, err = http.Post(ts.URL+"/api/runs/"+created.RunID+"/input", "application/json", strings.NewReader(`{"text":"  "}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty text status = %d, want 400", resp.StatusCode)
	}

	// Valid input is queued.
	resp, err = http.Post(ts.URL+"/api/runs/"+created.RunID+"/input", "application/json", strings.NewReader(`{"text":"mid-turn note"}`))
	if err != nil {
		t.Fatal(err)
	}
	var queued struct {
		OK     bool `json:"ok"`
		Queued int  `json:"queued"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&queued); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !queued.OK || queued.Queued != 1 {
		t.Fatalf("queue response = %+v", queued)
	}
}

func bytesReader(b []byte) io.Reader { return strings.NewReader(string(b)) }

// Given more finished runs registered than maxRetainedRuns,
// When pruning runs (an unfinished live run also registered),
// Then only maxRetainedRuns are retained and the unfinished run is never
// pruned so a live stream is not dropped.
func TestRegisterRunPrunesFinishedRuns(t *testing.T) {
	s := &Server{runs: map[string]*Run{}}
	for i := range maxRetainedRuns + 10 {
		run := newRun(fmt.Sprintf("run-%d", i), nil, t.Context(), func() {})
		s.registerRun(run.id, run)
		run.finish("done", nil)
	}
	s.mu.Lock()
	n := len(s.runs)
	s.mu.Unlock()
	if n != maxRetainedRuns {
		t.Fatalf("retained %d runs, want %d", n, maxRetainedRuns)
	}

	// An unfinished run blocks pruning so a live stream is never dropped.
	s2 := &Server{runs: map[string]*Run{}}
	live := newRun("live", nil, t.Context(), func() {})
	s2.registerRun(live.id, live)
	for i := range maxRetainedRuns + 5 {
		run := newRun(fmt.Sprintf("r-%d", i), nil, t.Context(), func() {})
		s2.registerRun(run.id, run)
		run.finish("done", nil)
	}
	s2.mu.Lock()
	if _, ok := s2.runs["live"]; !ok {
		s2.mu.Unlock()
		t.Fatal("unfinished run was pruned")
	}
	s2.mu.Unlock()
}
