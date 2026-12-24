// scheduledtask.go is the scheduled_tasks table's store: CRUD plus the
// lease-based firing protocol (claim due tasks with owner + lease, then
// complete or release).

package wocadb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ScheduledTask is one durable scheduled-task row. Time fields are Unix
// milliseconds, matching the other wocadb tables. The lease columns exist so
// the gateway firing loop can claim due rows across replicas the way workers
// claim the runs queue (see runstate.Claim).
type ScheduledTask struct {
	ID          string
	SessionID   string
	Name        string
	Prompt      string
	Spec        string // cron 5-field spec, or "@once" with DueAt set
	DueAt       int64
	NextFireAt  int64
	LastFiredAt int64
	Enabled     bool
	CreatedAt   int64
}

// ErrScheduledTaskNotFound is returned when an id does not exist (or a
// compare-and-set missed because another owner moved the row first).
var ErrScheduledTaskNotFound = errors.New("wocadb: scheduled task not found")

const scheduledTaskColumns = `id, session_id, name, prompt, spec, due_at, next_fire_at, last_fired_at, enabled, created_at`

func (d *DB) scanScheduledTasks(rows *sql.Rows) ([]ScheduledTask, error) {
	defer func() { _ = rows.Close() }()
	var out []ScheduledTask
	for rows.Next() {
		var st ScheduledTask
		if err := rows.Scan(&st.ID, &st.SessionID, &st.Name, &st.Prompt, &st.Spec,
			&st.DueAt, &st.NextFireAt, &st.LastFiredAt, &st.Enabled, &st.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// CreateScheduledTask inserts a task row. The caller mints the ID.
func (d *DB) CreateScheduledTask(ctx context.Context, st ScheduledTask) error {
	q, finish, err := d.beginTenant(ctx)
	if err != nil {
		return err
	}
	enabled := 0
	if st.Enabled {
		enabled = 1
	}
	_, err = q.ExecContext(ctx, fmt.Sprintf(
		`INSERT INTO scheduled_tasks (id, session_id, name, prompt, spec, due_at, next_fire_at, last_fired_at, enabled, created_at)
		 VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s)`,
		d.ph(0), d.ph(1), d.ph(2), d.ph(3), d.ph(4), d.ph(5), d.ph(6), d.ph(7), d.ph(8), d.ph(9)),
		st.ID, st.SessionID, st.Name, st.Prompt, st.Spec, st.DueAt, st.NextFireAt, st.LastFiredAt, enabled, st.CreatedAt)
	if err != nil {
		_ = finish(false)
		return fmt.Errorf("wocadb: create scheduled task %s: %w", st.ID, err)
	}
	return finish(true)
}

// ScheduledTasks lists every task the caller's tenant may see, in creation
// order (empty when none).
func (d *DB) ScheduledTasks(ctx context.Context) ([]ScheduledTask, error) {
	q, finish, err := d.beginTenant(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT `+scheduledTaskColumns+` FROM scheduled_tasks ORDER BY created_at, id`)
	if err != nil {
		_ = finish(false)
		return nil, fmt.Errorf("wocadb: list scheduled tasks: %w", err)
	}
	out, err := d.scanScheduledTasks(rows)
	if err != nil {
		_ = finish(false)
		return nil, fmt.Errorf("wocadb: list scheduled tasks: %w", err)
	}
	return out, finish(true)
}

// ScheduledTaskByID reads one task.
func (d *DB) ScheduledTaskByID(ctx context.Context, id string) (ScheduledTask, error) {
	q, finish, err := d.beginTenant(ctx)
	if err != nil {
		return ScheduledTask{}, err
	}
	rows, err := q.QueryContext(ctx,
		fmt.Sprintf(`SELECT `+scheduledTaskColumns+` FROM scheduled_tasks WHERE id = %s`, d.ph(0)), id)
	if err != nil {
		_ = finish(false)
		return ScheduledTask{}, fmt.Errorf("wocadb: get scheduled task %s: %w", id, err)
	}
	out, err := d.scanScheduledTasks(rows)
	if err != nil {
		_ = finish(false)
		return ScheduledTask{}, fmt.Errorf("wocadb: get scheduled task %s: %w", id, err)
	}
	if err := finish(true); err != nil {
		return ScheduledTask{}, err
	}
	if len(out) == 0 {
		return ScheduledTask{}, ErrScheduledTaskNotFound
	}
	return out[0], nil
}

// UpdateScheduledTask replaces every mutable field of one row.
func (d *DB) UpdateScheduledTask(ctx context.Context, st ScheduledTask) error {
	q, finish, err := d.beginTenant(ctx)
	if err != nil {
		return err
	}
	enabled := 0
	if st.Enabled {
		enabled = 1
	}
	res, err := q.ExecContext(ctx, fmt.Sprintf(
		`UPDATE scheduled_tasks SET session_id = %s, name = %s, prompt = %s, spec = %s,
		 due_at = %s, next_fire_at = %s, last_fired_at = %s, enabled = %s WHERE id = %s`,
		d.ph(0), d.ph(1), d.ph(2), d.ph(3), d.ph(4), d.ph(5), d.ph(6), d.ph(7), d.ph(8)),
		st.SessionID, st.Name, st.Prompt, st.Spec, st.DueAt, st.NextFireAt, st.LastFiredAt, enabled, st.ID)
	if err != nil {
		_ = finish(false)
		return fmt.Errorf("wocadb: update scheduled task %s: %w", st.ID, err)
	}
	n, _ := res.RowsAffected()
	if err := finish(true); err != nil {
		return err
	}
	if n == 0 {
		return ErrScheduledTaskNotFound
	}
	return nil
}

// DeleteScheduledTask drops one row, reporting whether it existed.
func (d *DB) DeleteScheduledTask(ctx context.Context, id string) (bool, error) {
	q, finish, err := d.beginTenant(ctx)
	if err != nil {
		return false, err
	}
	res, err := q.ExecContext(ctx,
		fmt.Sprintf(`DELETE FROM scheduled_tasks WHERE id = %s`, d.ph(0)), id)
	if err != nil {
		_ = finish(false)
		return false, fmt.Errorf("wocadb: delete scheduled task %s: %w", id, err)
	}
	n, _ := res.RowsAffected()
	if err := finish(true); err != nil {
		return false, err
	}
	return n > 0, nil
}

// claimDueUpdateSQL is the postgres claim: the lease flips in the same write
// as the selection, so two racing loops can never observe the same row. The
// UPDATE re-checks the due predicate outside the CTE for the same READ
// COMMITTED reason runstate.claimUpdateSQL documents.
func (d *DB) claimDueUpdateSQL() string {
	return `WITH due AS (
		SELECT id FROM scheduled_tasks
		WHERE enabled AND next_fire_at <= ` + d.ph(0) + ` AND (lease_until < ` + d.ph(1) + ` OR lease_owner = '')
		ORDER BY next_fire_at, id LIMIT ` + d.ph(2) + `
	)
	UPDATE scheduled_tasks t SET lease_owner = ` + d.ph(3) + `, lease_until = ` + d.ph(4) + `
	FROM due WHERE t.id = due.id
		AND t.enabled AND t.next_fire_at <= ` + d.ph(5) + ` AND (t.lease_until < ` + d.ph(6) + ` OR t.lease_owner = '')
	RETURNING t.id, t.session_id, t.name, t.prompt, t.spec, t.due_at, t.next_fire_at, t.last_fired_at, t.enabled, t.created_at`
}

// ClaimDueScheduledTasks atomically leases up to limit due, enabled rows to
// owner for lease duration. It runs operator-style (no tenant scoping): the
// firing loop must see every tenant's due rows, exactly like worker Claim on
// the runs queue. Returns the claimed rows (empty when none due).
func (d *DB) ClaimDueScheduledTasks(ctx context.Context, now time.Time, limit int, owner string, lease time.Duration) ([]ScheduledTask, error) {
	if limit < 1 {
		limit = 1
	}
	nowMS, untilMS := now.UnixMilli(), now.Add(lease).UnixMilli()
	if d.Dialect == DialectPostgres {
		rows, err := d.DB.QueryContext(ctx, d.claimDueUpdateSQL(),
			nowMS, nowMS, limit, owner, untilMS, nowMS, nowMS)
		if err != nil {
			return nil, fmt.Errorf("wocadb: claim due scheduled tasks: %w", err)
		}
		return d.scanScheduledTasks(rows)
	}
	// Sqlite: select-then-update inside one transaction (the same equivalence
	// runstate.claimSQLite relies on).
	tx, err := d.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("wocadb: claim due scheduled tasks: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT `+scheduledTaskColumns+` FROM scheduled_tasks
		 WHERE enabled AND next_fire_at <= ? AND (lease_until < ? OR lease_owner = '')
		 ORDER BY next_fire_at, id LIMIT ?`, nowMS, nowMS, limit)
	if err != nil {
		return nil, fmt.Errorf("wocadb: claim due scheduled tasks: %w", err)
	}
	out, err := d.scanScheduledTasks(rows)
	if err != nil {
		return nil, fmt.Errorf("wocadb: claim due scheduled tasks: %w", err)
	}
	for _, st := range out {
		res, err := tx.ExecContext(ctx,
			`UPDATE scheduled_tasks SET lease_owner = ?, lease_until = ? WHERE id = ? AND enabled AND next_fire_at <= ? AND (lease_until < ? OR lease_owner = '')`,
			owner, untilMS, st.ID, nowMS, nowMS)
		if err != nil {
			return nil, fmt.Errorf("wocadb: claim due scheduled tasks: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			// Lost to a racing claim inside our own transaction window is not
			// possible on sqlite (the tx holds the write lock), but tolerate
			// the miss defensively rather than fail the batch.
			continue
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("wocadb: claim due scheduled tasks: %w", err)
	}
	return out, nil
}

// CompleteScheduledTask closes one claimed fire: it stamps last_fired_at and
// next_fire_at, sets enabled, and clears the lease — but only when the row is
// still leased to owner (a fence token; a replacement loop that re-claimed an
// expired lease must not be overwritten by the stale worker).
func (d *DB) CompleteScheduledTask(ctx context.Context, id string, owner string, nextFire, lastFired int64, enabled bool) error {
	enabledInt := 0
	if enabled {
		enabledInt = 1
	}
	res, err := d.DB.ExecContext(ctx, fmt.Sprintf(
		`UPDATE scheduled_tasks SET next_fire_at = %s, last_fired_at = %s, enabled = %s, lease_owner = '', lease_until = 0
		 WHERE id = %s AND lease_owner = %s`,
		d.ph(0), d.ph(1), d.ph(2), d.ph(3), d.ph(4)),
		nextFire, lastFired, enabledInt, id, owner)
	if err != nil {
		return fmt.Errorf("wocadb: complete scheduled task %s: %w", id, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("%w: %s", ErrScheduledTaskNotFound, id)
	}
	return nil
}

// ReleaseScheduledTaskClaim clears a lease without recording a fire (for
// callers that claimed but cannot proceed).
func (d *DB) ReleaseScheduledTaskClaim(ctx context.Context, id string, owner string) error {
	_, err := d.DB.ExecContext(ctx, fmt.Sprintf(
		`UPDATE scheduled_tasks SET lease_owner = '', lease_until = 0 WHERE id = %s AND lease_owner = %s`,
		d.ph(0), d.ph(1)), id, owner)
	if err != nil {
		return fmt.Errorf("wocadb: release scheduled task claim %s: %w", id, err)
	}
	return nil
}
