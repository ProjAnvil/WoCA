package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/projanvil/woca/internal/wocadb"
)

// DBJournal persists settled workflow instances in the wocadb
// workflow_journal table (the settings database's own handle): a resumed
// or amended run replays settled tasks and commands at zero cost. A nil
// *DBJournal behaves as no journal.
type DBJournal struct {
	db *wocadb.DB
}

// NewDBJournal returns a journal over the wocadb handle (nil db yields a
// nil journal — no persistence, runs still work).
func NewDBJournal(db *wocadb.DB) *DBJournal {
	if db == nil {
		return nil
	}
	return &DBJournal{db: db}
}

// LookupTask returns a settled task by key.
func (j *DBJournal) LookupTask(ctx context.Context, key string) (TaskResult, bool) {
	if j == nil {
		return TaskResult{}, false
	}
	return lookup[TaskResult](ctx, j.db, key, "task")
}

// RecordTask settles a task.
func (j *DBJournal) RecordTask(ctx context.Context, key string, res TaskResult) error {
	if j == nil {
		return nil
	}
	return record(ctx, j.db, key, "task", res)
}

// LookupCommand returns a settled command by key.
func (j *DBJournal) LookupCommand(ctx context.Context, key string) (CommandResult, bool) {
	if j == nil {
		return CommandResult{}, false
	}
	return lookup[CommandResult](ctx, j.db, key, "command")
}

// RecordCommand settles a command.
func (j *DBJournal) RecordCommand(ctx context.Context, key string, res CommandResult) error {
	if j == nil {
		return nil
	}
	return record(ctx, j.db, key, "command", res)
}

func lookup[T any](ctx context.Context, db *wocadb.DB, key, kind string) (T, bool) {
	var zero T
	var raw string
	err := db.QueryRowContext(ctx,
		`SELECT value FROM workflow_journal WHERE key = ? AND kind = ?`, key, kind).Scan(&raw)
	if err != nil {
		return zero, false
	}
	var v T
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return zero, false
	}
	return v, true
}

func record[T any](ctx context.Context, db *wocadb.DB, key, kind string, v T) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx,
		`INSERT INTO workflow_journal (key, kind, value, created_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, created_at = excluded.created_at`,
		key, kind, string(raw), time.Now().Unix())
	if err != nil {
		return fmt.Errorf("workflow journal write: %w", err)
	}
	return nil
}

var (
	_ Journal = (*DBJournal)(nil)
	_ Journal = (*MemJournal)(nil)
)
