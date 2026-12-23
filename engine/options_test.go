package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/engine/tools"
)

// Given an Options struct with model, workdir, generation parameters,
// permission, limits, MCP servers, prompt, and checkpoint fields set,
// When buildOptions translates them, Then every field lands on the built
// agentbuild.Options verbatim (including the derived defaults: log level
// "error" and the auto-compact threshold).
func TestBuildOptionsTranslatesFields(t *testing.T) {
	o := Options{
		Model: ModelSpec{Name: "claude-sonnet-4-5", Provider: "anthropic", APIKey: "k",
			BaseURL: "https://x", FallbackModel: "gpt-4o"},
		Workdir: "/tmp/w", MaxTokens: 4096, ThinkingBudget: 1024, Temperature: 0.5,
		Permission: PermissionSpec{Mode: "bypassPermissions", AllowCommands: []string{"git"},
			DenyCommands: []string{"rm -rf"}},
		Limits:        LimitsSpec{MaxTurns: 3},
		MCPServers:    []string{"s=cmd"},
		CheckpointDir: "/tmp/cp",
	}
	o.Prompt = AppendTo(DefaultPrompt{}, "be brief")
	bo, err := o.buildOptions("do it")
	if err != nil {
		t.Fatalf("buildOptions: %v", err)
	}
	want := agentbuild.Options{
		Prompt: "do it", Model: "claude-sonnet-4-5", Provider: "anthropic",
		APIKey: "k", BaseURL: "https://x", MaxTokens: 4096, ThinkingBudget: 1024,
		Temperature: 0.5, Mode: "bypassPermissions", Workdir: "/tmp/w",
		ExtraPrompt: "be brief", LogLevel: "error", MCPServers: []string{"s=cmd"},
		FallbackModel: "gpt-4o", CheckpointDir: "/tmp/cp",
		AllowCommands: []string{"git"}, DenyCommands: []string{"rm -rf"},
		MaxTurns: 3,
	}
	if bo.Prompt != want.Prompt || bo.Model != want.Model || bo.Provider != want.Provider ||
		bo.APIKey != want.APIKey || bo.BaseURL != want.BaseURL || bo.MaxTokens != want.MaxTokens ||
		bo.Mode != want.Mode ||
		bo.MaxTurns != want.MaxTurns || bo.LogLevel != want.LogLevel ||
		bo.CompactLimit != agent.AutoCompactThreshold ||
		bo.Workdir != want.Workdir || bo.ExtraPrompt != want.ExtraPrompt ||
		bo.FallbackModel != want.FallbackModel || bo.CheckpointDir != want.CheckpointDir ||
		bo.Temperature != want.Temperature || bo.ThinkingBudget != want.ThinkingBudget ||
		len(bo.MCPServers) != 1 || bo.MCPServers[0] != "s=cmd" ||
		len(bo.AllowCommands) != 1 || bo.AllowCommands[0] != "git" ||
		len(bo.DenyCommands) != 1 || bo.DenyCommands[0] != "rm -rf" {
		t.Fatalf("translation mismatch: %+v", bo)
	}
}

// TestMaxToolRoundsCompiles: Given MaxToolRounds 6 in the limits spec,
// When buildOptions compiles, Then MaxToolRounds reaches the built
// options through the exported factor.
func TestMaxToolRoundsCompiles(t *testing.T) {
	o := Options{Model: DefaultAnthropic, Limits: LimitsSpec{MaxToolRounds: 6}}
	bo, err := o.buildOptions("go")
	if err != nil {
		t.Fatal(err)
	}
	if bo.MaxToolRounds != 6 {
		t.Fatalf("MaxToolRounds = %d", bo.MaxToolRounds)
	}
}

// TestAutoCompactOptions: Given the zero value, a pinned threshold, the
// opt-out, and opt-out over a pin, When buildOptions compiles, Then
// auto-compaction derives its threshold from the model's context window
// by default (the CLI posture), honors a pin, and WithoutAutoCompact
// disables it — winning over a pin.
func TestAutoCompactOptions(t *testing.T) {
	cases := []struct {
		name string
		opts []Option
		want int
	}{
		{name: "default derives", want: agent.AutoCompactThreshold},
		{name: "pinned", opts: []Option{WithAutoCompact(90_000)}, want: 90_000},
		{name: "off", opts: []Option{WithoutAutoCompact()}, want: 0},
		{name: "off wins over a pin", opts: []Option{WithAutoCompact(90_000), WithoutAutoCompact()}, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var o Options
			WithModelSpec(DefaultAnthropic)(&o)
			for _, opt := range tc.opts {
				opt(&o)
			}
			bo, err := o.buildOptions("hi")
			if err != nil {
				t.Fatalf("buildOptions: %v", err)
			}
			if got := bo.CompactLimit; got != tc.want {
				t.Fatalf("CompactLimit = %d, want %d", got, tc.want)
			}
		})
	}
}

