// Package scheduled implements durable scheduled tasks: rows in a Backend
// (wocadb scheduled_tasks) that survive restarts, a firing loop that claims
// due rows across replicas, and a cron brain that owns next-fire arithmetic.
// The design follows the aoa v0.3.0 timers contract (claim + fence-token
// completion, loops safe to run once per deployment) re-expressed on woca's
// dual-dialect settings database.
package scheduled

import (
	"github.com/projanvil/woca/internal/cronexpr"

	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

// ErrSessionGone tells the service the fire target no longer exists. The
// fire callback maps its "session missing" condition to it; the service
// responds by disabling the task instead of retrying forever.
var ErrSessionGone = errors.New("scheduled: target session no longer exists")

// ErrNotFound is returned for unknown task ids.
var ErrNotFound = errors.New("scheduled: task not found")

// OwnerID identifies a process in claim fence tokens, in the pid@host shape
// the session_state owners use.
func OwnerID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "localhost"
	}
	return fmt.Sprintf("%d@%s", os.Getpid(), host)
}

// Task is one durable scheduled task. Spec is a 5-field cron expression or
// cronexpr.SpecOnce with DueAt set. NextFireAt is authoritative for scheduling; the
// service recomputes it on every create, edit, enable, and fire.
type Task struct {
	ID          string
	SessionID   string
	Name        string
	Prompt      string
	Spec        string
	DueAt       time.Time
	NextFireAt  time.Time
	LastFiredAt time.Time
	Enabled     bool
	CreatedAt   time.Time
}

// Backend is the storage seam. The wocadb implementation gives both dialects
// (personal sqlite, EE postgres); the claim/complete pair carries the
// cross-replica mutual exclusion.
type Backend interface {
	Create(ctx context.Context, t Task) error
	List(ctx context.Context) ([]Task, error)
	Get(ctx context.Context, id string) (Task, error)
	Update(ctx context.Context, t Task) error
	Delete(ctx context.Context, id string) error
	ClaimDue(ctx context.Context, now time.Time, limit int, owner string, lease time.Duration) ([]Task, error)
	Complete(ctx context.Context, id, owner string, nextFire, lastFired time.Time, enabled bool) error
}

// FireFunc delivers one task's prompt to its target session. Returning
// ErrSessionGone disables the task; any other error defers a cron task by
// one period without retry storms.
type FireFunc func(ctx context.Context, t Task) error

// Service owns the task lifecycle and the firing loop.
type Service struct {
	backend Backend
	fireMu  sync.Mutex
	fire    FireFunc
	owner   string
	lease   time.Duration
	batch   int
	clock   func() time.Time
	newID   func() string
}

// SetFire installs the delivery callback after construction. The embedding
// order forces it: the agent toolset must exist before the agent builds, but
// the fire callback closes over the server that owns the agent — so the
// servefront assembly constructs the Service first, hands its tool to the
// build, and only then (inside server.New) installs the delivery side.
func (s *Service) SetFire(fn FireFunc) {
	s.fireMu.Lock()
	s.fire = fn
	s.fireMu.Unlock()
}

func (s *Service) fireFn() FireFunc {
	s.fireMu.Lock()
	defer s.fireMu.Unlock()
	return s.fire
}

// ServiceOption customizes a Service.
type ServiceOption func(*Service)

// WithClock pins the clock (tests).
func WithClock(fn func() time.Time) ServiceOption { return func(s *Service) { s.clock = fn } }

// WithIDMinter pins task-id minting (tests).
func WithIDMinter(fn func() string) ServiceOption { return func(s *Service) { s.newID = fn } }

