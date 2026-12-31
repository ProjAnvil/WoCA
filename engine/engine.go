// engine.go is the SDK entry: New/Query assemble an Engine and Session
// from Options, turns stream as Events, and Resume answers paused
// interrupts.

package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/projanvil/langchain-golang/core/lcerrors"
	"github.com/projanvil/langchain-golang/core/messages"
	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"
	lgtypes "github.com/projanvil/langchain-golang/langgraph/types"
	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/engine/logging"
	"github.com/projanvil/woca/engine/runner"
	"github.com/projanvil/woca/engine/tracing"
)

// Sentinel errors returned by Ask.
var (
	// ErrSessionClosed: the session was closed; further asks are rejected.
	ErrSessionClosed = errors.New("engine: session closed")
	// ErrAskInProgress: one turn is still streaming; wait for its result
	// event (or Close) before asking again.
	ErrAskInProgress = errors.New("engine: previous ask still in progress")
)

// Engine is the assembled agent: the parts (model, tools, hooks, skills,
// MCP servers, permissions, memory, storage) built once by New and shared
// by every session it runs. New assembles; Engine.Session opens
// conversations on that one assembly; Engine.Close releases it.
type Engine struct {
	opts Options
	ap   *agentbuild.App
	// log carries the engine component's attribution: the host-form's own
	// emissions (session hook feedback/failures). BuildAgent gets the base
	// logger, so its lines stamp agentbuild, not a second field here.
	log zerolog.Logger

	closeOnce func()
}

// New assembles the engine (model, tools, hooks, skills, MCP, permissions —
// the same assembly the CLI runs). Assembly runs once: open any number of
// sessions on the returned engine instead of rebuilding per conversation.
// The engine must be Closed exactly once, after its last session.
func New(ctx context.Context, opts ...Option) (*Engine, error) {
	o := Options{}
	for _, fn := range opts {
		fn(&o)
	}

	if o.Interrupts.Deferred && o.Interrupts.Handler != nil {
		return nil, fmt.Errorf("engine: Interrupts.Handler and Interrupts.Deferred are mutually exclusive")
	}
	log, err := logFor(o)
	if err != nil {
		return nil, err
	}

	// Install telemetry sinks before the build: spans like load_skills are
	// recorded while BuildAgent runs.
	o.installTelemetry()

	// A non-empty prompt marker keeps build-time decisions on the headless
	// posture (tool-use summaries are interactive-UI only).
	abOpts, err := o.buildOptions("engine-session")
	if err != nil {
		return nil, err
	}
	ap, err := agentbuild.BuildAgent(ctx, abOpts, log)
	if err != nil {
		return nil, err
	}

	e := &Engine{opts: o, ap: ap, log: logging.Component(log, "engine")}
	e.closeOnce = sync.OnceFunc(func() {
		ap.PluginMgr.Close()
		ap.Agent.Close()
		for _, td := range ap.Teardown {
			td()
		}
	})
	return e, nil
}

// MemoryEngineDescription names the wired memory engine ("" when the
// memory subsystem is off) — the host's visibility into what the assembly
// carries.
func (e *Engine) MemoryEngineDescription() string {
	if e.ap.MemEngine == nil {
		return ""
	}
	return e.ap.MemEngine.Description()
}

// Close releases the engine's assembly (plugin manager, agent, build-time
// teardown). Sessions already opened keep their transcripts but reject new
// turns only after their own Close; closing the engine while a turn is in
// flight is the host's error. Safe to call more than once.
func (e *Engine) Close() error {
	if e.closeOnce != nil {
		e.closeOnce()
	}
	return nil
}

