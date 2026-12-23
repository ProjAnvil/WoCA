package executor

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// wireCapture records the raw HTTP interactions issued by Sandbox so tests
// can assert the contract v2 wire shape (CONTRACT.md).
type wireCapture struct {
	mu   sync.Mutex
	reqs []capturedRequest
}

type capturedRequest struct {
	Method string
	Path   string
	Header http.Header
	Body   json.RawMessage
}

func (c *wireCapture) record(r *http.Request, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reqs = append(c.reqs, capturedRequest{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: body})
}

func (c *wireCapture) find(method, path string) *capturedRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.reqs {
		if c.reqs[i].Method == method && c.reqs[i].Path == path {
			return &c.reqs[i]
		}
	}
	return nil
}

// all returns a copy of every captured request in issue order.
func (c *wireCapture) all() []capturedRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.reqs)
}

// handler serves contract v2 well-formed responses while recording requests.
func (c *wireCapture) handler() http.Handler {
	mux := http.NewServeMux()
	respond := func(w http.ResponseWriter, v string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(v))
	}
	mux.HandleFunc("POST /sandbox/create", func(w http.ResponseWriter, r *http.Request) {
		body := readAll(r)
		c.record(r, body)
		respond(w, `{"sandbox_id":"sbx_wire"}`)
	})
	mux.HandleFunc("POST /sandbox/sbx_wire/exec", func(w http.ResponseWriter, r *http.Request) {
		body := readAll(r)
		c.record(r, body)
		respond(w, `{"exit_code":0,"stdout":"aGkK","stderr":""}`)
	})
	mux.HandleFunc("GET /sandbox/sbx_wire/read", func(w http.ResponseWriter, r *http.Request) {
		c.record(r, nil)
		respond(w, `{"content":"aGk="}`)
	})
	mux.HandleFunc("POST /sandbox/sbx_wire/write", func(w http.ResponseWriter, r *http.Request) {
		body := readAll(r)
		c.record(r, body)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /sandbox/sbx_wire/glob", func(w http.ResponseWriter, r *http.Request) {
		body := readAll(r)
		c.record(r, body)
		respond(w, `{"matches":[]}`)
	})
	mux.HandleFunc("PUT /sandbox/sbx_wire/archive", func(w http.ResponseWriter, r *http.Request) {
		c.record(r, nil)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("DELETE /sandbox/sbx_wire", func(w http.ResponseWriter, r *http.Request) {
		c.record(r, nil)
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func readAll(r *http.Request) []byte {
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, err := r.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	return buf
}

func newWireSandbox(t *testing.T) (*Sandbox, *wireCapture) {
	t.Helper()
	c := &wireCapture{}
	srv := httptest.NewServer(c.handler())
	t.Cleanup(srv.Close)
	sb, err := NewSandbox(SandboxConfig{Endpoint: srv.URL, APIKey: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Close() })
	return sb, c
}

// newWireWorkspaceSandbox is newWireSandbox with Workspace set, so wire
// tests can assert the workspace field and routing header (CONTRACT.md §1,
// §3.1).
func newWireWorkspaceSandbox(t *testing.T) (*Sandbox, *wireCapture) {
	t.Helper()
	c := &wireCapture{}
	srv := httptest.NewServer(c.handler())
	t.Cleanup(srv.Close)
	sb, err := NewSandbox(SandboxConfig{Endpoint: srv.URL, APIKey: "k1", Workspace: "ws_x"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Close() })
	return sb, c
}

// Given an API-keyed sandbox against a capturing server, When Exec runs,
// Then the exec request carries X-Woca-Sandbox-Contract: 2 and
// Authorization: Bearer k1.
func TestSandboxWireContractHeader(t *testing.T) {
	sb, c := newWireSandbox(t)
	if _, err := sb.Exec(t.Context(), ExecRequest{Name: "echo", Args: []string{"hi"}}); err != nil {
		t.Fatal(err)
	}
	req := c.find(http.MethodPost, "/sandbox/sbx_wire/exec")
	if req == nil {
		t.Fatal("exec request not captured")
	}
	if got := req.Header.Get("X-Woca-Sandbox-Contract"); got != "2" {
		t.Fatalf("contract header = %q, want 2", got)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer k1" {
		t.Fatalf("authorization = %q, want Bearer k1", got)
	}
}

// Given a sandbox created against the capturing server, When the create
// request body is decoded, Then it is JSON with cwd "/workspace".
func TestSandboxWireCreateBody(t *testing.T) {
	_, c := newWireSandbox(t)
	req := c.find(http.MethodPost, "/sandbox/create")
	if req == nil {
		t.Fatal("create request not captured")
	}
	var body map[string]any
	if err := json.Unmarshal(req.Body, &body); err != nil {
		t.Fatalf("create body not JSON: %v", err)
	}
	if body["cwd"] != "/workspace" {
		t.Fatalf("create body cwd = %v, want /workspace", body["cwd"])
	}
}

// Contract v2 workspace amendment. Given a workspace-configured sandbox,
// When the create request body is decoded, Then it carries the workspace
// ID in a dedicated "workspace" field next to cwd (which keeps its
// container-working-directory meaning).
func TestSandboxWireWorkspaceCreateBody(t *testing.T) {
	_, c := newWireWorkspaceSandbox(t)
	req := c.find(http.MethodPost, "/sandbox/create")
	if req == nil {
		t.Fatal("create request not captured")
	}
	var body map[string]any
	if err := json.Unmarshal(req.Body, &body); err != nil {
		t.Fatalf("create body not JSON: %v", err)
	}
	if body["workspace"] != "ws_x" {
		t.Fatalf("create body workspace = %v, want ws_x", body["workspace"])
	}
	if body["cwd"] != "/workspace" {
		t.Fatalf("create body cwd = %v, want /workspace", body["cwd"])
	}
}

// Given a workspace-routed sandbox, When JSON calls (exec/read/write/
// glob), the raw archive PUT, and destroy all run, Then every captured
// request — no exceptions — stamps the X-Woca-Workspace routing header
// with the workspace ID.
func TestSandboxWireWorkspaceHeaderEveryRequest(t *testing.T) {
	sb, c := newWireWorkspaceSandbox(t)
	if _, err := sb.Exec(t.Context(), ExecRequest{Name: "echo", Args: []string{"hi"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.ReadFile(t.Context(), "/workspace/a.go"); err != nil {
		t.Fatal(err)
	}
	if err := sb.WriteFile(t.Context(), "/workspace/a.go", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.Glob(t.Context(), "*.go"); err != nil {
		t.Fatal(err)
	}
	if err := sb.PutArchive(t.Context(), strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	if err := sb.Close(); err != nil {
		t.Fatal(err)
	}
	reqs := c.all()
	if len(reqs) < 7 {
		t.Fatalf("captured %d requests, want at least 7 (create/exec/read/write/glob/archive/destroy)", len(reqs))
	}
	for _, req := range reqs {
		if got := req.Header.Get("X-Woca-Workspace"); got != "ws_x" {
			t.Fatalf("%s %s: X-Woca-Workspace = %q, want ws_x", req.Method, req.Path, got)
		}
	}
}

// Given a sandbox without a workspace (personal runs), When an exec
// request is captured, Then no X-Woca-Workspace header is sent — the
// routing header is optional and servers must not require it.
func TestSandboxWireWorkspaceHeaderOmittedWhenUnset(t *testing.T) {
	sb, c := newWireSandbox(t)
	if _, err := sb.Exec(t.Context(), ExecRequest{Name: "echo"}); err != nil {
		t.Fatal(err)
	}
	req := c.find(http.MethodPost, "/sandbox/sbx_wire/exec")
	if req == nil {
		t.Fatal("exec request not captured")
	}
	if got := req.Header.Get("X-Woca-Workspace"); got != "" {
		t.Fatalf("X-Woca-Workspace = %q, want omitted", got)
	}
}

// Given a full workspace-routed sandbox lifetime (create + exec + close),
// When every captured request is inspected, Then the wire carries no
// /workspace/sync request and no archive traffic — the sync surface is
// gone and archives are user-initiated only.
func TestSandboxWireWorkspaceLifecycleZeroTransfer(t *testing.T) {
	sb, c := newWireWorkspaceSandbox(t)
	if _, err := sb.Exec(t.Context(), ExecRequest{Name: "echo", Args: []string{"hi"}}); err != nil {
		t.Fatal(err)
	}
	if err := sb.Close(); err != nil {
		t.Fatal(err)
	}
	for _, req := range c.all() {
		if strings.Contains(req.Path, "/workspace/sync") {
			t.Errorf("sync request on the wire: %s %s", req.Method, req.Path)
		}
		if strings.HasSuffix(req.Path, "/archive") {
			t.Errorf("archive request on the wire: %s %s", req.Method, req.Path)
		}
	}
}

// Given an Exec with args, Dir, env, and stdin, When the exec request
// body is decoded, Then argv preserves quoted args, cwd and env map
// across (including an empty value), stdin is base64, timeout_ms is
// present, and the v1 "command" field is gone.
func TestSandboxWireExecBody(t *testing.T) {
	sb, c := newWireSandbox(t)
	if _, err := sb.Exec(t.Context(), ExecRequest{
		Name:  "echo",
		Args:  []string{"a b", "c"},
		Dir:   "/workspace",
		Env:   []string{"FOO=bar", "EMPTY="},
		Stdin: []byte("line1\n"),
	}); err != nil {
		t.Fatal(err)
	}
	req := c.find(http.MethodPost, "/sandbox/sbx_wire/exec")
	if req == nil {
		t.Fatal("exec request not captured")
	}
	var body map[string]any
	if err := json.Unmarshal(req.Body, &body); err != nil {
		t.Fatalf("exec body not JSON: %v", err)
	}
	argv, ok := body["argv"].([]any)
	if !ok || len(argv) != 3 || argv[0] != "echo" || argv[1] != "a b" || argv[2] != "c" {
		t.Fatalf("argv = %v, want [echo a\\ b c]", body["argv"])
	}
	if body["cwd"] != "/workspace" {
		t.Fatalf("cwd = %v, want /workspace", body["cwd"])
	}
	env, ok := body["env"].(map[string]any)
	if !ok || env["FOO"] != "bar" || env["EMPTY"] != "" {
		t.Fatalf("env = %v, want {FOO:bar, EMPTY:}", body["env"])
	}
	if got, want := body["stdin"], base64.StdEncoding.EncodeToString([]byte("line1\n")); got != want {
		t.Fatalf("stdin = %v, want %q", got, want)
	}
	if _, ok := body["timeout_ms"]; !ok {
		t.Fatal("timeout_ms missing from exec body")
	}
	if _, ok := body["command"]; ok {
		t.Fatal("v1 command field still present")
	}
}

// Given a backend answering with base64 stdout, When Exec decodes the
// result, Then Stdout arrives as the decoded "hi\n".
func TestSandboxWireExecDecodesBase64(t *testing.T) {
	sb, _ := newWireSandbox(t)
	res, err := sb.Exec(t.Context(), ExecRequest{Name: "echo", Args: []string{"hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Stdout) != "hi\n" {
		t.Fatalf("stdout = %q, want %q (base64-decoded)", res.Stdout, "hi\n")
	}
}

// Given a WriteFile with content and 0755 perms, When the write request
// body is decoded, Then path, base64 content, and the octal mode all
// arrive as specified.
func TestSandboxWireWriteMode(t *testing.T) {
	sb, c := newWireSandbox(t)
	if err := sb.WriteFile(t.Context(), "/workspace/x.sh", []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	req := c.find(http.MethodPost, "/sandbox/sbx_wire/write")
	if req == nil {
		t.Fatal("write request not captured")
	}
	var body map[string]any
	if err := json.Unmarshal(req.Body, &body); err != nil {
		t.Fatalf("write body not JSON: %v", err)
	}
	if body["path"] != "/workspace/x.sh" {
		t.Fatalf("path = %v", body["path"])
	}
	if got, want := body["content"], base64.StdEncoding.EncodeToString([]byte("#!/bin/sh\n")); got != want {
		t.Fatalf("content = %v, want %q", got, want)
	}
	if mode, ok := body["mode"].(float64); !ok || int(mode) != 0o755 {
		t.Fatalf("mode = %v, want %d", body["mode"], 0o755)
	}
}
