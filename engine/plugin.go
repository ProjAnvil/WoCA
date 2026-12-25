// plugin.go defines the Plugin extension point — tool guards, model
// hooks and wrappers, stop gates, compact injectors, event observers and
// transformers — and the RunEvent dispatch that fans runs out to them.

package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/projanvil/langchain-golang/core/language"

	"github.com/projanvil/woca/engine/agent"
)

// Plugin is the root interface for woca processing plugins. Plugins are
// injected at construction time (WithPlugins) — one assembly, reused for
// the whole session — and must be safe for concurrent use.
//
// Capabilities are opt-in interfaces on top: EventPlugin observes the run
// lifecycle as it streams, EventTransformer rewrites that event stream,
// ToolGuard/ModelHook/ModelWrapper gate and shape the calls. A plugin
// implementing only Plugin is accepted and ignored.
type Plugin interface {
	Name() string
}

// RunEventKind classifies run-lifecycle observations.
type RunEventKind string

const (
	RunEventStart   RunEventKind = "run_start" // before the session hooks run; Prompt is set
	RunEventMessage RunEventKind = "message"   // one transcript message: assistant text/tool calls, or a tool result
	RunEventEnd     RunEventKind = "run_end"   // terminal envelope; Result is set
	RunEventTool    RunEventKind = "tool"      // tool lifecycle (start/end/denied); Tool is set
)

// RunEvent is one run-lifecycle observation delivered to EventPlugins.
// Exactly one of Prompt / Message / Result / Tool is set per Kind;
// Message, Result, and Tool are the same types the Events channel
// streams, so one parser serves both surfaces.
type RunEvent struct {
	Kind      RunEventKind
	SessionID string
	RunID     string
	Prompt    string     // RunEventStart only: the prompt as the host passed it
	Message   *Message   // RunEventMessage only
	Result    *Result    // RunEventEnd only
	Tool      *ToolEvent // RunEventTool only
	At        time.Time
}

// EventPlugin observes the run lifecycle (observe-only; implement
// EventTransformer to rewrite the stream). Observe is called sequentially
// in stream order from the run goroutine — keep it fast or dispatch
// internally; a slow plugin delays the run.
type EventPlugin interface {
	Plugin
	Observe(ctx context.Context, ev RunEvent)
}

// EventTransformer rewrites, filters, or expands run events before they
// reach observers and the Events channel. TransformEvent returns nil or
// an empty slice to DROP the event, the event unchanged for pass-through,
// or several events to inject — every result proceeds to the next
// transformer in registration order, chained (each transformer sees the
// previous one's output).
//
// The chain runs at the engine's dispatch sites BEFORE both the
// EventPlugin.Observe fan-out and the Events channel delivery, so every
// consumer — channel readers and observers alike — reads ONE
// post-transform fact source. EventPlugin remains the observe-only
// capability for pure observers.
//
// Fail-open: a transformer that panics is skipped and the event it
// received passes through untransformed — the event stream is
// observability, not control, so a broken transformer must never kill the
// run it observes.
type EventTransformer interface {
	Plugin
	TransformEvent(ctx context.Context, ev RunEvent) []RunEvent
}

// dispatchRunEvent delivers ev to every observer, in plugin order.
func dispatchRunEvent(ctx context.Context, observers []EventPlugin, ev RunEvent) {
	for _, o := range observers {
		o.Observe(ctx, ev)
	}
}

// applyEventTransformers is the turn's dispatch seam: ev passes the
// configured EventTransformer chain FIRST, then every surviving event
// reaches deliver — the single post-transform fact source both consumers
// (the Events channel lane and the EventPlugin fan-out) read from. With
// no transformers configured it calls deliver exactly once with the
// original event: no chain call, no per-event allocation (the middleware
// plane's nil-gate — and the high-frequency delta lane never enters this
// seam at all).
func (s *Session) applyEventTransformers(ctx context.Context, ev RunEvent, deliver func(RunEvent)) {
	if len(s.eventTransformers) == 0 {
		deliver(ev)
		return
	}
	current := []RunEvent{ev}
	for _, tr := range s.eventTransformers {
		next := make([]RunEvent, 0, len(current))
		for _, e := range current {
			next = append(next, s.transformOneEvent(ctx, tr, e)...)
		}
		if len(next) == 0 {
			return // fully filtered: the event reaches no consumer
		}
		current = next
	}
	for _, out := range current {
		deliver(out)
	}
}