// Session starts one conversational session on the engine's assembly: the
// session carries its own transcript across turns (Ask), while the parts
// stay shared. Concurrent sessions are safe (the serve form runs the same
// posture).
func (e *Engine) Session(ctx context.Context) (*Session, error) {
	s := &Session{
		eng:                e,
		opts:               e.opts,
		ap:                 e.ap,
		sessionID:          newID(),
		observers:          eventObservers(e.opts.Plugins),
		stateless:          e.opts.Stateless,
		promptTransformers: promptTransformersOf(e.opts.Plugins),
		sessionObservers:   sessionLifecycleObserversOf(e.opts.Plugins),
		eventTransformers:  eventTransformersOf(e.opts.Plugins),
	}
	if e.opts.ThreadID != "" {
		s.sessionID = e.opts.ThreadID // rehydration: rekey onto the prior identity
	}
	if seed := e.opts.SeedTranscript; len(seed) > 0 {
		s.history = append([]messages.Message(nil), seed...)
	}
	s.closeOnce = sync.OnceFunc(func() {
		s.mu.Lock()
		s.closed = true
		cancel, done := s.turnCancel, s.turnDone
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if done != nil {
			<-done
		}
		s.endSession()
		// The one-shot forms (Query, NewSession) own their engine: closing
		// the session releases the assembly too. Sessions opened on a
		// host-owned Engine leave that to Engine.Close.
		if s.ownEngine {
			_ = s.eng.Close()
		}
	})
	if fb, err := e.ap.Agent.RunSessionStart(ctx); err == nil && fb != "" {
		e.log.Info().Str("feedback", fb).Msg("session-start hook feedback")
	}
	// SessionLifecycleObservers: SessionStart's Go twin, fired right after
	// the shell hooks (see plugin.go).
	for _, o := range s.sessionObservers {
		o.SessionStarted(ctx)
	}
	return s, nil
}

// Session is one conversational session on an Engine's assembly: the
// transcript carries between turns, the parts stay shared. Ask returns one
// event stream per turn, ending with exactly one EventResult. Close cancels
// any in-flight turn and runs the session-end hooks; the engine's assembly
// is released by Engine.Close (or by Close here, for the one-shot forms).
type Session struct {
	eng       *Engine
	opts      Options
	ap        *agentbuild.App
	sessionID string
	// origin carries the BindSession binding (nil for plain sessions):
	// turns stamp its attribution onto the run ctx.
	origin    *SessionOrigin
	observers []EventPlugin
	// promptTransformers are the UserPromptSubmit Go twins (plugin.go):
	// they rewrite the turn's prompt before the shell hook's prepend.
	promptTransformers []PromptTransformer
	// sessionObservers are the SessionStart/SessionEnd Go twins (plugin.go).
	sessionObservers []SessionLifecycleObserver
	// eventTransformers rewrite, filter, or inject the turn's run events
	// ahead of every consumer (plugin.go): the chain runs before both the
	// observer fan-out and the Events channel delivery.
	eventTransformers []EventTransformer

	mu         sync.Mutex
	history    []messages.Message // next turn's input (system stripped)
	stateless  bool               // each turn sees only its own prompt (WithStatelessTurns)
	park       *deferredPark      // the parked pause (deferred interrupts)
	turnEvents chan Event         // the open turn's channel (event lane for the park)
	turnCount  int                // 1-based ordinal of the next/running turn
	busy       bool
	closed     bool
	turnCancel context.CancelFunc
	turnDone   chan struct{}

	// oneShot marks the Query form: the session ends with its single turn
	// (session-end hooks run after the result event, not at Close).
	oneShot bool
	// ownEngine marks the forms that built their engine for one session
	// (Query, NewSession): closing the session releases the assembly.
	ownEngine bool

	events    <-chan Event // one-shot view, set by Query
	endOnce   sync.Once    // session-end hooks run exactly once
	closeOnce func()
}

// NewSession assembles a dedicated engine and starts one session on it —
// the one-conversation convenience: Close releases the assembly too. For
// many conversations over one set of parts, build an Engine with New and
// open sessions on it.
func NewSession(ctx context.Context, opts ...Option) (*Session, error) {
	e, err := New(ctx, opts...)
	if err != nil {
		return nil, err
	}
	s, err := e.Session(ctx)
	if err != nil {
		_ = e.Close()
		return nil, err
	}
	s.ownEngine = true
	return s, nil
}

