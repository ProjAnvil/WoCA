// index.go is the session index's shared format: Meta records in
// index.json (web and TUI both read and write it), display-name and title
// derivation, and the per-session todos sidecar files.

package session

// Index persistence: the sidecar metadata index that groups sessions by
// workspace. The serve/web session store and the TUI sidebar share these
// helpers so both frontends read and write one index format (index.json next
// to the transcript blobs) instead of drifting into two.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/compact"
)

// Meta is the persisted workspace metadata for one session (one index.json
// entry). The field set is shared with the server's session registry; keep
// the JSON tags stable — old indexes stay readable without migration.
type Meta struct {
	ID            string `json:"id"`
	Workspace     string `json:"workspace"`      // absolute workdir path
	WorkspaceName string `json:"workspace_name"` // display name (dir basename)
	// WorkspaceID is the sandbox workspace identity (EE sandbox plane): the
	// executor-proxy binding allocated at session creation, or backfilled at
	// enqueue for sessions that predate the binding. Runs inherit it into
	// runs.workspace_id — the execution-side channel. Absent in pre-binding
	// index.json files; it self-heals on the next binding event, so old
	// indexes stay readable without migration.
	WorkspaceID  string `json:"workspace_id,omitempty"`
	UpdatedAt    string `json:"updated_at"`
	Title        string `json:"title,omitempty"`
	MessageCount int    `json:"message_count,omitempty"` // absent in old indexes shows 0; self-heals on next save
	// Origin marks programmatically created sessions: "a2a" for side-agent
	// delegations, empty for user-created ones. Absent in old indexes =
	// user-created; the TUI sidebar badge and the web drawer read it.
	Origin string `json:"origin,omitempty"`
	// A2AContext pins a side session to its delegation context (the A2A
	// contextId): consecutive delegations in one context reuse the session.
	A2AContext string `json:"a2a_context,omitempty"`
}

// idSeq numbers session ids within one process.
var idSeq atomic.Int64

// NewID returns a unique, restart-safe session identifier (the same scheme
// the serve path mints).
func NewID() string {
	return fmt.Sprintf("sess-%x-%d", time.Now().UnixNano(), idSeq.Add(1))
}

// IndexFile is the metadata index's file name inside the store directory.
func IndexFile(dir string) string { return filepath.Join(dir, "index.json") }

// ReadIndex reads the sidecar metadata index (empty map when absent or
// unreadable — a corrupt index degrades to an empty listing, never an error
// surface; startup reconcile rebuilds entries from transcripts).
func ReadIndex(dir string) map[string]Meta {
	out := map[string]Meta{}
	if dir == "" {
		return out
	}
	b, err := os.ReadFile(IndexFile(dir))
	if err != nil {
		return out
	}
	var list []Meta
	if err := json.Unmarshal(b, &list); err != nil {
		return out
	}
	for _, m := range list {
		out[m.ID] = m
	}
	return out
}

// WriteIndexFile rewrites index.json atomically (tmp + rename), sorted by
// session id so consecutive writes stay diff-friendly. The directory is
// created on demand (an index-only store materializes without a transcript).
func WriteIndexFile(dir string, index map[string]Meta) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	list := make([]Meta, 0, len(index))
	for _, m := range index {
		list = append(list, m)
	}
	slices.SortFunc(list, func(a, b Meta) int { return cmp.Compare(a.ID, b.ID) })
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := IndexFile(dir) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, IndexFile(dir))
}