// transformOneEvent applies one transformer to one event, fail-open: a
// panic skips the transformer and the event it received passes through
// untransformed (the EventTransformer contract — the event stream is
// observability, not control).
func (s *Session) transformOneEvent(ctx context.Context, tr EventTransformer, ev RunEvent) (out []RunEvent) {
	defer func() {
		if r := recover(); r != nil {
			s.eng.log.Error().Str("plugin", tr.Name()).
				Any("panic", r).Msg("event transformer panicked; passing the event through untransformed")
			out = []RunEvent{ev}
		}
	}()
	return tr.TransformEvent(ctx, ev)
}

// eventObservers extracts the EventPlugin views of the configured plugins.
func eventObservers(ps []Plugin) []EventPlugin {
	var out []EventPlugin
	for _, p := range ps {
		if ep, ok := p.(EventPlugin); ok {
			out = append(out, ep)
		}
	}
	return out
}

// eventTransformersOf extracts the EventTransformer views of the
// configured plugins.
func eventTransformersOf(ps []Plugin) []EventTransformer {
	var out []EventTransformer
	for _, p := range ps {
		if t, ok := p.(EventTransformer); ok {
			out = append(out, t)
		}
	}
	return out
}

// newID returns a random 16-byte hex identity for run/session correlation.
func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail on supported platforms; degrade to a
		// padded nanosecond id rather than panicking in a reporting path.
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// Gating and transformation capabilities, re-exported from the harness as
// aliases: one plugin may implement EventPlugin, ToolGuard, and ModelHook
// in any combination. ToolGuards run after the permission gate and before
// execution (any guard installed disables speculative tool execution);
// ModelHooks transform model rounds (installing any one buffers the
// model-node stream so reply replacement stays consistent).
type (
	ToolGuard         = agent.ToolGuard
	ToolAction        = agent.ToolAction
	ToolDecision      = agent.ToolDecision
	ToolCallInfo      = agent.ToolCallInfo
	ToolResultInfo    = agent.ToolResultInfo
	ToolPostDecision  = agent.ToolPostDecision
	ModelHook         = agent.ModelHook
	ModelTurn         = agent.ModelTurn
	ModelReply        = agent.ModelReply
	BeforeModelResult = agent.BeforeModelResult
)

const (
	ToolAllow = agent.ToolAllow
	ToolDeny  = agent.ToolDeny
	ToolAsk   = agent.ToolAsk
)

var (
	AllowTool    = agent.AllowTool
	DenyTool     = agent.DenyTool
	AskTool      = agent.AskTool
	ToolFeedback = agent.ToolFeedback
)

// ChatModel is the model interface wrappers receive and return (an alias
// of the harness's language binding — see ModelWrapper).
type ChatModel = language.ChatModel

// ModelWrapper wraps the chat model at assembly time and on every tool
// rebind — the call-level capability: caching, retries, fan-out, alternate
// backends. Wrappers sit inside the chat-span decorator (a cache hit still
// records its span; put UsageMetadata on synthesized replies). The first
// registered wrapper is the outermost.
type ModelWrapper = agent.ModelWrapper

// toolGuardsOf extracts the ToolGuard views of the configured plugins.
func toolGuardsOf(ps []Plugin) []agent.ToolGuard {
	var out []agent.ToolGuard
	for _, p := range ps {
		if g, ok := p.(agent.ToolGuard); ok {
			out = append(out, g)
		}
	}
	return out
}

// modelHooksOf extracts the ModelHook views of the configured plugins.
func modelHooksOf(ps []Plugin) []agent.ModelHook {
	var out []agent.ModelHook
	for _, p := range ps {
		if h, ok := p.(agent.ModelHook); ok {
			out = append(out, h)
		}
	}
	return out
}

// modelWrappersOf extracts the ModelWrapper views of the configured plugins.
func modelWrappersOf(ps []Plugin) []agent.ModelWrapper {
	var out []agent.ModelWrapper
	for _, p := range ps {
		if w, ok := p.(agent.ModelWrapper); ok {
			out = append(out, w)
		}
	}
	return out
}

// MiddlewareProvider is a plugin contributing agent middleware to the
// woca loop (WrapModelCall/WrapToolCall wrap the model and tool calls;
// StateSchemaContributor/ToolProvider contribute at assembly). The returned
// middlewares join Config.Middlewares after the explicitly configured ones.
type MiddlewareProvider interface {
	Plugin
	Middleware() []any
}

// middlewaresOf extracts the middleware contributions of the configured
// plugins.
func middlewaresOf(ps []Plugin) []any {
	var out []any
	for _, p := range ps {
		if m, ok := p.(MiddlewareProvider); ok {
			out = append(out, m.Middleware()...)
		}
	}
	return out
}

// Go-level harness gates (spec 2026-12-09 §6.5): plugin capabilities
// discovered by interface, the toolGuardsOf pattern. One WithPlugins
// entry, capabilities opted in by implementation.