// Query starts one headless agent run and returns its session. The caller
// must drain Events (or call Close) to avoid leaking the run goroutine.
// Query is a one-shot engine: New plus one session plus a single Ask — the
// assembly is released when the session closes. Repeated queries should
// share an Engine instead.
func Query(ctx context.Context, prompt string, opts ...Option) (*Session, error) {
	s, err := NewSession(ctx, opts...)
	if err != nil {
		return nil, err
	}
	s.oneShot = true
	evs, err := s.Ask(ctx, prompt)
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	s.events = evs
	return s, nil
}

// Events returns the single turn's event stream (the Query form). Sessions
// created with NewSession stream per-turn channels from Ask instead.
func (s *Session) Events() <-chan Event { return s.events }

// Ask runs one conversational turn and returns its event stream, which ends
// with exactly one EventResult and then closes. The turn's transcript feeds
// the next Ask. Turn options override the assembly for exactly this turn
// (the ctx-bearing interrupt handler above all). Only one turn may stream
// at a time; a second Ask while one is in flight returns ErrAskInProgress.
func (s *Session) Ask(ctx context.Context, prompt string, opts ...TurnOption) (<-chan Event, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrSessionClosed
	}
	if s.busy {
		s.mu.Unlock()
		return nil, ErrAskInProgress
	}
	s.busy = true
	s.mu.Unlock()

	var tc turnConfig
	for _, opt := range opts {
		opt(&tc)
	}
	runCtx, cancel := context.WithCancel(ctx)
	events := make(chan Event, 64)
	done := make(chan struct{})
	s.mu.Lock()
	s.turnCancel, s.turnDone = cancel, done
	s.turnEvents = events
	s.mu.Unlock()
	go s.turn(runCtx, cancel, done, events, prompt, tc)
	return events, nil
}

// TurnOption mutates one turn's configuration (Ask's variadic form).
type TurnOption func(*turnConfig)

type turnConfig struct {
	interruptHandler InterruptHandler // overrides Options.Interrupts for this turn
	resumeValue      *any             // set by ResumeFromCheckpoint: continue the thread's paused run instead of a fresh turn
}

// WithTurnInterruptHandler overrides the pause handler for exactly one
// turn — the ctx-bearing per-turn contract (Corpit's scheduler shape).
func WithTurnInterruptHandler(h InterruptHandler) TurnOption {
	return func(tc *turnConfig) { tc.interruptHandler = h }
}

// CancelTurn cancels the in-flight turn WITHOUT ending the session: no
// session-end hooks run, further Asks work, and the cancelled turn
// flushes a best-effort EventResult (subtype "cancelled"). Safe when no
// turn is in flight (no-op).
func (s *Session) CancelTurn() {
	s.mu.Lock()
	cancel := s.turnCancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// ID returns the session's stable thread identity: the runner pins its
// checkpoint thread to this id, so checkpoint state and rehydration key
// on one identity.
func (s *Session) ID() string { return s.sessionID }

// Transcript returns the session's accumulated transcript in the public
// message shape (assistant + tool results; the system prompt is not
// carried). Exportable and re-seedable via WithTranscript on a fresh
// session.
func (s *Session) Transcript() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Message, 0, len(s.history))
	for _, m := range s.history {
		if m.Role == messages.RoleAI || m.Role == messages.RoleTool || m.Role == messages.RoleHuman {
			out = append(out, *messageFrom(m))
		}
	}
	return out
}

// Close cancels any in-flight turn, runs the session-end hooks (unless the
// one-shot form already did), and releases all resources. Safe to call more
// than once.
func (s *Session) Close() error {
	if s.closeOnce != nil {
		s.closeOnce()
	}
	return nil
}

