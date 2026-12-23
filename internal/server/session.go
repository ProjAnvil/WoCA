package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/platform/blobstore"
	"github.com/projanvil/woca/internal/session"
)

// sessionStore persists agent transcripts to JSONL files (one per session),
// with an in-memory cache. Workspace metadata (which project a session
// belongs to) lives in a sidecar index.json so the transcript format stays a
// plain message-per-line stream; the in-memory index is the single source of
// truth for listings (legacy transcripts are folded in at startup). When dir
// is empty, persistence is disabled and sessions live only in memory.
type sessionStore struct {
	dir string
	// defaultWorkspace labels sessions created before the workspace index
	// existed (legacy transcripts without metadata).
	defaultWorkspace string
	// testAfterSave, when set, fires at the end of every successful save
	// (after recordMeta) — a test hook for release-timing assertions; it
	// must not call back into the store.
	testAfterSave func(id string)
	// blobs stores transcript bodies (Phase 2 T5). Nil when persistence is
	// disabled (dir == "") or the root could not be created (blobsErr then
	// carries the construction error).
	blobs    blobstore.Store
	blobsErr error
	// log receives debug-level persistence-failure reports (delete is
	// best-effort by contract); defaults to a no-op logger until the
	// owning Server wires its own in.
	log zerolog.Logger

	// mu guards mem, tombstones and index ONLY — no file I/O under it. One
	// deliberate exception: saveTodos publishes its final rename under mu so
	// the tombstone check and the rename are atomic with delete() setting
	// the tombstone (a rename is metadata, not buffered I/O; see saveTodos).
	mu         sync.Mutex
	mem        map[string][]messages.Message
	tombstones map[string]bool
	index      map[string]sessionMeta // single source of truth; loadIndex + reconciliation at startup

	// writeMu serializes index.json write+rename so concurrent recorders
	// never interleave the tmp file.
	writeMu sync.Mutex
}

func newSessionStore(dir string) *sessionStore {
	s := &sessionStore{
		dir:        dir,
		mem:        map[string][]messages.Message{},
		tombstones: map[string]bool{},
		index:      map[string]sessionMeta{},
		log:        zerolog.Nop(),
	}
	if dir != "" {
		// Transcripts live behind the blobstore seam (Phase 2 T5): the
		// local directory store keeps the on-disk layout byte-identical,
		// so existing JSONL files need no migration; an S3-backed store is
		// a drop-in replacement for multi-instance deployments.
		blobs, err := blobstore.NewLocal(dir)
		if err != nil {
			// The transcript root cannot be created: keep dir set so every
			// persistence attempt reports the failure (a broken root is an
			// error, not a silent fallback to memory-only).
			s.blobsErr = err
		} else {
			s.blobs = blobs
		}
		s.index = s.loadIndex()
		s.reconcileOnStartup()
	}
	return s
}