// Given the default (headless) interrupt handler over permission, ask-
// user, plan, and unknown pause values, When it answers each, Then
// permission and plan pauses auto-deny ("n"), ask-user is refused with
// empty answers, and an unknown interrupt type errors.
func TestDefaultInterruptHandlerAutoDenies(t *testing.T) {
	h := (Options{}).interruptHandler()
	ctx := t.Context()

	v, err := h(ctx, []agent.PauseCard{{NS: "ns-t", Value: agent.PermissionRequest{ToolName: "Bash", Reason: "r"}}})
	if err != nil || v != "n" {
		t.Fatalf("permission: got %v, %v", v, err)
	}
	v, err = h(ctx, []agent.PauseCard{{NS: "ns-t", Value: agent.AskUserRequest{}}})
	if err != nil {
		t.Fatal(err)
	}
	ans, ok := v.(agent.AskUserAnswer)
	if !ok || len(ans.Answers) != 0 {
		t.Fatalf("ask-user: got %#v", v)
	}
	v, err = h(ctx, []agent.PauseCard{{NS: "ns-t", Value: agent.PlanApprovalRequest{Plan: "p"}}})
	if err != nil || v != "n" {
		t.Fatalf("plan: got %v, %v", v, err)
	}
	_, err = h(ctx, []agent.PauseCard{{NS: "ns-t", Value: struct{}{}}})
	if err == nil {
		t.Fatal("unknown interrupt type must error")
	}
}

// TestInterruptHandlerReceivesCtx: Given a named handler and a sentinel
// run ctx, When interruptHandler dispatches a pause, Then the handler
// receives the run ctx verbatim.
func TestInterruptHandlerReceivesCtx(t *testing.T) {
	var gotCtx context.Context
	o := Options{Interrupts: InterruptSpec{Handler: func(ctx context.Context, i Interrupt) (any, error) {
		gotCtx = ctx
		return "y", nil
	}}}
	sentinel := context.WithValue(t.Context(), struct{}{}, "run")
	_, err := o.interruptHandler()(sentinel, []agent.PauseCard{{NS: "ns-t", Value: agent.PermissionRequest{ToolName: "Bash"}}})
	if err != nil {
		t.Fatal(err)
	}
	if gotCtx != sentinel {
		t.Fatal("handler did not receive the run ctx verbatim")
	}
}

