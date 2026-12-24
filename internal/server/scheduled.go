// Durable scheduled tasks (design spec 2026-12-06): the server owns the
// firing loop and the delivery side of the scheduled.Service. A fire is the
// same delivery the in-memory session cron uses — a tagged notification into
// the target session's mid-turn queue — so the wake driver (busy re-check,
// chain budget, dispatch enqueue) is inherited wholesale rather than
// reimplemented here.

package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/projanvil/woca/internal/scheduled"
)

// scheduledFireInterval is the firing loop's tick. It matches the session
// cron's 20s ticker granularity class; minute-granular cron specs lose
// nothing to a 30s poll.
const scheduledFireInterval = 30 * time.Second

// startScheduledLoop drives FireDue until ctx ends. Started from
// ServeStarted, once per deployment.
func (s *Server) startScheduledLoop(ctx context.Context) {
	if s.scheduled == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(scheduledFireInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				n, err := s.scheduled.FireDue(context.WithoutCancel(ctx))
				if err != nil {
					s.log.Warn().Err(err).Msg("scheduled task fire pass failed")
					continue
				}
				if n > 0 {
					s.log.Info().Int("delivered", n).Msg("scheduled tasks delivered")
				}
			}
		}
	}()
}

// fireScheduled delivers one due task. The notification tag "scheduled-task"
// matches the session cron's, so the run_started trigger, the transcript
// notice and any downstream tag handling see one vocabulary.
func (s *Server) fireScheduled(_ context.Context, t scheduled.Task) error {
	if s.agent == nil {
		return errors.New("scheduled: server has no agent")
	}
	if !s.sessionAlive(t.SessionID) {
		return scheduled.ErrSessionGone
	}
	name := t.Name
	if name == "" {
		name = t.ID
	}
	s.agent.QueueNotificationFor(t.SessionID, "scheduled-task",
		fmt.Sprintf("Scheduled task %s (%s) is due now:\n%s", name, t.Spec, t.Prompt))
	return nil
}

// sessionAlive reports whether a session exists and is not deleted. Tasks
// bound to a session that has since been deleted (including deletions from a
// previous process life — the tombstone set is in-memory) disable themselves
// on their next fire instead of queueing notifications nobody drains.
func (s *Server) sessionAlive(sid string) bool {
	return !s.sessions.isDeleted(sid) && s.sessions.exists(sid)
}
