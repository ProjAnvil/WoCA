// memory/inmemory.go is the process-lifetime memory engine: facts and
// episodes in RAM with keyword-scored recall; the default when no host
// wires persistence.

package memory

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// InMemory is the process-lifetime Engine: facts and episodes kept in
// memory, keyword-scored recall, no persistence, no consolidation. It is
// the engine's default memory (a host that wires no engine still gets a
// working memory subsystem for the process's lifetime) and the reference
// implementation of the Engine interface for embedders.
//
// Layer vocabulary: "episode" (RecordEvent) and "fact" (Remember).
type InMemory struct {
	mu       sync.Mutex
	next     int
	facts    []inMemItem
	episodes []inMemItem
}

type inMemItem struct {
	workspace string
	seq       int64 // insertion order: the UpdatedAt tie-break (second granularity)
	Hit
}

// NewInMemory returns an empty in-memory engine.
func NewInMemory() *InMemory { return &InMemory{} }

// Remember stores a semantic fact. An exact duplicate of the content
// in the same workspace is dropped — the minimal attention gate.
func (m *InMemory) Remember(_ context.Context, workspace, content string, tags []string, source string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range m.facts {
		if it.workspace == workspace && it.Hit.Content == content {
			return "", nil // gate drop
		}
	}
	m.next++
	id := fmt.Sprintf("inmem-%d", m.next)
	m.facts = append(m.facts, inMemItem{workspace: workspace, seq: int64(m.next), Hit: Hit{
		ID: id, Layer: "fact", Type: "fact",
		Content: content, Source: source, Tags: tags,
		UpdatedAt: float64(time.Now().Unix()),
	}})
	return id, nil
}

// RecordEvent stores one episodic event.
func (m *InMemory) RecordEvent(_ context.Context, workspace, agentName, action, observation, outcome string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	id := fmt.Sprintf("inmem-%d", m.next)
	content := strings.TrimSpace(strings.Join([]string{agentName, action, observation, outcome}, " | "))
	m.episodes = append(m.episodes, inMemItem{workspace: workspace, seq: int64(m.next), Hit: Hit{
		ID: id, Layer: "episode", Type: "episode",
		Content: content, Source: agentName,
		UpdatedAt: float64(time.Now().Unix()),
	}})
	return nil
}

// Recall keyword-scores facts and episodes against the query (term overlap,
// substring aware) and returns the top-K newest-first.
func (m *InMemory) Recall(_ context.Context, query, workspace string, topK int) ([]Hit, error) {
	if topK <= 0 {
		topK = 5
	}
	terms := tokenize(query)
	m.mu.Lock()
	defer m.mu.Unlock()
	type scored struct {
		hit   Hit
		seq   int64
		score int
	}
	var out []scored
	for _, group := range [][]inMemItem{m.facts, m.episodes} {
		for _, it := range group {
			if it.workspace != workspace {
				continue
			}
			s := 0
			for _, t := range terms {
				if strings.Contains(strings.ToLower(it.Hit.Content), t) {
					s++
				}
			}
			if s > 0 {
				out = append(out, scored{hit: it.Hit, seq: it.seq, score: s})
			}
		}
	}
	// Stable insertion sort is plenty at these sizes: score desc, then
	// newest first.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0; j-- {
			a, b := out[j-1], out[j]
			if b.score > a.score || (b.score == a.score && b.seq > a.seq) {
				out[j-1], out[j] = out[j], out[j-1]
			} else {
				break
			}
		}
	}
	if len(out) > topK {
		out = out[:topK]
	}
	hits := make([]Hit, len(out))
	for i, s := range out {
		s.hit.Score = float64(s.score)
		hits[i] = s.hit
	}
	return hits, nil
}

// SearchCode is unsupported: the in-memory engine keeps no code index.
func (m *InMemory) SearchCode(_ context.Context, _, _ string, _ int) ([]Hit, error) {
	return nil, nil
}

// List returns memories newest-first, filtered by layer when non-empty.
func (m *InMemory) List(_ context.Context, workspace, layer string, limit, offset int) ([]Hit, error) {
	if limit <= 0 {
		limit = 20
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	type listed struct {
		hit Hit
		seq int64
	}
	var all []listed
	for _, group := range [][]inMemItem{m.facts, m.episodes} {
		for _, it := range group {
			if it.workspace != workspace {
				continue
			}
			if layer != "" && it.Hit.Layer != layer {
				continue
			}
			all = append(all, listed{it.Hit, it.seq})
		}
	}
	// Newest first (insertion order — the seq tie-break beats second-
	// granularity timestamps).
	for i := 1; i < len(all); i++ {
		for j := i; j > 0 && all[j].seq > all[j-1].seq; j-- {
			all[j], all[j-1] = all[j-1], all[j]
		}
	}
	if offset >= len(all) {
		return nil, nil
	}
	all = all[offset:]
	if len(all) > limit {
		all = all[:limit]
	}
	hits := make([]Hit, len(all))
	for i, l := range all {
		hits[i] = l.hit
	}
	return hits, nil
}

// Forget deletes one memory by id (either layer).
func (m *InMemory) Forget(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, it := range m.facts {
		if it.Hit.ID == id {
			m.facts = append(m.facts[:i], m.facts[i+1:]...)
			return nil
		}
	}
	for i, it := range m.episodes {
		if it.Hit.ID == id {
			m.episodes = append(m.episodes[:i], m.episodes[i+1:]...)
			return nil
		}
	}
	return nil
}

// Stats counts memories per layer for one workspace.
func (m *InMemory) Stats(_ context.Context, workspace string) (*Stats, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := &Stats{Layers: map[string]int{}}
	for _, group := range [][]inMemItem{m.facts, m.episodes} {
		for _, it := range group {
			if it.workspace != workspace {
				continue
			}
			st.Total++
			st.Layers[it.Hit.Layer]++
		}
	}
	return st, nil
}

// IndexCode is unsupported: the in-memory engine keeps no code index.
func (m *InMemory) IndexCode(_ context.Context, _, _ string, _ bool) (string, error) {
	return "the in-memory engine does not index code", nil
}

// Consolidate is a no-op (nothing outlives the process).
func (m *InMemory) Consolidate(_ context.Context, _ string, _ float64) (string, error) {
	return "nothing to consolidate (process-lifetime memory)", nil
}

// Description names the engine for /memory stats output.
func (m *InMemory) Description() string { return "in-memory (process lifetime)" }

// Close releases nothing (there is nothing to release).
func (m *InMemory) Close() error { return nil }

// tokenize lowercases and splits a query into match terms.
func tokenize(query string) []string {
	fields := strings.Fields(strings.ToLower(query))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if len(f) > 1 {
			out = append(out, f)
		}
	}
	return out
}
