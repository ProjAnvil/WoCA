// graph.go is the read-only query surface over SCV structure snapshots:
// Store discovers <repo>/structure.vg under the analysis roots, caches
// loaded graphs, and answers Repos, Search, Node, Cypher, Impact and
// sha256-verified Source queries.

package scv

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/projanvil/vectra"
)

// defaultRowLimit caps Cypher rows and impact nodes when the caller
// passes limit <= 0 (SCV's own default).
const defaultRowLimit = 1000

// snapshotName is the per-repo file every SCV analysis produces.
const snapshotName = "structure.vg"

// Node is one graph node: a stable key, a label (File, Type, Method,
// Bean, ...), and the properties the analyzer extracted.
type Node struct {
	Key   string         `json:"key"`
	Label string         `json:"label"`
	Props map[string]any `json:"props,omitempty"`
}

// RepoInfo describes one analyzed repository.
type RepoInfo struct {
	Repo  string `json:"repo"`
	File  string `json:"file"`
	Nodes int    `json:"nodes"`
	Edges int    `json:"edges"`
}

// Store is the read-only query surface over SCV structure snapshots.
// It scans the analysis-dirs registry plus the default analysis root,
// looking for <root>/<repo>/structure.vg, loads each snapshot on first
// use, and caches it. Store is safe for concurrent use. Call Refresh
// after a new run finishes.
type Store struct {
	registryPath string
	defaultRoot  string

	mu     sync.Mutex
	files  map[string]string // repo name -> structure.vg path
	graphs map[string]*vectra.Graph
}

func openStore(registryPath, defaultRoot string) (*Store, error) {
	s := &Store{
		registryPath: registryPath,
		defaultRoot:  defaultRoot,
		files:        map[string]string{},
		graphs:       map[string]*vectra.Graph{},
	}
	if _, err := s.roots(); err != nil {
		return nil, err
	}
	s.rescan()
	return s, nil
}

// roots lists the scan roots: registry dirs in append order, deduped,
// with the default root always last (it wins on repo-name collisions).
func (s *Store) roots() ([]string, error) {
	dirs, err := readRegistry(s.registryPath)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(dirs)+1)
	roots := make([]string, 0, len(dirs)+1)
	for _, d := range append(dirs, s.defaultRoot) {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		roots = append(roots, d)
	}
	return roots, nil
}

// readRegistry parses {"dirs": [...]} at path. A missing file is a
// fresh install (empty list); unparseable content is corruption.
func readRegistry(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("scv: read registry %s: %w", path, err)
	}
	var reg struct {
		Dirs []string `json:"dirs"`
	}
	if err := json.Unmarshal(data, &reg); err != nil {
		return nil, fmt.Errorf("scv: parse registry %s: %w", path, err)
	}
	return reg.Dirs, nil
}

// rescan refreshes the repo -> snapshot mapping across all roots
// (directory walks only) and drops cached graphs whose snapshot
// disappeared. Unreadable roots are skipped; on a registry read error
// the previous mapping is kept.
func (s *Store) rescan() {
	roots, err := s.roots()
	if err != nil {
		return
	}
	files := map[string]string{}
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue // root absent (fresh install) or unreadable: skip
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			vg := filepath.Join(root, e.Name(), snapshotName)
			if st, err := os.Stat(vg); err == nil && !st.IsDir() {
				files[e.Name()] = vg
			}
		}
	}
	s.mu.Lock()
	s.files = files
	for name := range s.graphs {
		if _, ok := files[name]; !ok {
			delete(s.graphs, name)
		}
	}
	s.mu.Unlock()
}

// graph returns the loaded graph for a repo, loading (and caching) on
// first use.
func (s *Store) graph(name string) (*vectra.Graph, error) {
	s.mu.Lock()
	path, known := s.files[name]
	cached, loaded := s.graphs[name]
	s.mu.Unlock()
	if loaded && known {
		return cached, nil
	}
	if !known {
		s.rescan()
		s.mu.Lock()
		path, known = s.files[name]
		s.mu.Unlock()
		if !known {
			return nil, fmt.Errorf("scv: unknown repo %q", name)
		}
	}
	g, err := vectra.LoadFile(path)
	if err != nil {
		return nil, fmt.Errorf("scv: load %s: %w", path, err)
	}
	s.mu.Lock()
	s.graphs[name] = g
	s.mu.Unlock()
	return g, nil
}