// UpsertIndexEntry folds one entry into the on-disk index: an existing record
// for the same id fills any field the incoming entry leaves empty, so a
// partial update (e.g. a transcript refresh that only knows counts and
// timestamps) never blanks the recorded workspace or title.
func UpsertIndexEntry(dir string, meta Meta) error {
	if dir == "" || meta.ID == "" {
		return nil
	}
	index := ReadIndex(dir)
	if old, ok := index[meta.ID]; ok {
		if meta.Workspace == "" {
			meta.Workspace = old.Workspace
			meta.WorkspaceName = old.WorkspaceName
		}
		if meta.WorkspaceID == "" {
			meta.WorkspaceID = old.WorkspaceID
		}
		if meta.Title == "" {
			meta.Title = old.Title
		}
		if meta.Origin == "" {
			meta.Origin = old.Origin
		}
		if meta.A2AContext == "" {
			meta.A2AContext = old.A2AContext
		}
	}
	index[meta.ID] = meta
	return WriteIndexFile(dir, index)
}

// DisplayName derives a human-friendly workspace label from a path (the dir
// basename; empty paths read as the uncategorized bucket).
func DisplayName(workspace string) string {
	ws := strings.TrimSpace(workspace)
	if ws == "" {
		return "Uncategorized workspace"
	}
	name := filepath.Base(ws)
	if name == "." || name == string(filepath.Separator) || name == "" {
		return ws
	}
	return name
}

// Title derives a session's display title from its transcript: the first
// human message, truncated. An empty transcript titles as a new session.
func Title(msgs []messages.Message) string {
	for _, m := range msgs {
		if m.Role == messages.RoleHuman && strings.TrimSpace(m.Content) != "" {
			return TruncateRunes(m.Content, 40)
		}
	}
	return "New session"
}

// TitleAfterSave is the title a save records: the session's title, or empty —
// which keeps the title the session already has — once a compaction
// summarized the first prompt away.
func TitleAfterSave(msgs []messages.Message) string {
	if slices.ContainsFunc(msgs, compact.IsSummary) {
		return ""
	}
	return Title(msgs)
}

// TruncateRunes truncates s to at most n runes, appending an ellipsis when it
// cut anything.
func TruncateRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// TodosPath is the per-session todo sidecar, next to the transcript.
func TodosPath(dir, id string) string { return filepath.Join(dir, id+".todos.json") }

// todoSidecar is the todos sidecar's on-disk shape: the session's list plus
// its last-write time, so a restart can restore both (an empty items array is
// a cleared list, distinct from an absent file).
type todoSidecar struct {
	UpdatedAt time.Time `json:"updated_at"`
	Items     []Todo    `json:"items"`
}

// StageTodos writes the todo sidecar to a uniquely named temp file in the
// target directory (same filesystem, so the publish rename stays atomic) and
// returns its path. Callers that never publish must remove the staged file.
func StageTodos(dir, id string, items []Todo, updatedAt time.Time) (string, error) {
	if dir == "" {
		return "", nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(todoSidecar{UpdatedAt: updatedAt, Items: items}, "", "  ")
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, id+".todos.json.*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	_ = os.Chmod(tmpName, 0o644)
	return tmpName, nil
}

// WriteTodos persists the todo sidecar atomically (stage + publish rename).
func WriteTodos(dir, id string, items []Todo, updatedAt time.Time) error {
	staged, err := StageTodos(dir, id, items, updatedAt)
	if err != nil || staged == "" {
		return err
	}
	if err := os.Rename(staged, TodosPath(dir, id)); err != nil {
		_ = os.Remove(staged)
		return err
	}
	return nil
}

// ReadTodos reads the persisted todo sidecar. ok=false means no readable
// sidecar (absent or corrupt): the live store stays authoritative then.
func ReadTodos(dir, id string) (items []Todo, updatedAt time.Time, ok bool) {
	if dir == "" {
		return nil, time.Time{}, false
	}
	b, err := os.ReadFile(TodosPath(dir, id))
	if err != nil {
		return nil, time.Time{}, false
	}
	var sc todoSidecar
	if err := json.Unmarshal(b, &sc); err != nil {
		return nil, time.Time{}, false
	}
	if sc.Items == nil {
		sc.Items = []Todo{} // a cleared list reads as [], never null
	}
	return sc.Items, sc.UpdatedAt, true
}