// turn drives the runner for one ask, converting stream chunks into events.
// It mirrors the CLI's one-shot path (cmd/woca/main.go run, the opts.Prompt
// branch): submit hooks prepend feedback, turns count tool messages + 1,
// the result event mirrors sdkout.Final (with per-turn usage, not the
// session cumulative totals).
func (s *Session) turn(ctx context.Context, cancel context.CancelFunc, done chan struct{}, events chan Event, prompt string, tc turnConfig) {
	defer close(done)
	defer close(events)
	defer func() {
		cancel()
		s.mu.Lock()
		s.busy = false
		s.turnCancel, s.turnDone = nil, nil
		s.turnEvents = nil
		s.park = nil
		s.mu.Unlock()
	}()

	a := s.ap.Agent
	runID := newID()
	// Tag every span the run records (chat/invoke_tool/...) with the
	// session/run identity, so an installed TelemetrySink — e.g. the
	// Langfuse exporter — can group spans per run.
	ctx = tracing.WithRun(ctx, runID, s.sessionID)
	if s.origin != nil {
		// A bound session's turns carry the spawning run/call attribution
		// (BindSession): undo, the command ledger, and tenant propagation
		// follow it instead of treating the session as unrelated.
		ctx = agent.WithCallOrigin(ctx, s.origin.CallID, s.origin.RunID)
	}
	// The host prompt seam reads the turn ordinal off the run ctx (spec
	// §3): sessions number their turns 1-based.
	s.mu.Lock()
	s.turnCount++
	ctx = agent.WithPromptTurn(ctx, s.turnCount)
	s.mu.Unlock()
	// The tool lifecycle lane (spec §4.3): the agent's tools node observes
	// into the event channel; the same events feed the EventPlugin lane —
	// both through the transformer seam, so every consumer sees one
	// post-transform fact (applyEventTransformers, plugin.go). A
	// transformed tool event without a Tool payload skips the channel
	// send but still reaches the observers.
	deliverToolEvent := func(out RunEvent) {
		if out.Tool != nil {
			typ := EventToolEnd
			if out.Tool.Phase == agent.ToolPhaseStart {
				typ = EventToolStart
			}
			send(ctx, events, Event{Type: typ, Tool: out.Tool})
		}
		if len(s.observers) > 0 {
			dispatchRunEvent(context.WithoutCancel(ctx), s.observers, out)
		}
	}
	ctx = agent.WithToolObserver(ctx, func(te agent.ToolEvent) {
		s.applyEventTransformers(ctx, RunEvent{
			Kind: RunEventTool, SessionID: s.sessionID, RunID: runID, Tool: &te, At: time.Now(),
		}, deliverToolEvent)
	})
	// The host event lane (spec §4.4): host tools Emit customs through the
	// turn-scoped sink found on their invoke ctx.
	ctx = WithEventSink(ctx, turnSink{ctx: ctx, events: events})
	// The delta lane (spec §4.2): with WithStreamDeltas, the tap wrapper
	// reads this lane off the run ctx and forwards increments.
	if s.opts.StreamDeltas {
		ctx = withDeltaLane(ctx, &deltaLane{emit: func(d Delta) {
			typ := EventModelDelta
			if d.BlockType == BlockThinking {
				typ = EventReasoningDelta
			}
			send(ctx, events, Event{Type: typ, Delta: &d})
		}})
	}
	// run_start has no Events channel counterpart (the prompt is not a
	// channel payload): its seam delivery is the observer fan-out alone,
	// still post-transform like every other event.
	dispatchStartEvent := func(out RunEvent) {
		dispatchRunEvent(ctx, s.observers, out)
	}
	s.applyEventTransformers(ctx, RunEvent{Kind: RunEventStart, SessionID: s.sessionID, RunID: runID, Prompt: prompt, At: time.Now()}, dispatchStartEvent)

	// The transcript lane: one message event passes the transformer seam
	// once; the channel Event and the observer RunEvent come from the same
	// post-transform fact (the wire type derives from the post-transform
	// Role). A transformed message without a Message payload skips the
	// channel send but still reaches the observers.
	deliverMessageEvent := func(out RunEvent) {
		if len(s.observers) > 0 {
			dispatchRunEvent(ctx, s.observers, out)
		}
		if out.Message == nil {
			return
		}
		typ := EventUser
		if out.Message.Role == "assistant" {
			typ = EventAssistant
		}
		send(ctx, events, Event{Type: typ, Message: out.Message})
	}

	render := func(chunk lggraph.StreamChunk) {
		if chunk.Mode != lggraph.StreamUpdates {
			return
		}
		updates, _ := chunk.Payload.(map[string]any)
		for _, nodeUpdate := range updates {
			state, _ := nodeUpdate.(map[string]any)
			for _, m := range agent.MessagesFrom(state) {
				switch m.Role {
				case messages.RoleAI:
					if m.Content == "" && len(m.ToolCalls) == 0 {
						continue
					}
					s.applyEventTransformers(ctx, RunEvent{
						Kind: RunEventMessage, SessionID: s.sessionID, RunID: runID, Message: messageFrom(m), At: time.Now(),
					}, deliverMessageEvent)
				case messages.RoleTool:
					s.applyEventTransformers(ctx, RunEvent{
						Kind: RunEventMessage, SessionID: s.sessionID, RunID: runID, Message: messageFrom(m), At: time.Now(),
					}, deliverMessageEvent)
				}
			}
		}
	}

	handler := s.opts.interruptHandler()
	if s.opts.Interrupts.Deferred {
		handler = s.deferredHandler()
	} else if tc.interruptHandler != nil {
		handler = interruptHandlerFor(tc.interruptHandler)
	}
	// The checkpoint thread pins to the session identity: ID() is the
	// rehydration key (spec §5.2).
	r := runner.New(a, handler, render).WithThreadID(s.sessionID)
	r.TokenBudget = s.opts.Limits.OutputTokenBudget
	r.WallClock = s.opts.Limits.WallClock
	r.IdleTimeout = s.opts.Limits.IdleTimeout

	// The prompt seam, skipped on resume exactly like its shell twin: Go
	// transformers (UserPromptSubmit's in-process twin — plugin.go) run
	// chained in registration order BEFORE the shell hook, so the hook's
	// stdout is prepended to the already-transformed prompt and both
	// compose. A transformer error surfaces as the turn's error — the
	// prompt never silently runs untransformed.
	var promptErr error
	if tc.resumeValue == nil {
		for _, tr := range s.promptTransformers {
			next, err := tr.TransformPrompt(ctx, prompt)
			if err != nil {
				promptErr = fmt.Errorf("engine: transform prompt: %w", err)
				break
			}
			prompt = next
		}
		if promptErr == nil {
			if fb, err := a.RunUserPromptSubmit(ctx, prompt); err == nil && fb != "" {
				prompt = fb + "\n" + prompt
			}
		}
	}

	s.mu.Lock()
	var hist []messages.Message
	if tc.resumeValue != nil {
		hist = nil // the paused run carries its own input in the checkpoint
	} else if s.stateless {
		// Stateless turns (Corpit's shape): every turn runs on its own
		// prompt alone — the session accumulates nothing.
		hist = []messages.Message{messages.Human(prompt)}
	} else {
		hist = make([]messages.Message, 0, len(s.history)+1)
		hist = append(hist, s.history...)
		hist = append(hist, messages.Human(prompt))
	}
	s.mu.Unlock()

	before := a.Usage()
	var result []messages.Message
	var runErr error
	switch {
	case tc.resumeValue != nil:
		result, runErr = r.RunResumed(ctx, *tc.resumeValue)
	case promptErr != nil:
		runErr = promptErr // the transformer rejected this prompt: fail the turn
	default:
		result, runErr = r.Run(ctx, hist)
	}
	delta := usageDelta(before, a.Usage())

	// The next turn's input history is this transcript minus the leading
	// system block (runner.Run takes history without the system prompt) —
	// the same strip the turn count uses.
	s.mu.Lock()
	stripped := stripSystem(result)
	if !s.stateless {
		s.history = stripped
	}
	s.mu.Unlock()

	// Turn count mirrors the CLI's stripSystem(result) + tool-message count:
	// tool messages plus one.
	turns := 1
	for _, m := range stripped {
		if m.Role == messages.RoleTool {
			turns++
		}
	}
	// The result envelope is built from the run error alone, before the
	// session-end hook runs — matching the CLI ordering (cmd/woca/main.go
	// run, the opts.Prompt branch), where sdkout.Final sees the run error and
	// RunSessionEnd only affects the process exit code afterwards.
	final := ResultEvent(result, delta, s.ap.Cfg.Model, turns, runErr)
	// The rounds cap surfaces as its own subtype — an error result (the
	// GraphRecursionError posture), distinguishable by subtype (spec §6.4).
	if _, isRecursion := errors.AsType[*lgtypes.GraphRecursionError](runErr); isRecursion {
		final.Result.Subtype = "max_rounds_reached"
	} else if _, incomplete := errors.AsType[*lcerrors.IncompleteStreamError](runErr); incomplete {
		// A provider stream that ended without a finish signal (fork v0.17.0,
		// #42321): the reply was cut mid-flight, so the turn errors instead
		// of silently persisting a truncated answer.
		final.Result.Subtype = "stream_interrupted"
	} else if errors.Is(runErr, context.Canceled) {
		// A cancelled turn (CancelTurn or the caller's ctx): its own
		// subtype, still an error result — it did not complete.
		final.Result.Subtype = "cancelled"
	} else if errors.Is(runErr, runner.ErrWallClockExceeded) {
		final.Result.Subtype = "wallclock_exceeded"
	} else if errors.Is(runErr, runner.ErrIdleTimeout) {
		final.Result.Subtype = "idle_timeout"
	}
	// The terminal envelope rides the same seam: a transformer that drops
	// run_end removes the channel's result event, and an injected extra
	// run_end streams an extra EventResult — the transformer owns the
	// stream it shapes (the channel still closes after the turn).
	deliverFinalEvent := func(out RunEvent) {
		if out.Result != nil {
			sendFinal(events, Event{Type: EventResult, Result: out.Result})
		}
		dispatchRunEvent(context.WithoutCancel(ctx), s.observers, out)
	}
	s.applyEventTransformers(ctx, RunEvent{
		Kind: RunEventEnd, SessionID: s.sessionID, RunID: runID, Result: final.Result, At: time.Now(),
	}, deliverFinalEvent)
	// The one-shot form ends its session with the turn, exactly like the
	// CLI's -p path; NewSession sessions end at Close.
	if s.oneShot {
		s.endSession()
		// The one-shot form also releases its dedicated engine's assembly
		// once the turn has fully finished: draining Events is then enough —
		// the host that never calls Close still leaks nothing.
		if s.ownEngine {
			_ = s.eng.Close()
		}
	}
}