// Repos rescans every root and lists the available repositories with
// their snapshot paths and node/edge counts, sorted by repo name.
func (s *Store) Repos() ([]RepoInfo, error) {
	s.rescan()
	s.mu.Lock()
	names := make([]string, 0, len(s.files))
	files := make(map[string]string, len(s.files))
	for n, p := range s.files {
		names = append(names, n)
		files[n] = p
	}
	s.mu.Unlock()
	sort.Strings(names)
	out := make([]RepoInfo, 0, len(names))
	for _, n := range names {
		info := RepoInfo{Repo: n, File: files[n]}
		if g, err := s.graph(n); err == nil {
			st := g.Stats()
			info.Nodes, info.Edges = st.Nodes, st.Edges
		}
		out = append(out, info)
	}
	return out, nil
}

// Search finds nodes whose name property contains term (case-
// insensitive, through the snapshot's full-text index). An empty term
// is an error; a missing index means the snapshot predates FTS — rerun
// the analysis.
func (s *Store) Search(repo, term string, limit int) ([]Node, error) {
	if term == "" {
		return nil, errors.New("scv: symbol name must not be empty")
	}
	g, err := s.graph(repo)
	if err != nil {
		return nil, err
	}
	hits, ok := g.LookupByContains("name", term)
	if !ok {
		return nil, errors.New("scv: missing name index: rerun analysis")
	}
	hits = hits[:min(len(hits), clampLimit(limit))]
	out := make([]Node, 0, len(hits))
	for _, h := range hits {
		out = append(out, Node{Key: h.Key, Label: h.Label, Props: h.Props})
	}
	return out, nil
}

// Node returns the full node (key, label, props) for repo + key.
func (s *Store) Node(repo, key string) (Node, error) {
	g, err := s.graph(repo)
	if err != nil {
		return Node{}, err
	}
	n, ok := g.NodeByKey(key)
	if !ok {
		return Node{}, fmt.Errorf("scv: node %q not found in repo %q", key, repo)
	}
	return Node{Key: n.Key, Label: n.Label, Props: n.Props}, nil
}

// Cypher runs a Cypher-subset statement against one repo's snapshot and
// returns {"columns", "rows", "count", "total"}; limit <= 0 (or above
// the default cap) means the default row limit, and total always
// carries the untruncated row count.
func (s *Store) Cypher(repo, q string, limit int) (map[string]any, error) {
	g, err := s.graph(repo)
	if err != nil {
		return nil, err
	}
	res, err := g.Cypher(q)
	if err != nil {
		return nil, fmt.Errorf("scv: cypher: %w", err)
	}
	limit = clampLimit(limit)
	rows := res.Rows
	total := len(rows)
	if len(rows) > limit {
		rows = rows[:limit]
	}
	clean := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		m := make(map[string]any, len(r))
		for k, v := range r {
			m[k] = jsonable(v)
		}
		clean = append(clean, m)
	}
	return map[string]any{
		"columns": res.Columns, "rows": clean,
		"count": len(clean), "total": total,
	}, nil
}

