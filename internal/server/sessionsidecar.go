// sessionsidecar.go persists the session store's two sidecars next to the
// transcripts: the goal sidecar (the /goal chip restored across restarts)
// and the todos sidecar (the live todo list). Both write atomically
// (stage + rename) through the shared helpers in internal/session.

package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/session"
)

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
