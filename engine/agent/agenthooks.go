// agenthooks.go runs the Agent type's hook surface: session start/end,
// user-prompt-submit, stop hooks, and the subagent start/stop pair.

package agent

import "context"

// RunStopHooks runs Stop hooks, returning feedback and whether continuation
// was blocked (a hook exited 2).
func (a *Agent) RunStopHooks(ctx context.Context, reason string) (string, bool, error) {
	h := a.hooksFor(ctx)
	if h == nil {
		return a.runStopGates(ctx), a.runStopGates(ctx) != "", nil
	}
	feedback, blocked, err := h.Stop(ctx, reason)
	if err != nil || blocked {
		return feedback, blocked, err
	}
	// Go gates run after the shell hooks; the first reason wins.
	if reason := a.runStopGates(ctx); reason != "" {
		return reason, true, nil
	}
	return feedback, blocked, err
}

// RunUserPromptSubmit runs UserPromptSubmit hooks, returning injected context.
func (a *Agent) RunUserPromptSubmit(ctx context.Context, prompt string) (string, error) {
	h := a.hooksFor(ctx)
	if h == nil {
		return "", nil
	}
	return h.UserPromptSubmit(ctx, prompt)
}

// RunSessionStart runs SessionStart hooks, returning feedback.
func (a *Agent) RunSessionStart(ctx context.Context) (string, error) {
	h := a.hooksFor(ctx)
	if h == nil {
		return "", nil
	}
	return h.SessionStart(ctx)
}

// RunSessionEnd runs SessionEnd hooks (session teardown: exit, EOF, or
// one-shot completion). Best-effort; the returned error is usually only
// logged by the caller.
func (a *Agent) RunSessionEnd(ctx context.Context, reason string) error {
	h := a.hooksFor(ctx)
	if h == nil {
		return nil
	}
	_, err := h.SessionEnd(ctx, reason)
	return err
}

// runSubagentStart runs SubagentStart hooks when a Task subagent spawns
// (name is the resolved subagent name/type). The Go SubagentStarted
// observers (SubagentStart's in-process twin — see observers.go) fire
// right after the shell hooks, whatever the shell outcome.
func (a *Agent) runSubagentStart(ctx context.Context, name string) (string, error) {
	a.notifySubagentStarted(ctx, name)
	h := a.hooksFor(ctx)
	if h == nil {
		return "", nil
	}
	return h.SubagentStart(ctx, name)
}

// runSubagentStop runs SubagentStop hooks when a Task subagent finishes,
// returning the feedback and whether a hook exited 2. There is no re-run
// loop: the blocked flag is informational, and the caller appends the
// feedback to the subagent report instead (documented divergence from
// Claude Code's continue-the-subagent semantics). A failing hook never
// disturbs the finished task: it degrades to no feedback. The Go
// SubagentStopped observers (SubagentStop's in-process twin — see
// observers.go) fire right after the shell hooks, on the finished task's
// detached context.
func (a *Agent) runSubagentStop(ctx context.Context, name string) (feedback string, blocked bool) {
	defer a.notifySubagentStopped(ctx, name)
	h := a.hooksFor(ctx)
	if h == nil {
		return "", false
	}
	feedback, blocked, err := h.SubagentStop(ctx, name)
	if err != nil {
		return "", false
	}
	return feedback, blocked
}