// Impact is blast-radius analysis: every node transitively reachable
// from key, excluding the start node itself, as {"start", "direction",
// "nodes", "count", "total"}. Direction is "out" (default; what
// changing this node affects), "in" (what it depends on) or "both".
// labels optionally restricts traversal to those edge labels.
func (s *Store) Impact(repo, key, dir string, labels []string, limit int) (map[string]any, error) {
	g, err := s.graph(repo)
	if err != nil {
		return nil, err
	}
	if _, ok := g.NodeByKey(key); !ok {
		return nil, fmt.Errorf("scv: node %q not found in repo %q", key, repo)
	}
	switch dir {
	case "", "out", "in", "both":
	default:
		return nil, fmt.Errorf("scv: invalid direction %q (want out, in or both)", dir)
	}
	if dir == "" {
		dir = "out" // the reported default, not an empty string
	}

	keys := map[string]bool{}
	collect := func(d vectra.Direction) error {
		opts := []vectra.ReachOption{vectra.ReachWithDirection(d)}
		if len(labels) > 0 {
			opts = append(opts, vectra.ReachWithLabels(labels...))
		}
		reached, err := g.Reachable(key, opts...)
		if err != nil {
			return err
		}
		// Reachable includes the start node; the blast radius does not.
		for _, k := range reached {
			if k != key {
				keys[k] = true
			}
		}
		return nil
	}
	if dir == "out" || dir == "both" {
		if err := collect(vectra.DirOut); err != nil {
			return nil, err
		}
	}
	if dir == "in" || dir == "both" {
		if err := collect(vectra.DirIn); err != nil {
			return nil, err
		}
	}

	filtered := make([]string, 0, len(keys))
	for k := range keys {
		filtered = append(filtered, k)
	}
	sort.Strings(filtered) // deterministic output regardless of traversal order

	limit = clampLimit(limit)
	total := len(filtered)
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	nodes := make([]Node, 0, len(filtered))
	for _, k := range filtered {
		if n, ok := g.NodeByKey(k); ok {
			nodes = append(nodes, Node{Key: n.Key, Label: n.Label})
		}
	}
	return map[string]any{
		"start": key, "direction": dir, "nodes": nodes,
		"count": len(nodes), "total": total,
	}, nil
}

// Source returns the indexed source text of one node, read under root
// (the repository's live tree) and verified against the snapshot's
// sha256 of the file — a mismatch means the tree moved past the index
// and the analysis needs a rerun. The snapshot's own paths never select
// what gets read; root does.
func (s *Store) Source(repo, key, root string) (string, error) {
	g, err := s.graph(repo)
	if err != nil {
		return "", err
	}
	n, ok := g.NodeByKey(key)
	if !ok {
		return "", fmt.Errorf("scv: unknown symbol %q", key)
	}
	path, _ := n.Props["path"].(string)
	start, hasStart := n.Props["startByte"].(float64)
	end, hasEnd := n.Props["endByte"].(float64)
	file, ok := g.NodeByKey("file:" + path)
	if !ok || file.Label != "File" || !filepath.IsLocal(path) || !hasStart || !hasEnd {
		return "", fmt.Errorf("scv: no native source range for %q", key)
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	data, err := dir.ReadFile(path)
	if err != nil {
		return "", err
	}
	if file.Props["sha256"] != fmt.Sprintf("%x", sha256.Sum256(data)) {
		return "", fmt.Errorf("scv: %s differs from the indexed revision; rerun analysis", path)
	}
	if start < 0 || start >= end || end > float64(len(data)) || float64(int(start)) != start || float64(int(end)) != end {
		return "", fmt.Errorf("scv: invalid source range for %q", key)
	}
	return string(data[int(start):int(end)]), nil
}

// Refresh re-reads the registry and rescans every root for new or
// removed structure.vg files (after a new run). Unreadable roots are
// skipped; a corrupt registry keeps the previous snapshot set.
func (s *Store) Refresh() {
	s.rescan()
}

// clampLimit mirrors SCV's query tier: limit <= 0 or above the default
// cap falls back to the default cap.
func clampLimit(limit int) int {
	if limit <= 0 || limit > defaultRowLimit {
		return defaultRowLimit
	}
	return limit
}

// jsonable converts vectra Node/Edge cells into plain values so callers
// see stable shapes from Cypher rows.
func jsonable(v any) any {
	switch t := v.(type) {
	case vectra.Node:
		return Node{Key: t.Key, Label: t.Label, Props: t.Props}
	case vectra.Edge:
		return map[string]any{
			"src": t.Src, "dst": t.Dst, "label": t.Label, "props": t.Props,
		}
	default:
		return v
	}
}
