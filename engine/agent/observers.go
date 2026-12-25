// observers.go defines the agent-side Go lifecycle observers — the
// in-process twins of the informational shell-hook events (PostSampling,
// SubagentStart/SubagentStop, Notification). Plain capability interfaces
// in the ToolGuard shape: injected via agent.Config fields, inherited by
// subagents, and extracted from the engine's configured plugins at the
// sdk level (the toolGuardsOf pattern). Observer methods have no error
// return — a failing observer can never disturb the run it observes.

package agent

import "context"

// ResponseObserver observes each completed model response — the
// PostSampling shell hook's Go twin (post-sampling analysis: logging,
// evaluation, telemetry). ObserveResponse fires in a detached goroutine
// per observer, on a context stripped of the run's cancellation (the same
// async posture as the shell hook), so graph teardown never kills an
// in-flight analysis and a slow observer never delays the model node.
type ResponseObserver interface {
	ObserveResponse(ctx context.Context, response string)
}

// SubagentLifecycleObserver observes Task-subagent boundaries — the
// SubagentStart/SubagentStop shell hooks' Go twin. SubagentStarted fires
// once a task is validated and named, ahead of the subagent run;
// SubagentStopped fires once the subagent finishes (report or error
// alike). Both carry the resolved subagent name and run right after their
// shell twins at the same emission points.
type SubagentLifecycleObserver interface {
	SubagentStarted(ctx context.Context, name string)
	SubagentStopped(ctx context.Context, name string)
}

// NotificationObserver observes notifications — the Notification shell
// hook's Go twin. Notified fires immediately before a permission
// interrupt (desktop notifiers and the like), right after the shell
// hook, with the same message text; its output is informational only and
// never injected into the run. This is the Notification-hook seam, not
// the queued-input observer (SetNotificationObserver).
type NotificationObserver interface {
	Notified(ctx context.Context, message string)
}

// observeResponseAsync fires every response observer in its own detached
// goroutine (PostSampling's async posture); a no-op with none installed.
func (a *Agent) observeResponseAsync(ctx context.Context, response string) {
	for _, o := range a.responseObservers {
		go o.ObserveResponse(context.WithoutCancel(ctx), response)
	}
}

// notifySubagentStarted fires the subagent observers' start arm.
func (a *Agent) notifySubagentStarted(ctx context.Context, name string) {
	for _, o := range a.subagentObservers {
		o.SubagentStarted(ctx, name)
	}
}

// notifySubagentStopped fires the subagent observers' stop arm.
func (a *Agent) notifySubagentStopped(ctx context.Context, name string) {
	for _, o := range a.subagentObservers {
		o.SubagentStopped(ctx, name)
	}
}

// notifyNotificationObservers fires the notification observers.
func (a *Agent) notifyNotificationObservers(ctx context.Context, message string) {
	for _, o := range a.notificationObservers {
		o.Notified(ctx, message)
	}
}