// StopGate is a Go stop validator: ValidateStop returns "" to let the
// run end, or a block reason fed back to the model for one more round
// (Corpit's ValidateTaskArtifacts shape). Runs after the shell Stop
// hooks.
type StopGate interface {
	Plugin
	ValidateStop(ctx context.Context) string
}

// CompactInjector injects context at compaction time — re-established
// constraints the summary would otherwise drop (Corpit's
// WorkspaceConstraintText shape).
type CompactInjector interface {
	Plugin
	CompactContext(ctx context.Context) string
}

// stopGatesOf extracts the StopGate views of the configured plugins.
func stopGatesOf(ps []Plugin) []agent.StopGateFunc {
	var out []agent.StopGateFunc
	for _, p := range ps {
		if g, ok := p.(StopGate); ok {
			gate := g
			out = append(out, gate.ValidateStop)
		}
	}
	return out
}

// compactInjectorsOf extracts the CompactInjector views of the configured
// plugins.
func compactInjectorsOf(ps []Plugin) []agent.CompactInjectFunc {
	var out []agent.CompactInjectFunc
	for _, p := range ps {
		if ci, ok := p.(CompactInjector); ok {
			inj := ci
			out = append(out, inj.CompactContext)
		}
	}
	return out
}

// Go lifecycle twins of the informational shell-hook events — the
// in-process equivalents of the 13-event shell surface's non-gating
// events, following the same capability pattern as StopGate (small
// opt-in interfaces extracted from the configured plugins). The agent-
// side twins (PostSampling / SubagentStart-Stop / Notification) live in
// engine/agent (observers.go) next to their call sites; the two below run
// at the engine's own call sites. PermissionRequest deliberately has NO
// Go twin: ToolGuard's ask arm (AskTool) already covers the decision.

// PromptTransformer rewrites the user's prompt before the turn runs —
// UserPromptSubmit's Go twin. Transformers run chained in registration
// order (each sees the previous one's output) BEFORE the shell
// UserPromptSubmit hook fires, so the hook's stdout is prepended to the
// already-transformed prompt and both compose. A transformer error
// surfaces as the turn's error: the prompt must never silently run
// untransformed.
type PromptTransformer interface {
	TransformPrompt(ctx context.Context, prompt string) (string, error)
}

// SessionLifecycleObserver watches session boundaries — SessionStart and
// SessionEnd's Go twin. SessionStarted fires once per Session, right
// after the shell SessionStart hooks; SessionEnded fires exactly once
// when the session ends (the Query form ends with its single turn, other
// sessions at Close) with the same reason string the shell hook receives.
// The observer methods have no error return — a failing observer can
// never disturb the session lifecycle.
type SessionLifecycleObserver interface {
	SessionStarted(ctx context.Context)
	SessionEnded(ctx context.Context, reason string)
}

// promptTransformersOf extracts the PromptTransformer views of the
// configured plugins.
func promptTransformersOf(ps []Plugin) []PromptTransformer {
	var out []PromptTransformer
	for _, p := range ps {
		if t, ok := p.(PromptTransformer); ok {
			out = append(out, t)
		}
	}
	return out
}

// sessionLifecycleObserversOf extracts the SessionLifecycleObserver views
// of the configured plugins.
func sessionLifecycleObserversOf(ps []Plugin) []SessionLifecycleObserver {
	var out []SessionLifecycleObserver
	for _, p := range ps {
		if o, ok := p.(SessionLifecycleObserver); ok {
			out = append(out, o)
		}
	}
	return out
}

// responseObserversOf extracts the agent.ResponseObserver views of the
// configured plugins (PostSampling's Go twin).
func responseObserversOf(ps []Plugin) []agent.ResponseObserver {
	var out []agent.ResponseObserver
	for _, p := range ps {
		if o, ok := p.(agent.ResponseObserver); ok {
			out = append(out, o)
		}
	}
	return out
}

// subagentLifecycleObserversOf extracts the agent.SubagentLifecycleObserver
// views of the configured plugins (SubagentStart/SubagentStop's Go twin).
func subagentLifecycleObserversOf(ps []Plugin) []agent.SubagentLifecycleObserver {
	var out []agent.SubagentLifecycleObserver
	for _, p := range ps {
		if o, ok := p.(agent.SubagentLifecycleObserver); ok {
			out = append(out, o)
		}
	}
	return out
}

// notificationObserversOf extracts the agent.NotificationObserver views of
// the configured plugins (Notification's Go twin).
func notificationObserversOf(ps []Plugin) []agent.NotificationObserver {
	var out []agent.NotificationObserver
	for _, p := range ps {
		if o, ok := p.(agent.NotificationObserver); ok {
			out = append(out, o)
		}
	}
	return out
}