// endSession runs the session-end hooks exactly once (after the single turn
// for the Query form, at Close otherwise). The SessionLifecycleObservers'
// SessionEnded arm (SessionEnd's Go twin) fires right after the shell hook
// on the same detached context.
func (s *Session) endSession() {
	s.endOnce.Do(func() {
		reason := "engine-session"
		if s.oneShot {
			reason = "oneshot"
		}
		ctx := context.WithoutCancel(context.Background())
		if err := s.ap.Agent.RunSessionEnd(ctx, reason); err != nil {
			s.eng.log.Error().Err(err).Msg("session-end hook failed")
		}
		for _, o := range s.sessionObservers {
			o.SessionEnded(ctx, reason)
		}
	})
}

// logFor builds the embedded agent's logger: silent by default (an embedded
// agent must not spam the host process), overridable per option.
func logFor(o Options) (zerolog.Logger, error) {
	w := o.Logging.Output
	if w == nil {
		w = io.Discard
	}
	level := o.Logging.Level
	if level == "" {
		level = "error"
	}
	lvl, err := logging.ParseLevel(level)
	if err != nil {
		return zerolog.Logger{}, err
	}
	return logging.NewConsole(w, lvl), nil
}

// usageDelta subtracts two cumulative snapshots into per-turn totals.
func usageDelta(before, after agent.UsageTotals) agent.UsageTotals {
	return agent.UsageTotals{
		Requests:         after.Requests - before.Requests,
		InputTokens:      after.InputTokens - before.InputTokens,
		OutputTokens:     after.OutputTokens - before.OutputTokens,
		TotalTokens:      after.TotalTokens - before.TotalTokens,
		CacheReadTokens:  after.CacheReadTokens - before.CacheReadTokens,
		CacheWriteTokens: after.CacheWriteTokens - before.CacheWriteTokens,
	}
}

