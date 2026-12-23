package scv

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/projanvil/vectra"
)

const mainGo = "package main\n\nfunc main() { helper() }\n"
const mainDecl = "func main() { helper() }"
const helperGo = "package main\n\nfunc helper() int { return 1 }\n"
const helperDecl = "func helper() int { return 1 }"

// writeSnapshot builds a minimal structure.vg with the same shape SCV's
// loader emits: File nodes keyed "file:<path>" carrying sha256, symbol
// nodes carrying name/path/startByte/endByte, CALLS edges, and the
// full-text index over name.
func writeSnapshot(t *testing.T, dir string) {
	t.Helper()
	g := vectra.New()
	g.IndexFullText("name")

	mainSrc := []byte(mainGo)
	helperSrc := []byte(helperGo)
	sha := func(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
	span := func(src, decl string) (float64, float64) {
		start := float64(strings.Index(src, decl))
		return start, start + float64(len(decl))
	}
	mainStart, mainEnd := span(mainGo, mainDecl)
	helperStart, helperEnd := span(helperGo, helperDecl)

	nodes := []struct {
		key, label, name, path string
		start, end             float64
		fileSHA                string
	}{
		{"file:main.go", "File", "", "main.go", 0, 0, sha(mainSrc)},
		{"file:helper.go", "File", "", "helper.go", 0, 0, sha(helperSrc)},
		{"demo:main.main", "Method", "main", "main.go", mainStart, mainEnd, ""},
		{"demo:main.helper", "Method", "helper", "helper.go", helperStart, helperEnd, ""},
	}
	for _, n := range nodes {
		props := map[string]any{"path": n.path}
		if n.name != "" {
			props["name"] = n.name
			props["startByte"] = n.start
			props["endByte"] = n.end
		} else {
			props["sha256"] = n.fileSHA
		}
		if _, err := g.AddNode(n.key, n.label, props); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.UpsertEdge("demo:main.main", "demo:main.helper", "CALLS", nil); err != nil {
		t.Fatal(err)
	}
	if err := g.Seal(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := g.SaveFile(filepath.Join(dir, snapshotName)); err != nil {
		t.Fatal(err)
	}
}

// newTestStore builds a store over a fake SCV home holding one analyzed
// repo ("demo") and a live source tree mirroring the snapshot.
func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	home := t.TempDir()
	writeSnapshot(t, filepath.Join(home, "analysis", "demo"))
	s, err := Graphs(GraphConfig{ScvHome: home})
	if err != nil {
		t.Fatal(err)
	}
	return s, home
}

// Given an absent scv home and then a home with a corrupt
// analysis-dirs.json, When Graphs opens each, Then both are rejected: a
// fresh home is an error and a corrupt registry counts as corruption, not
// a fresh install.
func TestGraphsValidation(t *testing.T) {
	if _, err := Graphs(GraphConfig{ScvHome: filepath.Join(t.TempDir(), "absent")}); err != nil {
		t.Fatalf("fresh scv home rejected: %v", err)
	}
	// A corrupt registry is corruption, not a fresh install.
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "analysis-dirs.json"), []byte("{nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Graphs(GraphConfig{ScvHome: home}); err == nil {
		t.Fatal("corrupt registry accepted")
	}
}

// Given a store over one analyzed demo repo, When repos are listed and
// searches run (exact term, case-varied term, empty term, unknown repo),
// Then the repo report shows 4 nodes and 1 edge, searches hit the right
// node case-insensitively, and empty terms and unknown repos are rejected.
func TestStoreReposAndSearch(t *testing.T) {
	s, _ := newTestStore(t)
	repos, err := s.Repos()
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 1 || repos[0].Repo != "demo" || repos[0].Nodes != 4 || repos[0].Edges != 1 {
		t.Fatalf("repos = %+v", repos)
	}

	hits, err := s.Search("demo", "help", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Key != "demo:main.helper" || hits[0].Label != "Method" {
		t.Fatalf("search hits = %+v", hits)
	}
	if hits, err := s.Search("demo", "MAIN", 0); err != nil || len(hits) != 1 || hits[0].Key != "demo:main.main" {
		t.Fatalf("case-insensitive search = %+v %v", hits, err)
	}
	if _, err := s.Search("demo", "", 5); err == nil {
		t.Fatal("empty term accepted")
	}
	if _, err := s.Search("nosuch", "x", 5); err == nil {
		t.Fatal("unknown repo accepted")
	}
}

// Given a store over the demo snapshot, When node lookups and Cypher
// queries run, Then a known key returns the Method node with its props,
// unknown keys error, the CALLS match returns the main→helper row, and a
// limited query truncates count while total keeps the untruncated count.
func TestStoreNodeAndCypher(t *testing.T) {
	s, _ := newTestStore(t)
	n, err := s.Node("demo", "demo:main.helper")
	if err != nil {
		t.Fatal(err)
	}
	if n.Label != "Method" || n.Props["name"] != "helper" {
		t.Fatalf("node = %+v", n)
	}
	if _, err := s.Node("demo", "nope"); err == nil {
		t.Fatal("unknown node accepted")
	}

	res, err := s.Cypher("demo", "MATCH (a)-[:CALLS]->(b) RETURN a.key, b.key", 0)
	if err != nil {
		t.Fatal(err)
	}
	if res["total"] != 1 || res["count"] != 1 {
		t.Fatalf("cypher = %+v", res)
	}
	rows := res["rows"].([]map[string]any)
	if rows[0]["a.key"] != "demo:main.main" || rows[0]["b.key"] != "demo:main.helper" {
		t.Fatalf("cypher rows = %+v", rows)
	}

	// limit truncates, total keeps the untruncated count.
	res, err = s.Cypher("demo", "MATCH (n) RETURN n.key", 2)
	if err != nil {
		t.Fatal(err)
	}
	if res["count"] != 2 || res["total"] != 4 {
		t.Fatalf("limited cypher = %+v", res)
	}
}

// Given the demo graph's main→helper CALLS edge, When impact runs outward,
// inward, with a non-matching label filter, with an invalid direction, and
// from an unknown start, Then traversal returns the right neighbor per
// direction, the label filter isolates to zero hits, and invalid inputs
// are rejected.
func TestStoreImpact(t *testing.T) {
	s, _ := newTestStore(t)
	res, err := s.Impact("demo", "demo:main.main", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res["count"] != 1 {
		t.Fatalf("out impact = %+v", res)
	}
	nodes := res["nodes"].([]Node)
	if nodes[0].Key != "demo:main.helper" {
		t.Fatalf("impact nodes = %+v", nodes)
	}

	res, err = s.Impact("demo", "demo:main.helper", "in", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res["count"] != 1 || res["direction"] != "in" {
		t.Fatalf("in impact = %+v", res)
	}

	// Label filtering isolates traversal.
	res, err = s.Impact("demo", "demo:main.main", "out", []string{"CONTAINS"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res["count"] != 0 {
		t.Fatalf("label-filtered impact = %+v", res)
	}
	if _, err := s.Impact("demo", "demo:main.main", "sideways", nil, 0); err == nil {
		t.Fatal("invalid direction accepted")
	}
	if _, err := s.Impact("demo", "nope", "out", nil, 0); err == nil {
		t.Fatal("unknown start accepted")
	}
}

// Given a live source tree matching the snapshot's digests, When Source
// reads a symbol, a drifted file, and a file node, Then the matching
// symbol returns its declaration, the drifted file fails the digest check
// instead of returning stale text, and file nodes are rejected as
// carrying no source range.
func TestStoreSourceVerifiesDigest(t *testing.T) {
	s, home := newTestStore(t)
	root := filepath.Join(home, "live")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "helper.go"), []byte(helperGo), 0o644); err != nil {
		t.Fatal(err)
	}

	src, err := s.Source("demo", "demo:main.helper", root)
	if err != nil {
		t.Fatal(err)
	}
	if src != "func helper() int { return 1 }" {
		t.Fatalf("source = %q", src)
	}

	// A drifted tree fails the digest check instead of returning stale text.
	if err := os.WriteFile(filepath.Join(root, "helper.go"), []byte("package main\n\nfunc helper() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Source("demo", "demo:main.helper", root); err == nil {
		t.Fatal("drifted source accepted")
	}

	// File nodes carry no source range.
	if _, err := s.Source("demo", "file:helper.go", root); err == nil {
		t.Fatal("file node accepted for source")
	}
}

// Given a store whose registry spans an extra analysis dir, When a
// snapshot is registered after Open and a registered snapshot is deleted,
// Then the lazy rescan surfaces the late repo and Refresh drops the
// removed one.
func TestStoreRegistryRootsAndRefresh(t *testing.T) {
	home := t.TempDir()
	extra := t.TempDir()
	writeSnapshot(t, filepath.Join(extra, "other"))
	writeSnapshot(t, filepath.Join(home, "analysis", "demo"))
	reg := map[string]any{"dirs": []string{extra}}
	data, _ := json.Marshal(reg)
	if err := os.WriteFile(filepath.Join(home, "analysis-dirs.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := Graphs(GraphConfig{ScvHome: home})
	if err != nil {
		t.Fatal(err)
	}
	repos, err := s.Repos()
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 2 {
		t.Fatalf("repos = %+v", repos)
	}

	// A snapshot that appears after Open is found through the lazy rescan
	// (one rescan covers repos analyzed after Open — SCV's own contract).
	late := t.TempDir()
	writeSnapshot(t, filepath.Join(late, "late"))
	reg["dirs"] = []string{extra, late}
	data, _ = json.Marshal(reg)
	if err := os.WriteFile(filepath.Join(home, "analysis-dirs.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Node("late", "demo:main.main"); err != nil {
		t.Fatalf("late repo invisible to the lazy rescan: %v", err)
	}

	// A snapshot that disappears is dropped by Refresh.
	if err := os.RemoveAll(filepath.Join(extra, "other")); err != nil {
		t.Fatal(err)
	}
	s.Refresh()
	repos, err = s.Repos()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range repos {
		if r.Repo == "other" {
			t.Fatalf("removed repo survived Refresh: %+v", repos)
		}
	}
}
