package scheduled

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/projanvil/woca/internal/wocadb"
)

// WocadbBackend adapts the wocadb scheduled_tasks table to the Backend seam.
// Both deployment forms use it: personal stores tasks in the local
// ~/.woca/woca.db sqlite file; EE stores them in the shared postgres
// settings database, where tenant rows are visible to the owning tenant and
// the gateway firing loop claims due rows operator-style.
type WocadbBackend struct {
	db *wocadb.DB
}

// NewWocadbBackend returns a Backend over an open wocadb handle.
func NewWocadbBackend(db *wocadb.DB) *WocadbBackend { return &WocadbBackend{db: db} }

func toRow(t Task) wocadb.ScheduledTask {
	return wocadb.ScheduledTask{
		ID: t.ID, SessionID: t.SessionID, Name: t.Name, Prompt: t.Prompt, Spec: t.Spec,
		DueAt: t.DueAt.UnixMilli(), NextFireAt: t.NextFireAt.UnixMilli(),
		LastFiredAt: t.LastFiredAt.UnixMilli(), Enabled: t.Enabled, CreatedAt: t.CreatedAt.UnixMilli(),
	}
}

func fromRow(r wocadb.ScheduledTask) Task {
	return Task{
		ID: r.ID, SessionID: r.SessionID, Name: r.Name, Prompt: r.Prompt, Spec: r.Spec,
		DueAt: time.UnixMilli(r.DueAt), NextFireAt: time.UnixMilli(r.NextFireAt),
		LastFiredAt: time.UnixMilli(r.LastFiredAt), Enabled: r.Enabled,
		CreatedAt: time.UnixMilli(r.CreatedAt),
	}
}

// Create inserts a task row.
func (b *WocadbBackend) Create(ctx context.Context, t Task) error {
	return b.db.CreateScheduledTask(ctx, toRow(t))
}

// List returns every task in creation order.
func (b *WocadbBackend) List(ctx context.Context) ([]Task, error) {
	rows, err := b.db.ScheduledTasks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Task, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out, nil
}

// Get reads one task.
func (b *WocadbBackend) Get(ctx context.Context, id string) (Task, error) {
	row, err := b.db.ScheduledTaskByID(ctx, id)
	if errors.Is(err, wocadb.ErrScheduledTaskNotFound) {
		return Task{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return Task{}, err
	}
	return fromRow(row), nil
}

// Update replaces the editable fields of one row.
func (b *WocadbBackend) Update(ctx context.Context, t Task) error {
	err := b.db.UpdateScheduledTask(ctx, toRow(t))
	if errors.Is(err, wocadb.ErrScheduledTaskNotFound) {
		return fmt.Errorf("%w: %s", ErrNotFound, t.ID)
	}
	return err
}

// Delete drops one row.
func (b *WocadbBackend) Delete(ctx context.Context, id string) error {
	ok, err := b.db.DeleteScheduledTask(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return nil
}

// ClaimDue leases due rows to owner.
func (b *WocadbBackend) ClaimDue(ctx context.Context, now time.Time, limit int, owner string, lease time.Duration) ([]Task, error) {
	rows, err := b.db.ClaimDueScheduledTasks(ctx, now, limit, owner, lease)
	if err != nil {
		return nil, err
	}
	out := make([]Task, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out, nil
}

// Complete closes one claimed fire under the lease-owner fence token.
func (b *WocadbBackend) Complete(ctx context.Context, id, owner string, nextFire, lastFired time.Time, enabled bool) error {
	err := b.db.CompleteScheduledTask(ctx, id, owner, nextFire.UnixMilli(), lastFired.UnixMilli(), enabled)
	if errors.Is(err, wocadb.ErrScheduledTaskNotFound) {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return err
}