// stripSystem drops the leading system messages from a transcript.
func stripSystem(ms []messages.Message) []messages.Message {
	for len(ms) > 0 && ms[0].Role == messages.RoleSystem {
		ms = ms[1:]
	}
	return ms
}

// send delivers an event unless the turn was cancelled.
func send(ctx context.Context, events chan Event, ev Event) {
	select {
	case events <- ev:
	case <-ctx.Done():
	}
}

// sendFinal delivers the terminal result event even after cancellation,
// dropping it only when the events buffer is already full.
func sendFinal(events chan Event, ev Event) {
	select {
	case events <- ev:
	default:
	}
}

// ── Deferred interrupts (spec §5.3) ─────────────────────────────────
//
// Deferred posture: the turn goroutine parks at each pause instead of
// calling a handler. The pause view lands on the Ask channel as
// EventInterrupt (the stream stays open), Resume delivers the answers,
// and the continuation + terminal result flow on the SAME channel.

// deferredPark is one parked pause: the card views and the channel the
// waiting handler blocks on.
type deferredPark struct {
	view  Interrupt
	cards []agent.PauseCard
	ch    chan []CardAnswer
}

// deferredHandler builds the parking handler: records the pause, streams
// the EventInterrupt, and blocks until Resume (or the turn ctx dies).
func (s *Session) deferredHandler() runner.InterruptHandler {
	return func(ctx context.Context, cards []agent.PauseCard) (any, error) {
		view := interruptFromCards(cards)
		park := &deferredPark{view: view, cards: cards, ch: make(chan []CardAnswer, 1)}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, ErrSessionClosed
		}
		s.park = park
		s.mu.Unlock()
		send(ctx, s.turnEvents, Event{Type: EventInterrupt, Interrupt: &view})
		select {
		case answers := <-park.ch:
			s.mu.Lock()
			s.park = nil
			s.mu.Unlock()
			return resumeValueFromAnswers(cards, answers), nil
		case <-ctx.Done():
			s.mu.Lock()
			s.park = nil
			s.mu.Unlock()
			return nil, ctx.Err()
		}
	}
}

// Resume answers the parked pause. The answers' keys must address the
// pending cards (each card's NS — PendingInterrupts carries them); the
// continuation and terminal result flow on the Ask channel that carried
// the EventInterrupt.
func (s *Session) Resume(ctx context.Context, answers ...CardAnswer) error {
	s.mu.Lock()
	park := s.park
	s.mu.Unlock()
	if park == nil {
		return fmt.Errorf("engine: no pending interrupt to resume")
	}
	valid := map[string]bool{}
	for _, c := range park.cards {
		valid[agent.CardKey(c)] = true
	}
	for _, a := range answers {
		if !valid[a.Key] {
			return fmt.Errorf("engine: resume answer key %q addresses no pending card", a.Key)
		}
	}
	select {
	case park.ch <- answers:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
