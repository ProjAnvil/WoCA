package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	partnerLadyM "github.com/projanvil/woca/partners/memory/ladym"
)

// Given a seeded personal ladyM engine, When memory export writes the
// workspace facts to a JSONL file and memory import posts them to a
// fake enterprise endpoint, Then the export file contains the fact and
// the import delivers its content under the mapped target workspace.
func TestMemoryMigrateCmdExportImport(t *testing.T) {
	isolateEnv(t)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "ladym.db")

	// Seed the personal engine with one fact.
	eng, err := partnerLadyM.Engine(partnerLadyM.EngineConfig{DBPath: dbPath, DefaultWorkspace: "/repo",
		Embedding: "hashing", LLM: "none",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Remember(t.Context(), "/repo", "exported fact", []string{"t"}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "export.jsonl")
	if err := execCmd(t, "memory", "export", "--db", dbPath, "--workspace", "/repo", "--out", out); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil || !strings.Contains(string(data), "exported fact") {
		t.Fatalf("export = %q err=%v", string(data), err)
	}

	// Import into a fake ladyM enterprise endpoint.
	var gotWorkspace, gotContent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Content   string `json:"content"`
			Workspace string `json:"workspace"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotWorkspace, gotContent = body.Workspace, body.Content
		_, _ = w.Write([]byte(`{"id":"m_1","gated":""}`))
	}))
	defer srv.Close()

	if err := execCmd(t, "memory", "import", out, "--endpoint", srv.URL, "--workspace", "woca:t:u:/target"); err != nil {
		t.Fatal(err)
	}
	if gotWorkspace != "woca:t:u:/target" || gotContent != "exported fact" {
		t.Fatalf("import got %q / %q", gotWorkspace, gotContent)
	}
	_ = url.Values{}
}

// Given memory export without --workspace and memory import of a
// nonexistent file, When each runs, Then both fail validation.
func TestMemoryMigrateCmdValidation(t *testing.T) {
	isolateEnv(t)
	if err := execCmd(t, "memory", "export"); err == nil {
		t.Fatal("export without workspace succeeded")
	}
	if err := execCmd(t, "memory", "import", "/nonexistent", "--endpoint", "http://127.0.0.1:1", "--workspace", "w"); err == nil {
		t.Fatal("import of missing file succeeded")
	}
}
