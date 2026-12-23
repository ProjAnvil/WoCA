package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/core/runnables"

	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
)

// recordingGuard captures the calls it gates and replays fixed decisions.
type recordingGuard struct {
	before ToolDecision
	after  ToolPostDecision

	seenC []ToolCallInfo
	seenR []ToolResultInfo
}

func (g *recordingGuard) BeforeTool(_ context.Context, call ToolCallInfo) ToolDecision {
	g.seenC = append(g.seenC, call)
	return g.before
}

func (g *recordingGuard) AfterTool(_ context.Context, call ToolCallInfo, res ToolResultInfo) ToolPostDecision {
	g.seenR = append(g.seenR, res)
	return g.after
}

func toolLoopConfig(t *testing.T, model language.ChatModel, guards []ToolGuard) Config {
	t.Helper()
	return Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
		ToolGuards:     guards,
	}
}

func toolResultBy(out []messages.Message, id string) string {
	for _, m := range out {
		if m.Role == messages.RoleTool && m.ToolCallID == id {
			return m.Content
		}
	}
	return ""
}

// Given a ToolGuard whose BeforeTool denies with a reason,
// When the model calls a tool in bypass mode,
// Then the tool result carries the guard's deny reason and the guard saw
// the call.
func TestToolGuardDenies(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Bash", Args: map[string]any{"command": "echo hi"}},
			}},
			messages.AI("done"),
		),
	)
	g := &recordingGuard{before: DenyTool("not on my watch")}
	a, err := New(toolLoopConfig(t, model, []ToolGuard{g}))
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("run it")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := toolResultBy(out, "1"); !strings.Contains(got, "not on my watch") {
		t.Fatalf("tool result = %q, want the guard's deny reason", got)
	}
	if len(g.seenC) != 1 || g.seenC[0].Name != "Bash" {
		t.Fatalf("guard saw %+v", g.seenC)
	}
}

// TestToolGuardAsk: given a ToolGuard whose BeforeTool asks,
// When the model calls a tool in bypass mode and the run resumes with "y",
// Then the Ask verdict escalates to the permission prompt even in bypass —
// the guard explicitly defers to the human — and after approval the tool
// really runs.
func TestToolGuardAsk(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Bash", Args: map[string]any{"command": "echo hi"}},
			}},
			messages.AI("done"),
		),
	)
	g := &recordingGuard{before: AskTool()}
	a, err := New(toolLoopConfig(t, model, []ToolGuard{g}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Invoke(t.Context(), []messages.Message{messages.Human("run it")}, "t")
	ie := interruptFromError(t, err)
	req, ok := ie.Value.(ApprovalRequest)
	if !ok {
		t.Fatalf("interrupt value = %T (%v), want ApprovalRequest", ie.Value, ie.Value)
	}
	if len(req.Asks) != 1 || req.Asks[0].ToolName != "Bash" {
		t.Fatalf("interrupt asks = %+v, want one Bash ask", req.Asks)
	}
	out, err := a.Resume(t.Context(), "t", "y")
	if err != nil {
		t.Fatal(err)
	}
	if got := toolResultBy(out, "1"); strings.Contains(got, "hi\n") && !strings.Contains(got, "Error") {
		// the tool really ran after approval
	} else {
		t.Fatalf("tool result after approval = %q", got)
	}
}

// Given a ToolGuard that allows before and attaches feedback after,
// When the tool runs,
// Then the tool result carries the tool output plus the guard's audit note
// and the after-hook saw the result.
func TestToolGuardAfterToolFeedback(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Bash", Args: map[string]any{"command": "echo hi"}},
			}},
			messages.AI("done"),
		),
	)
	g := &recordingGuard{before: AllowTool(), after: ToolFeedback("audit note")}
	a, err := New(toolLoopConfig(t, model, []ToolGuard{g}))
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("run it")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	got := toolResultBy(out, "1")
	if !strings.Contains(got, "hi") || !strings.Contains(got, "audit note") {
		t.Fatalf("tool result = %q, want tool output plus guard feedback", got)
	}
	if len(g.seenR) != 1 || g.seenR[0].ID != "1" {
		t.Fatalf("guard after-tool saw %+v", g.seenR)
	}
}

// ---- ModelHook ----

// funcModelHook replays fixed results and records turns.
type funcModelHook struct {
	before BeforeModelResult
	after  *ModelReply

	turns []*ModelTurn
	reply *ModelReply
}

func (h *funcModelHook) BeforeModel(_ context.Context, turn *ModelTurn) BeforeModelResult {
	h.turns = append(h.turns, turn)
	return h.before
}

func (h *funcModelHook) AfterModel(_ context.Context, turn *ModelTurn, reply *ModelReply) *ModelReply {
	h.turns = append(h.turns, turn)
	h.reply = reply
	return h.after
}