// reconcileOnStartup folds transcripts that have no index entry (legacy
// files, or files written before the in-memory index existed) into the
// index once, so list() never has to touch .jsonl files at request time.
// It also prunes zombie entries — index records whose transcript file no
// longer exists (a crash between the transcript delete and the index
// flush leaves them behind; listing them would show sessions that load as
// nil).
func (s *sessionStore) reconcileOnStartup() {
	if s.blobs == nil {
		return
	}
	// Startup reconcile is not tied to any request: background context.
	keys, err := s.blobs.List(context.Background(), "")
	if err != nil {
		return
	}
	changed := false
	for _, key := range keys {
		if !strings.HasSuffix(key, ".jsonl") || strings.ContainsAny(key, `/\`) {
			continue
		}
		id := strings.TrimSuffix(key, ".jsonl")
		if _, ok := s.index[id]; ok {
			continue
		}
		msgs, err := session.LoadBlob(context.Background(), s.blobs, key)
		if err != nil {
			continue
		}
		updatedAt := ""
		s.index[id] = sessionMeta{
			ID:           id,
			UpdatedAt:    updatedAt,
			Title:        sessionTitle(msgs),
			MessageCount: len(msgs),
		}
		changed = true
	}
	// Prune zombie entries: sessions in the index with no corresponding
	// .jsonl blob (filtered before the index is written back).
	if s.blobs != nil {
		for id := range s.index {
			if _, err := s.blobs.Get(context.Background(), s.key(id)); err != nil {
				delete(s.index, id)
				changed = true
			}
		}
	}
	if changed {
		s.flushIndex()
	}
}

// key is the blobstore key of a session transcript (identical filename to
// the legacy layout).
func (s *sessionStore) key(id string) string {
	return id + ".jsonl"
}

func (s *sessionStore) indexPath() string {
	return filepath.Join(s.dir, "index.json")
}

// load returns a session transcript from memory or disk (nil if absent).
func (s *sessionStore) load(ctx context.Context, id string) []messages.Message {
	s.mu.Lock()
	if msgs, ok := s.mem[id]; ok {
		s.mu.Unlock()
		return msgs
	}
	s.mu.Unlock()
	if s.dir == "" {
		return nil
	}
	msgs, err := session.LoadBlob(ctx, s.blobs, s.key(id)) // blob read outside the lock
	if err != nil {
		return nil
	}
	s.mu.Lock()
	s.mem[id] = msgs
	s.mu.Unlock()
	return msgs
}

// save persists a session transcript to memory and (if enabled) disk. When
// workspace is non-empty it is recorded in the metadata index for grouping.
// Saves for deleted sessions are dropped (see tombstones).
func (s *sessionStore) save(ctx context.Context, id string, msgs []messages.Message, workspace string) error {
	s.mu.Lock()
	if s.tombstones[id] {
		s.mu.Unlock()
		return nil
	}
	s.mem[id] = msgs
	s.mu.Unlock()
	if s.dir == "" {
		return nil
	}
	if s.blobs == nil {
		return s.blobsErr
	}
	if err := session.SaveBlob(ctx, s.blobs, s.key(id), msgs); err != nil {
		return err
	}
	if workspace != "" {
		s.recordMeta(sessionMeta{
			ID:            id,
			Workspace:     workspace,
			WorkspaceName: workspaceDisplayName(workspace),
			UpdatedAt:     time.Now().Format(time.RFC3339),
			Title:         titleAfterSave(msgs),
			MessageCount:  len(msgs),
		})
	}
	if s.testAfterSave != nil {
		s.testAfterSave(id)
	}
	return nil
}

// sessionMeta is the persisted workspace metadata for one session — the
// shared index entry shape (internal/session.Meta): the serve registry and
// the TUI sidebar read and write the same index.json through it.
type sessionMeta = session.Meta

// findByA2AContext returns the session id pinned to a delegation context
// ("" when none).
func (s *sessionStore) findByA2AContext(contextID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.index {
		if m.A2AContext == contextID {
			return m.ID
		}
	}
	return ""
}

// workspaces lists the distinct workspace paths recorded in the index (the
// discovery universe for the A2A registry).
func (s *sessionStore) workspaces() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, m := range s.index {
		if m.Workspace != "" && !seen[m.Workspace] && !s.tombstones[m.ID] {
			seen[m.Workspace] = true
			out = append(out, m.Workspace)
		}
	}
	return out
}

// loadIndex reads the sidecar metadata index (empty map when absent).
func (s *sessionStore) loadIndex() map[string]sessionMeta {
	return session.ReadIndex(s.dir)
}

// recordMeta upserts one index entry in memory, then persists the index via
// the serial writer. The map mutation happens under mu (no I/O); marshal and
// write+rename happen under writeMu only.
func (s *sessionStore) recordMeta(meta sessionMeta) {
	s.mu.Lock()
	if old, ok := s.index[meta.ID]; ok {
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
	}
	s.index[meta.ID] = meta
	s.mu.Unlock()
	s.flushIndex()
}

// workspaceIDOf resolves a session's sandbox workspace identity ("" when the
// session is unknown or unbound).
func (s *sessionStore) workspaceIDOf(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.index[id].WorkspaceID
}

// setWorkspaceID records the sandbox workspace identity on a session,
// preserving every other recorded field (an enqueue-time backfill for
// sessions that predate the binding, or the write-back of a fresh
// allocation). Unknown sessions get a minimal entry so the binding survives
// the next restart.
func (s *sessionStore) setWorkspaceID(id, workspaceID string) {
	if id == "" || workspaceID == "" {
		return
	}
	s.mu.Lock()
	meta, ok := s.index[id]
	changed := !ok || meta.WorkspaceID != workspaceID
	meta.ID = id
	meta.WorkspaceID = workspaceID
	if meta.UpdatedAt == "" {
		meta.UpdatedAt = time.Now().Format(time.RFC3339)
	}
	s.index[id] = meta
	s.mu.Unlock()
	if changed {
		s.flushIndex()
	}
}

// flushIndex snapshots the index and rewrites index.json atomically. The
// writeMu serialization prevents tmp-file interleave between recorders.
func (s *sessionStore) flushIndex() {
	if s.dir == "" {
		return
	}
	s.mu.Lock()
	snapshot := make(map[string]sessionMeta, len(s.index))
	maps.Copy(snapshot, s.index)
	s.mu.Unlock()
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.writeIndex(snapshot)
}

// delete removes a session: the in-memory transcript, the .jsonl file, the
// goal and todo sidecars and the index entry. The tombstone keeps a run
// still in flight from resurrecting the transcript via its completion save
// — and lets the wake driver refuse to start a run for the session (D2).
func (s *sessionStore) delete(ctx context.Context, id string) {
	s.mu.Lock()
	delete(s.mem, id)
	delete(s.index, id)
	s.tombstones[id] = true
	s.mu.Unlock()
	if s.dir == "" {
		return
	}
	// Best-effort cleanup by contract (deleting an unknown id still
	// succeeds), but failures must not vanish silently. Not-found is the
	// success path for unknown ids, not a failure.
	if err := s.blobs.Delete(ctx, s.key(id)); err != nil && !errors.Is(err, blobstore.ErrNotFound) {
		s.log.Debug().Err(err).Str("session", id).Msg("transcript blob delete failed")
	}
	if err := os.Remove(s.goalPath(id)); err != nil && !os.IsNotExist(err) {
		s.log.Debug().Err(err).Str("session", id).Msg("goal sidecar remove failed")
	}
	if err := os.Remove(s.todosPath(id)); err != nil && !os.IsNotExist(err) {
		s.log.Debug().Err(err).Str("session", id).Msg("todo sidecar remove failed")
	}
	s.flushIndex()
}

// exists reports whether a session with this id is recorded. The index is
// the single source of truth (startup reconcile folds legacy transcripts and
// prunes zombies), so this is authoritative for "a run could target it".
func (s *sessionStore) exists(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.index[id]
	return ok && !s.tombstones[id]
}

// isDeleted reports whether the session was deleted in this process
// (tombstone): the wake driver consults it so a deleted session is never
// woken, even by a completion racing the release (D2).
func (s *sessionStore) isDeleted(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tombstones[id]
}

// writeIndex rewrites index.json atomically. Callers must hold s.writeMu;
// the argument is a snapshot.
func (s *sessionStore) writeIndex(index map[string]sessionMeta) {
	_ = session.WriteIndexFile(s.dir, index)
}

// workspaceDisplayName derives a human-friendly workspace label from a path.
func workspaceDisplayName(workspace string) string {
	return session.DisplayName(workspace)
}

// sessionSummary is a lightweight description for listing.
type sessionSummary struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	UpdatedAt     string `json:"updated_at"`
	MessageCount  int    `json:"message_count"`
	Workspace     string `json:"workspace"`
	WorkspaceName string `json:"workspace_name"`
	// Origin marks programmatically created sessions ("a2a" for side-agent
	// delegations; empty = user-created). The drawer badge reads it.
	Origin string `json:"origin,omitempty"`
	// RunStatus is the durable run state ("running" | "awaiting"; empty =
	// idle) and RunID the run behind it — set from the session_state store.
	RunStatus string `json:"run_status,omitempty"`
	RunID     string `json:"run_id,omitempty"`
}

// goalPath is the per-session goal sidecar (goal-mode persistence): the
// objective, state-machine status, budgets, and per-cycle progress live next
// to the transcript so a server restart can restore the goal.
func (s *sessionStore) goalPath(id string) string {
	return filepath.Join(s.dir, id+".goal.json")
}

// saveGoal persists the goal sidecar atomically (nil deletes it).
func (s *sessionStore) saveGoal(id string, g *agent.Goal) {
	if s.dir == "" {
		return
	}
	if g == nil {
		_ = os.Remove(s.goalPath(id))
		return
	}
	b, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return
	}
	tmp := s.goalPath(id) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, s.goalPath(id))
}

// loadGoal reads the persisted goal sidecar (nil when absent).
func (s *sessionStore) loadGoal(id string) *agent.Goal {
	if s.dir == "" {
		return nil
	}
	b, err := os.ReadFile(s.goalPath(id))
	if err != nil {
		return nil
	}
	var g agent.Goal
	if err := json.Unmarshal(b, &g); err != nil {
		return nil
	}
	return &g
}

// todosPath is the per-session todo sidecar (PM §4.5), next to the transcript
// like the goal sidecar.
func (s *sessionStore) todosPath(id string) string {
	return session.TodosPath(s.dir, id)
}

// saveTodos persists the todo sidecar atomically. Write failures are
// warned, never silent — unlike saveGoal's swallow, a lost todo sidecar is
// a user-visible regression the operator should see. A tombstoned session
// is not published: the check and the rename share the mutex delete() sets
// the tombstone under, so a save racing the delete can never resurrect the
// sidecar the delete just removed.
func (s *sessionStore) saveTodos(id string, items []tools.Todo, updatedAt time.Time) {
	if s.dir == "" {
		return
	}
	// The staged temp file (same filesystem, so the rename stays atomic) is
	// written outside the lock; only the publish pairs with delete()'s
	// tombstone below.
	staged, err := stageTodos(s.dir, id, items, updatedAt)
	if err != nil {
		s.log.Warn().Err(err).Str("session", id).Msg("todo sidecar write failed")
		return
	}
	// Publish under mu, paired with delete()'s tombstone set: either the
	// rename lands first and the delete's removal takes the fresh file, or
	// the tombstone is visible here and the rename is skipped. The rename
	// is local-FS metadata, not buffered I/O — the one deliberate exception
	// to "no file I/O under mu" (see the field comment).
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tombstones[id] {
		_ = os.Remove(staged)
		return
	}
	if err := os.Rename(staged, s.todosPath(id)); err != nil {
		_ = os.Remove(staged)
		s.log.Warn().Err(err).Str("session", id).Msg("todo sidecar rename failed")
	}
}

// stageTodos writes the todo sidecar to a uniquely named temp file in the
// target dir and returns its path (the caller publishes it with a rename).
func stageTodos(dir, id string, items []tools.Todo, updatedAt time.Time) (string, error) {
	plain := make([]session.Todo, 0, len(items))
	for _, t := range items {
		plain = append(plain, session.Todo{Content: t.Content, Status: t.Status, ActiveForm: t.ActiveForm})
	}
	return session.StageTodos(dir, id, plain, updatedAt)
}

// loadTodos reads the persisted todo sidecar. ok=false means no readable
// sidecar (absent or corrupt): the live store stays authoritative then.
func (s *sessionStore) loadTodos(id string) (items []tools.Todo, updatedAt time.Time, ok bool) {
	st, updatedAt, ok := session.ReadTodos(s.dir, id)
	if !ok {
		return nil, time.Time{}, false
	}
	out := make([]tools.Todo, 0, len(st))
	for _, t := range st {
		out = append(out, tools.Todo{Content: t.Content, Status: t.Status, ActiveForm: t.ActiveForm})
	}
	return out, updatedAt, true
}

// list returns sessions from the in-memory index, newest first — zero JSONL
// reads. Legacy sessions enter the index via startup reconcile.
func (s *sessionStore) list() ([]sessionSummary, error) {
	s.mu.Lock()
	metas := make([]sessionMeta, 0, len(s.index))
	for _, m := range s.index {
		metas = append(metas, m)
	}
	s.mu.Unlock()
	out := make([]sessionSummary, 0, len(metas))
	for _, m := range metas {
		workspace, workspaceName := s.workspaceOfMeta(m)
		title := m.Title
		if title == "" {
			title = "New session"
		}
		out = append(out, sessionSummary{
			ID:            m.ID,
			Title:         title,
			UpdatedAt:     m.UpdatedAt,
			MessageCount:  m.MessageCount,
			Workspace:     workspace,
			WorkspaceName: workspaceName,
			Origin:        m.Origin,
		})
	}
	slices.SortFunc(out, func(a, b sessionSummary) int { return cmp.Compare(b.UpdatedAt, a.UpdatedAt) })
	return out, nil
}

// workspaceOfMeta resolves a session's workspace from its index entry,
// falling back to the store default for legacy sessions.
func (s *sessionStore) workspaceOfMeta(m sessionMeta) (string, string) {
	if m.Workspace != "" {
		return m.Workspace, m.WorkspaceName
	}
	if s.defaultWorkspace != "" {
		return s.defaultWorkspace, workspaceDisplayName(s.defaultWorkspace)
	}
	return "", "Uncategorized workspace"
}

// workspaceOf resolves one session's absolute workspace path ("" when
// unknown). The context-breakdown endpoint uses it to rebuild the per-run
// workspace context the agent's prompt assembly keys off.
func (s *sessionStore) workspaceOf(id string) string {
	s.mu.Lock()
	meta, ok := s.index[id]
	s.mu.Unlock()
	if ok && meta.Workspace != "" {
		return meta.Workspace
	}
	return s.defaultWorkspace
}

func sessionTitle(msgs []messages.Message) string {
	return session.Title(msgs)
}

// titleAfterSave is the title a save records: the session's title, or empty
// — which keeps the title the session already has (recordMeta) — once a
// compaction summarized the first prompt away.
func titleAfterSave(msgs []messages.Message) string {
	return session.TitleAfterSave(msgs)
}

func truncateRunes(s string, n int) string {
	return session.TruncateRunes(s, n)
}