// NewService wires a Service. owner identifies this process's firing loop in
// claim fence tokens; fire is the delivery callback.
func NewService(b Backend, owner string, fire FireFunc, opts ...ServiceOption) *Service {
	s := &Service{
		backend: b, fire: fire, owner: owner,
		lease: 2 * time.Minute,
		batch: 16,
		clock: time.Now,
		newID: func() string {
			var b [8]byte
			if _, err := rand.Read(b[:]); err != nil {
				return fmt.Sprintf("scht-%d", time.Now().UnixNano())
			}
			return "scht-" + hex.EncodeToString(b[:])
		},
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// nextFire computes a spec's next occurrence strictly after from. One-shot
// tasks fire exactly at their DueAt.
func nextFire(spec string, dueAt, from time.Time) (time.Time, error) {
	if spec == cronexpr.SpecOnce {
		if dueAt.IsZero() {
			return time.Time{}, errors.New("scheduled: @once task requires a due time")
		}
		return dueAt, nil
	}
	m, err := cronexpr.ParseCron(spec)
	if err != nil {
		return time.Time{}, err
	}
	next, ok := m.Next(from, cronexpr.NextHorizon)
	if !ok {
		return time.Time{}, fmt.Errorf("scheduled: spec %q has no future occurrence", spec)
	}
	return next, nil
}

// Add validates and persists a new task, returning it with the computed
// schedule.
func (s *Service) Add(ctx context.Context, sessionID, name, prompt, spec string, dueAt time.Time) (Task, error) {
	if sessionID == "" {
		return Task{}, errors.New("scheduled: session is required")
	}
	if prompt == "" {
		return Task{}, errors.New("scheduled: prompt is required")
	}
	next, err := nextFire(spec, dueAt, s.clock())
	if err != nil {
		return Task{}, err
	}
	t := Task{
		ID: s.newID(), SessionID: sessionID, Name: name, Prompt: prompt,
		Spec: spec, DueAt: dueAt, NextFireAt: next, Enabled: true, CreatedAt: s.clock(),
	}
	if err := s.backend.Create(ctx, t); err != nil {
		return Task{}, err
	}
	return t, nil
}

// List returns every task (empty when none).
func (s *Service) List(ctx context.Context) ([]Task, error) { return s.backend.List(ctx) }

// Get reads one task.
func (s *Service) Get(ctx context.Context, id string) (Task, error) { return s.backend.Get(ctx, id) }

// Update replaces the editable fields of one task (name, prompt, spec,
// due). A schedule change recomputes NextFireAt from now — missed fires
// while editing are skipped, not replayed. CreatedAt and LastFiredAt stay.
func (s *Service) Update(ctx context.Context, id string, name, prompt, spec string, dueAt time.Time) (Task, error) {
	t, err := s.backend.Get(ctx, id)
	if err != nil {
		return Task{}, err
	}
	if prompt == "" {
		return Task{}, errors.New("scheduled: prompt is required")
	}
	next, err := nextFire(spec, dueAt, s.clock())
	if err != nil {
		return Task{}, err
	}
	t.Name, t.Prompt, t.Spec, t.DueAt, t.NextFireAt = name, prompt, spec, dueAt, next
	if err := s.backend.Update(ctx, t); err != nil {
		return Task{}, err
	}
	return t, nil
}

// SetEnabled pauses or resumes one task. Enabling recomputes NextFireAt from
// now; the disabled window is skipped, not replayed.
func (s *Service) SetEnabled(ctx context.Context, id string, enabled bool) (Task, error) {
	t, err := s.backend.Get(ctx, id)
	if err != nil {
		return Task{}, err
	}
	t.Enabled = enabled
	if enabled {
		next, err := nextFire(t.Spec, t.DueAt, s.clock())
		if err != nil {
			return Task{}, err
		}
		t.NextFireAt = next
	}
	if err := s.backend.Update(ctx, t); err != nil {
		return Task{}, err
	}
	return t, nil
}

// Delete removes one task.
func (s *Service) Delete(ctx context.Context, id string) error { return s.backend.Delete(ctx, id) }

// FireDue claims every due task and delivers it. One fire failing never
// blocks the rest. Outcomes per task:
//   - delivered cron task: re-armed at its next occurrence;
//   - delivered @once task: disabled, kept for history;
//   - ErrSessionGone: disabled (its LastFiredAt untouched);
//   - any other error: cron defers one period, @once stays armed for the
//     next pass (transient failures get another chance, once per tick).
//
// It returns the number of tasks whose prompt was delivered.
func (s *Service) FireDue(ctx context.Context) (int, error) {
	now := s.clock()
	due, err := s.backend.ClaimDue(ctx, now, s.batch, s.owner, s.lease)
	if err != nil {
		return 0, err
	}
	fire := s.fireFn()
	if fire == nil {
		return 0, errors.New("scheduled: fire callback is not installed")
	}
	delivered := 0
	for _, t := range due {
		fireErr := fire(ctx, t)
		next := t.NextFireAt
		enabled := t.Enabled
		fired := t.LastFiredAt
		switch {
		case fireErr == nil:
			delivered++
			fired = now
			if t.Spec == cronexpr.SpecOnce {
				enabled = false
			} else {
				m, err := cronexpr.ParseCron(t.Spec)
				if err != nil {
					enabled = false // a corrupted spec must not loop forever
				} else if n, ok := m.Next(now, cronexpr.NextHorizon); ok {
					next = n
				} else {
					enabled = false
				}
			}
		case errors.Is(fireErr, ErrSessionGone):
			enabled = false
		case t.Spec == cronexpr.SpecOnce:
			// Transient failure on a one-shot: keep it armed; the next tick
			// claims it again (still due).
			continue
		default:
			// Transient failure on a cron task: defer one period, preserving
			// LastFiredAt so the panel does not show a phantom fire.
			if m, err := cronexpr.ParseCron(t.Spec); err == nil {
				if n, ok := m.Next(now, cronexpr.NextHorizon); ok {
					next = n
				}
			}
		}
		if err := s.backend.Complete(ctx, t.ID, s.owner, next, fired, enabled); err != nil {
			return delivered, fmt.Errorf("scheduled: complete %s: %w", t.ID, err)
		}
	}
	return delivered, nil
}