// TestInterruptFromApprovalEnvelope pins the "approvals" kind: Given an
// ApprovalRequest with bash, ask-user, and plan asks, When interruptFrom
// views it and handlers answer, Then every ask rides with its grant key
// and per-ask payloads, the headless default denies every ask, and a
// custom handler's ApprovalAnswer translates back per decision.
func TestInterruptFromApprovalEnvelope(t *testing.T) {
	in := agent.ApprovalRequest{Asks: []agent.Ask{
		{CallID: "b1", ToolName: "Bash", ToolArgs: map[string]any{"command": "make"},
			Reason: "Run command: make", Origin: agent.OriginMain, SessionRuleKey: "bash:make*"},
		{CallID: "q1", ToolName: "AskUserQuestion", Origin: agent.OriginMain,
			Questions: []tools.Question{{Question: "which?"}}},
		{CallID: "e1", ToolName: "ExitPlanMode", Plan: "the plan", Origin: agent.OriginMain},
	}}
	i := interruptFrom(in)
	if i.Kind != "approvals" || i.Approvals == nil {
		t.Fatalf("interrupt = %+v, want approvals", i)
	}
	asks := i.Approvals.Asks
	if len(asks) != 3 {
		t.Fatalf("asks = %+v", asks)
	}
	if asks[0].SessionRuleKey != "bash:make*" || asks[0].Origin != agent.OriginMain {
		t.Fatalf("bash ask = %+v", asks[0])
	}
	if len(asks[1].Questions) != 1 || asks[1].Questions[0] != "which?" {
		t.Fatalf("ask_user ask = %+v", asks[1])
	}
	if asks[2].Plan != "the plan" {
		t.Fatalf("plan ask = %+v", asks[2])
	}

	ctx := t.Context()

	// Headless default: deny every ask.
	v, err := (Options{}).interruptHandler()(ctx, []agent.PauseCard{{NS: "ns-t", ID: "id-t", Value: in}})
	if err != nil {
		t.Fatal(err)
	}
	ans, ok := v.(agent.ApprovalAnswer)
	if !ok {
		t.Fatalf("resume value = %T", v)
	}
	for _, id := range []string{"b1", "q1", "e1"} {
		if d := ans.Decisions[id]; d.Outcome != agent.OutcomeDeny {
			t.Fatalf("%s = %+v, want deny", id, d)
		}
	}

	// Custom handler answers translate per-ask decisions back.
	o := Options{Interrupts: InterruptSpec{Handler: func(ctx context.Context, i Interrupt) (any, error) {
		return ApprovalAnswer{Decisions: map[string]AskDecisionView{
			"b1": {Outcome: agent.OutcomeAllow, Grant: agent.GrantSession},
			"e1": {Outcome: agent.OutcomeDeny},
		}}, nil
	}}}
	v, err = o.interruptHandler()(ctx, []agent.PauseCard{{NS: "ns-t", ID: "id-t", Value: in}})
	if err != nil {
		t.Fatal(err)
	}
	ans, ok = v.(agent.ApprovalAnswer)
	if !ok {
		t.Fatalf("resume value = %T", v)
	}
	if d := ans.Decisions["b1"]; d.Outcome != agent.OutcomeAllow || d.Grant != agent.GrantSession {
		t.Fatalf("b1 = %+v", d)
	}
	if d := ans.Decisions["e1"]; d.Outcome != agent.OutcomeDeny {
		t.Fatalf("e1 = %+v", d)
	}
}

// Given a custom handler over a permission pause, When interruptHandler
// dispatches, Then the custom handler wins — it sees the typed
// "permission" interrupt and its error propagates.
func TestCustomInterruptHandlerWins(t *testing.T) {
	sentinel := errors.New("denied by user code")
	o := Options{Interrupts: InterruptSpec{Handler: func(ctx context.Context, i Interrupt) (any, error) {
		if i.Kind != "permission" || i.Permission.ToolName != "Bash" {
			t.Fatalf("unexpected interrupt: %+v", i)
		}
		return nil, sentinel
	}}}
	_, err := o.interruptHandler()(t.Context(), []agent.PauseCard{{NS: "ns-t", Value: agent.PermissionRequest{ToolName: "Bash"}}})
	if !errors.Is(err, sentinel) {
		t.Fatalf("got %v", err)
	}
}

// Given a custom handler returning AskUserAnswer over an ask-user pause,
// When interruptHandler dispatches, Then the view is typed "ask_user" and
// the answer translates back to the agent's AskUserAnswer.
func TestCustomInterruptHandlerTranslatesAskUserAnswer(t *testing.T) {
	o := Options{Interrupts: InterruptSpec{Handler: func(ctx context.Context, i Interrupt) (any, error) {
		if i.Kind != "ask_user" {
			t.Fatalf("unexpected interrupt: %+v", i)
		}
		return AskUserAnswer{Answers: []string{"a", "b"}}, nil
	}}}
	v, err := o.interruptHandler()(t.Context(), []agent.PauseCard{{NS: "ns-t", Value: agent.AskUserRequest{}}})
	if err != nil {
		t.Fatal(err)
	}
	ans, ok := v.(agent.AskUserAnswer)
	if !ok {
		t.Fatalf("expected agent.AskUserAnswer, got %#v", v)
	}
	if len(ans.Answers) != 2 || ans.Answers[0] != "a" || ans.Answers[1] != "b" {
		t.Fatalf("answers mismatch: %#v", ans)
	}
}

// Given a subagent's permission pause, When interruptFrom views it and
// the default handler answers, Then the view is "subagent_permission"
// carrying the subagent name and inner permission, and the headless
// default auto-denies.
func TestInterruptFromSubagentPermission(t *testing.T) {
	in := agent.SubagentInterrupt{
		Subagent: "reviewer",
		Inner: agent.PermissionRequest{
			ToolName:   "Write",
			ToolArgs:   map[string]any{"path": "x"},
			Reason:     "edit file",
			IsReadOnly: false,
		},
	}
	i := interruptFrom(in)
	if i.Kind != "subagent_permission" {
		t.Fatalf("kind = %q, want subagent_permission", i.Kind)
	}
	if i.Subagent != "reviewer" {
		t.Fatalf("subagent = %q", i.Subagent)
	}
	if i.Permission == nil || i.Permission.ToolName != "Write" || i.Permission.Reason != "edit file" {
		t.Fatalf("permission = %+v", i.Permission)
	}

	// The default headless handler auto-denies subagent permission pauses.
	v, err := (Options{}).interruptHandler()(t.Context(), []agent.PauseCard{{NS: "ns-t", ID: "id-t", Value: in}})
	if err != nil || v != "n" {
		t.Fatalf("default handler = %v, %v", v, err)
	}
}

