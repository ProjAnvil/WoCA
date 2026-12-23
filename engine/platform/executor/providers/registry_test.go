package providers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/platform/executor/fakesandbox"
)

// Given type "contract-http" and a live fakesandbox endpoint, When New
// builds the executor and Exec echoes through it, Then the Sandbox works
// and is closeable — the dispatch is pinned.
func TestNewContractHTTP(t *testing.T) {
	addr := fakesandbox.Addr(t)
	x, err := New(Config{
		Type:     "contract-http",
		Endpoint: addr,
		Timeout:  30 * time.Second,
	})
	if err != nil {
		t.Fatalf("New(contract-http): %v", err)
	}
	res, err := x.Exec(t.Context(), executor.ExecRequest{Name: "echo", Args: []string{"registry"}})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if strings.TrimSpace(string(res.Stdout)) != "registry" {
		t.Fatalf("Exec stdout = %q, want %q", res.Stdout, "registry")
	}
	if c, ok := x.(interface{ Close() error }); ok {
		if err := c.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
}

// Given type "cfbridge" and a bridge stub answering create (with bearer
// auth) and delete, When New provisions and Close destroys, Then the
// create endpoint is called and the returned Executor implements
// io.Closer — the dispatch is pinned.
func TestNewCfbridge(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/sandbox", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer k1" {
			t.Errorf("Authorization = %q, want Bearer k1", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"sbx_r"}`))
	})
	mux.HandleFunc("DELETE /v1/sandbox/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	x, err := New(Config{
		Type:     "cfbridge",
		Endpoint: srv.URL,
		APIKey:   "k1",
		Timeout:  5 * time.Second,
	})
	if err != nil {
		t.Fatalf("New(cfbridge): %v", err)
	}
	if c, ok := x.(interface{ Close() error }); ok {
		if err := c.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	} else {
		t.Fatal("cfbridge executor must implement io.Closer")
	}
}

// Given unregistered provider types, When New is called for each, Then
// it errors and — for non-empty names — names the offending type.
func TestNewUnknownType(t *testing.T) {
	for _, ty := range []string{"e2b", "daytona", "modal", "microsandbox", "sidecar", "bogus", ""} {
		_, err := New(Config{Type: ty, Endpoint: "http://sandbox.local"})
		if err == nil {
			t.Fatalf("New(type=%q): want error, got nil", ty)
		}
		if ty != "" && !strings.Contains(err.Error(), ty) {
			t.Errorf("New(type=%q) error %q does not mention the type", ty, err)
		}
	}
}

// Given endpoints that are not absolute URLs, When New is called, Then
// it rejects each before any provider is constructed.
func TestNewInvalidEndpoint(t *testing.T) {
	for _, ep := range []string{"", "not a url", "localhost:8080", "http://", "://x"} {
		_, err := New(Config{Type: "contract-http", Endpoint: ep})
		if err == nil {
			t.Fatalf("New(endpoint=%q): want error, got nil", ep)
		}
	}
}