// Given a ModelHook whose BeforeModel prepends context,
// When the run invokes the model,
// Then the injected context reaches the model request but never leaks into
// the persisted transcript, and the hook saw the turn's prompt.
func TestModelHookPrependContext(t *testing.T) {
	model := language.NewFakeChatModel(language.WithResponses(messages.AI("done")))
	rec := &recordingModel{FakeChatModel: model}
	h := &funcModelHook{before: BeforeModelResult{PrependContext: "quarterly revenue is up"}}
	a, err := New(Config{
		Model: rec, Registry: tools.NewRegistry(t.TempDir()),
		SystemPrompt: "test", PermissionMode: config.ModeBypass,
		ModelHooks: []ModelHook{h},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("summarize")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.seen) == 0 {
		t.Fatal("model was not called")
	}
	lastReq := rec.seen[len(rec.seen)-1]
	var injected bool
	for _, m := range lastReq {
		if m.Role == messages.RoleHuman && strings.Contains(m.Content, "quarterly revenue is up") {
			injected = true
		}
	}
	if !injected {
		t.Fatalf("request missing injected context: %+v", lastReq)
	}
	for _, m := range out {
		if strings.Contains(m.Content, "quarterly revenue is up") {
			t.Fatalf("injected context leaked into the persisted transcript: %+v", m)
		}
	}
	if len(h.turns) == 0 || h.turns[0].Prompt != "summarize" {
		t.Fatalf("model turn info = %+v", h.turns)
	}
}

// Given a ModelHook whose BeforeModel supplies a canned reply,
// When the run invokes,
// Then the model is never called (skipped) and the final message is the
// canned reply.
func TestModelHookSkipsCall(t *testing.T) {
	model := language.NewFakeChatModel(language.WithResponses(messages.AI("real reply")))
	rec := &recordingModel{FakeChatModel: model}
	h := &funcModelHook{before: BeforeModelResult{Reply: &ModelReply{Text: "canned reply"}}}
	a, err := New(Config{
		Model: rec, Registry: tools.NewRegistry(t.TempDir()),
		SystemPrompt: "test", PermissionMode: config.ModeBypass,
		ModelHooks: []ModelHook{h},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.seen) != 0 {
		t.Fatalf("model was called %d times, want 0 (skipped)", len(rec.seen))
	}
	if got := out[len(out)-1]; got.Role != messages.RoleAI || got.Content != "canned reply" {
		t.Fatalf("final message = %+v, want the canned reply", got)
	}
}

// Given a ModelHook whose AfterModel returns a replacement reply,
// When the run completes,
// Then the final message carries the replaced text while the hook saw the
// original reply.
func TestModelHookReplacesReply(t *testing.T) {
	model := language.NewFakeChatModel(language.WithResponses(messages.AI("original")))
	h := &funcModelHook{after: &ModelReply{Text: "replaced"}}
	a, err := New(Config{
		Model: model, Registry: tools.NewRegistry(t.TempDir()),
		SystemPrompt: "test", PermissionMode: config.ModeBypass,
		ModelHooks: []ModelHook{h},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := out[len(out)-1]; got.Content != "replaced" {
		t.Fatalf("final message = %+v, want the replaced text", got)
	}
	if h.reply == nil || h.reply.Text != "original" {
		t.Fatalf("AfterModel saw %+v, want the original reply", h.reply)
	}
}

// TestModelHookReplacementKeepsToolCalls: given an AfterModel replacement
// over a tool-calling round,
// When the run completes,
// Then AfterModel replaces only the reply TEXT — the model's tool intents
// are structural and survive (gate them with a ToolGuard instead): the tool
// ran and the final text is the replacement.
func TestModelHookReplacementKeepsToolCalls(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Bash", Args: map[string]any{"command": "echo hi"}},
			}},
			messages.AI("done"),
		),
	)
	h := &funcModelHook{after: &ModelReply{Text: "replaced preamble"}}
	a, err := New(Config{
		Model: model, Registry: tools.NewRegistry(t.TempDir()),
		SystemPrompt: "test", PermissionMode: config.ModeBypass,
		ModelHooks: []ModelHook{h},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("run it")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := toolResultBy(out, "1"); !strings.Contains(got, "hi") {
		t.Fatalf("tool result = %q, want the tool to have run", got)
	}
	if got := out[len(out)-1].Content; got != "replaced preamble" {
		t.Fatalf("final = %q, want the replaced text", got)
	}
}

// ---- ModelWrapper ----

// countingWrapper counts factory applications and Stream calls; its wrapped
// model forwards everything.
type countingWrapper struct {
	factories int
	streams   int
}

type countedModel struct {
	language.ChatModel
	w *countingWrapper
}

func (m *countedModel) Stream(ctx context.Context, in []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	m.w.streams++
	return m.ChatModel.Stream(ctx, in, opts...)
}

func (w *countingWrapper) WrapModel(m language.ChatModel) language.ChatModel {
	w.factories++
	return &countedModel{ChatModel: m, w: w}
}

// Given a counting ModelWrapper on a two-round (tool call + final) run,
// When the run completes,
// Then both model rounds pass the wrapper (2 streams) and the factory was
// applied.
func TestModelWrapperCountsRequests(t *testing.T) {
	fake := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Bash", Args: map[string]any{"command": "echo hi"}},
			}},
			messages.AI("done"),
		),
	)
	w := &countingWrapper{}
	a, err := New(Config{
		Model: fake, Registry: tools.NewRegistry(t.TempDir()),
		SystemPrompt: "test", PermissionMode: config.ModeBypass,
		ModelWrappers: []ModelWrapper{w},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("run it")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if out[len(out)-1].Content != "done" {
		t.Fatalf("final = %+v", out[len(out)-1])
	}
	// Two model rounds (tool call + final) must both pass the wrapper.
	if w.streams != 2 {
		t.Fatalf("wrapper saw %d streams, want 2", w.streams)
	}
	if w.factories == 0 {
		t.Fatal("wrapper factory never applied")
	}
}

// TestModelWrapperSurvivesSetModel: given a wrapper installed on one model
// and a SetModel swap to another,
// When runs before and after the swap complete,
// Then the factory is re-applied on every tool rebind so wrappers survive
// model swaps (the adapters' BindTools returns a bare bound copy that would
// otherwise drop them) — the swapped model answers through the wrapper.
func TestModelWrapperSurvivesSetModel(t *testing.T) {
	fake1 := language.NewFakeChatModel(language.WithResponses(messages.AI("from one")))
	fake2 := language.NewFakeChatModel(language.WithResponses(messages.AI("from two")))
	w := &countingWrapper{}
	a, err := New(Config{
		Model: fake1, Registry: tools.NewRegistry(t.TempDir()),
		SystemPrompt: "test", PermissionMode: config.ModeBypass,
		ModelWrappers: []ModelWrapper{w},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if out[len(out)-1].Content != "from one" {
		t.Fatalf("first final = %+v", out[len(out)-1])
	}
	if err := a.SetModel(fake2); err != nil {
		t.Fatal(err)
	}
	out, err = a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t2")
	if err != nil {
		t.Fatal(err)
	}
	if out[len(out)-1].Content != "from two" {
		t.Fatalf("second final = %+v, want the swapped model's reply", out[len(out)-1])
	}
	if w.streams < 2 || w.factories < 2 {
		t.Fatalf("after SetModel: streams=%d factories=%d, wrapper lost on rebind", w.streams, w.factories)
	}
}

// cacheWrapper short-circuits duplicate requests — the pattern that needs
// call-level wrap power (BeforeModel/AfterModel cannot serve a cached reply
// without calling the model).
type cacheWrapper struct {
	cache map[string]string
	inner int
}

type cachedModel struct {
	language.ChatModel
	w   *cacheWrapper
	key string
}

func (m *cachedModel) Stream(ctx context.Context, in []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	if reply, ok := m.w.cache[m.key]; ok {
		msg := messages.AI(reply)
		return runnables.NewSliceStream([]messages.Message{msg}), nil
	}
	m.w.inner++
	st, err := m.ChatModel.Stream(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	// Tee: remember the final text for the cache.
	tee := &teeStream{Stream: st, w: m.w, key: m.key}
	return tee, nil
}

type teeStream struct {
	runnables.Stream[messages.Message]
	w    *cacheWrapper
	key  string
	full strings.Builder
}

func (s *teeStream) Next(ctx context.Context) (messages.Message, bool, error) {
	msg, ok, err := s.Stream.Next(ctx)
	if ok && msg.Role == messages.RoleAI {
		s.full.WriteString(msg.Content)
	}
	if !ok || err != nil {
		if s.full.Len() > 0 {
			s.w.cache[s.key] = s.full.String()
		}
	}
	return msg, ok, err
}

func (w *cacheWrapper) WrapModel(m language.ChatModel) language.ChatModel {
	return &cachedModel{ChatModel: m, w: w}
}

// Given a caching ModelWrapper over two identical runs,
// When both runs complete,
// Then the second is served from the cache — the inner model is called once
// (call-level wrap power BeforeModel/AfterModel cannot serve without
// calling the model).
func TestModelWrapperCacheShortCircuit(t *testing.T) {
	fake := language.NewFakeChatModel(language.WithResponses(messages.AI("expensive answer")))
	w := &cacheWrapper{cache: map[string]string{}}
	a, err := New(Config{
		Model: fake, Registry: tools.NewRegistry(t.TempDir()),
		SystemPrompt: "test", PermissionMode: config.ModeBypass,
		ModelWrappers: []ModelWrapper{w},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("same question")}, fmt.Sprintf("t%d", i))
		if err != nil {
			t.Fatal(err)
		}
		if got := out[len(out)-1].Content; got != "expensive answer" {
			t.Fatalf("run %d final = %q", i, got)
		}
	}
	if w.inner != 1 {
		t.Fatalf("inner model called %d times, want 1 (second served from cache)", w.inner)
	}
}