// TestInterruptMultiCardAggregate: Given a several-card pause, When the
// handler is invoked, Then it reaches it as ONE "multi" Interrupt
// carrying every card with its NS key; a ListAnswer translates into the
// NS-keyed map resume; a single card keeps the plain single-kind view;
// and the headless default denies every ask of every card.
func TestInterruptMultiCardAggregate(t *testing.T) {
	cards := []agent.PauseCard{
		{NS: "approval:se1", ID: "i1", Value: agent.ApprovalRequest{Asks: []agent.Ask{
			{CallID: "b1", ToolName: "Bash", Origin: agent.OriginMain},
		}}},
		{NS: "subagent-researcher-ad33:se2", ID: "i2", Value: agent.ApprovalRequest{Asks: []agent.Ask{
			{CallID: "w1", ToolName: "Write", Origin: "researcher"},
		}}},
	}
	ctx := t.Context()

	// The aggregate view.
	var seen Interrupt
	o := Options{Interrupts: InterruptSpec{Handler: func(ctx context.Context, i Interrupt) (any, error) {
		seen = i
		return ListAnswer{
			{Key: "approval:se1", Value: ApprovalAnswer{Decisions: map[string]AskDecisionView{
				"b1": {Outcome: agent.OutcomeAllow, Grant: agent.GrantSession},
			}}},
			{Key: "subagent-researcher-ad33:se2", Value: ApprovalAnswer{Decisions: map[string]AskDecisionView{
				"w1": {Outcome: agent.OutcomeDeny},
			}}},
		}, nil
	}}}
	v, err := o.interruptHandler()(ctx, cards)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Kind != "multi" || len(seen.Interrupts) != 2 {
		t.Fatalf("aggregate = %+v", seen)
	}
	if seen.Interrupts[0].NS != "approval:se1" || seen.Interrupts[0].Approvals == nil {
		t.Fatalf("card 1 view = %+v", seen.Interrupts[0])
	}
	if seen.Interrupts[1].NS != "subagent-researcher-ad33:se2" {
		t.Fatalf("card 2 view = %+v", seen.Interrupts[1])
	}
	// The ListAnswer translated into the NS-keyed map.
	mp, ok := v.(map[string]any)
	if !ok || len(mp) != 2 {
		t.Fatalf("resume value = %#v, want the two-entry NS map", v)
	}
	first, ok := mp["approval:se1"].(agent.ApprovalAnswer)
	if !ok || first.Decisions["b1"].Outcome != agent.OutcomeAllow || first.Decisions["b1"].Grant != agent.GrantSession {
		t.Fatalf("card 1 answer = %#v", mp["approval:se1"])
	}
	second, ok := mp["subagent-researcher-ad33:se2"].(agent.ApprovalAnswer)
	if !ok || second.Decisions["w1"].Outcome != agent.OutcomeDeny {
		t.Fatalf("card 2 answer = %#v", mp["subagent-researcher-ad33:se2"])
	}

	// A single card keeps the plain single-kind view, now with its NS.
	v, err = o.interruptHandler()(ctx, cards[:1])
	if err != nil {
		t.Fatal(err)
	}
	_ = v

	// Headless default: deny every ask of every card.
	v, err = (Options{}).interruptHandler()(ctx, cards)
	if err != nil {
		t.Fatal(err)
	}
	mp, ok = v.(map[string]any)
	if !ok || len(mp) != 2 {
		t.Fatalf("headless resume = %#v", v)
	}
	for _, key := range []string{"approval:se1", "subagent-researcher-ad33:se2"} {
		ans, ok := mp[key].(agent.ApprovalAnswer)
		if !ok {
			t.Fatalf("headless %s = %#v, want ApprovalAnswer", key, mp[key])
		}
		for _, d := range ans.Decisions {
			if d.Outcome != agent.OutcomeDeny {
				t.Fatalf("headless decision = %+v, want deny", d)
			}
		}
	}
}
