package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/console"
	"github.com/projanvil/woca/internal/wocadb"
)

// newBareModel builds a console-backed model without a model catalog (the
// picker's empty-catalog paths).
func newBareModel(t *testing.T) *Model {
	t.Helper()
	a := newFakeAgent(t, messages.AI("ok"))
	cfg := config.Config{Model: "m0"}
	c := console.New(console.Deps{Agent: a, Cfg: &cfg})
	m := New(a, nil, cfg)
	m.SetConsole(c)
	return m
}

// Given each overlayKind value, When String runs, Then it returns the
// stable label for every kind.
func TestOverlayKindString(t *testing.T) {
	cases := map[overlayKind]string{
		overlayReview:  "review",
		overlayPalette: "palette",
		overlayModels:  "models",
		overlayNone:    "none",
	}
	for k, want := range cases {
		if got := k.String(); got != want {
			t.Fatalf("overlayKind(%d).String() = %q, want %q", k, got, want)
		}
	}
}

// Given an open review overlay, When esc, q, ctrl+c, or ctrl+d is
// pressed, Then each chord closes the overlay.
func TestOverlayKeyCloseChords(t *testing.T) {
	for _, chord := range []string{"esc", "q", "ctrl+c", "ctrl+d"} {
		m, _ := newCatalogModel(t)
		m.openReview()
		mm, _ := m.Update(ctrlKey(chord))
		m = mm.(*Model)
		if m.overlay != overlayNone {
			t.Fatalf("%s must close the overlay", chord)
		}
	}
}

// Given each overlay kind open, an unknown kind, and no overlay, When the
// view renders, Then every known kind renders non-empty, the unknown kind
// renders nothing, and the base view returns.
func TestOverlayViewDispatch(t *testing.T) {
	m, _ := newCatalogModel(t)
	for _, open := range []func(){m.openReview, m.openPalette, m.openModels} {
		open()
		if v := m.View(); !strings.Contains(v, "\n") || v == "" {
			t.Fatalf("overlay view for %s rendered empty", m.overlay)
		}
		m.overlay = overlayNone
	}
	// An unknown kind renders nothing.
	m.overlay = overlayKind(99)
	if v := m.View(); v != "" {
		t.Fatalf("unknown overlay rendered %q", v)
	}
	m.overlay = overlayNone
	if v := m.View(); v == "" {
		t.Fatal("base view must render")
	}
}

// Given an open review over four blocks, When up/down, pgup/pgdown, { },
// enter/space, and unknown keys are pressed, Then the selection moves and
// clamps, pages jump by ten, braces jump between user prompts, enter and
// space toggle the fold, and unknown keys leave the overlay open.
func TestReviewKeyNavigation(t *testing.T) {
	m, _ := newCatalogModel(t)
	m.blocks = []block{
		{kind: blockUser, text: "p1"},
		{kind: blockAssistant, text: "a1"},
		{kind: blockUser, text: "p2"},
		{kind: blockAssistant, text: "a2"},
	}
	m.openReview()
	m.reviewSel = 3

	// up/down move the selection and clamp.
	m = press(m, key("up"))
	if m.reviewSel != 2 {
		t.Fatalf("up = %d", m.reviewSel)
	}
	m = press(m, key("down"))
	if m.reviewSel != 3 {
		t.Fatalf("down = %d", m.reviewSel)
	}
	m = press(m, key("down"))
	if m.reviewSel != 3 {
		t.Fatalf("down must clamp, got %d", m.reviewSel)
	}
	m = press(m, key("up"))
	m = press(m, key("up"))
	m = press(m, key("up"))
	if m.reviewSel != 0 {
		t.Fatalf("up must clamp, got %d", m.reviewSel)
	}
	// Page keys jump by ten and clamp both ends.
	m = press(m, ctrlKey("pgdown"))
	if m.reviewSel != 3 {
		t.Fatalf("pgdown = %d", m.reviewSel)
	}
	m = press(m, ctrlKey("pgup"))
	if m.reviewSel != 0 {
		t.Fatalf("pgup = %d", m.reviewSel)
	}
	// { } jump between user prompts.
	m.reviewSel = 3
	m = press(m, key("{"))
	if m.reviewSel != 2 {
		t.Fatalf("{ = %d, want the previous user block", m.reviewSel)
	}
	m = press(m, key("}"))
	if m.reviewSel != 2 {
		t.Fatalf("} from the user block must stay put, got %d", m.reviewSel)
	}
	// { before any user block stays put.
	m.reviewSel = 0
	m = press(m, key("{"))
	if m.reviewSel != 0 {
		t.Fatalf("{ at the top = %d", m.reviewSel)
	}
	// enter / space toggle the fold.
	folded := m.reviewFold(m.reviewSel)
	m = press(m, key("enter"))
	if m.reviewFold(m.reviewSel) == folded {
		t.Fatal("enter must toggle the fold")
	}
	m = press(m, key(" "))
	if m.reviewFold(m.reviewSel) != folded {
		t.Fatal("space must toggle back")
	}
	// Unknown keys fall through to the base handler (typing does nothing
	// harmful; the overlay stays open).
	mm, _ := m.Update(key("z"))
	m = mm.(*Model)
	if m.overlay != overlayReview {
		t.Fatal("unknown key must not close the review overlay")
	}
}

// Given an open palette, When the full key walk runs (down, backspace on
// an empty filter, a no-match filter, clearing, action entries, a command
// entry, and an out-of-range enter), Then walking clamps, filters reset
// the cursor and restore the list, actions open review/models/sidebar,
// /help dispatches through the console, and bad enters are no-ops.
func TestPaletteKeyFullWalk(t *testing.T) {
	m, _ := newCatalogModel(t)
	m.openPalette()
	entries := m.paletteFiltered()
	if len(entries) == 0 {
		t.Fatal("palette must list actions and commands")
	}

	// down walks and clamps; backspace on an empty filter is a no-op.
	m = press(m, key("down"))
	if m.paletteSel != 1 {
		t.Fatalf("down = %d", m.paletteSel)
	}
	m = press(m, key("backspace"))
	if m.paletteFilter != "" || m.paletteSel != 1 {
		t.Fatalf("backspace on empty filter moved state: filter=%q sel=%d", m.paletteFilter, m.paletteSel)
	}
	// Typing filters (no match resets the cursor).
	for _, r := range "zzz" {
		m = press(m, key(string(r)))
	}
	// No entries match: enter is a safe no-op.
	mm, cmd := m.Update(key("enter"))
	m = mm.(*Model)
	if m.overlay != overlayPalette || cmd != nil {
		t.Fatalf("enter with no matches must stay put: overlay=%v cmd=%v", m.overlay, cmd)
	}
	// Clearing the filter with backspace restores the list.
	for range 3 {
		m = press(m, key("backspace"))
	}
	if len(m.paletteFiltered()) != len(entries) {
		t.Fatalf("filter clear = %d entries, want %d", len(m.paletteFiltered()), len(entries))
	}
	// The action entries route to their surfaces.
	idx := func(name string) int {
		for i, e := range m.paletteFiltered() {
			if e.name == name {
				return i
			}
		}
		return -1
	}
	if i := idx("review transcript"); i >= 0 {
		m.paletteSel = i
		mm, _ := m.Update(key("enter"))
		m = mm.(*Model)
		if m.overlay != overlayReview {
			t.Fatal("palette must open the review overlay")
		}
	}
	m.openPalette()
	if i := idx("switch model"); i >= 0 {
		m.paletteSel = i
		mm, _ := m.Update(key("enter"))
		m = mm.(*Model)
		if m.overlay != overlayModels {
			t.Fatal("palette must open the model picker")
		}
	}
	m.openPalette()
	if i := idx("session sidebar"); i >= 0 {
		m.paletteSel = i
		mm, _ := m.Update(key("enter"))
		m = mm.(*Model)
		if !m.sideFocus {
			t.Fatal("palette must focus the sidebar")
		}
	}
	// The sidebar action on an already-focused sidebar keeps it.
	m.openPalette()
	m.sideFocus = true
	if i := idx("session sidebar"); i >= 0 {
		m.paletteSel = i
		mm, _ := m.Update(key("enter"))
		m = mm.(*Model)
		if !m.sideFocus {
			t.Fatal("sidebar action must keep the focus")
		}
	}
	// A command entry dispatches through the console (/help prints).
	m.openPalette()
	if i := idx("/help"); i >= 0 {
		m.paletteSel = i
		mm, _ := m.Update(key("enter"))
		m = mm.(*Model)
		if m.overlay != overlayNone {
			t.Fatal("command entry must close the palette")
		}
		m.flush()
		if !strings.Contains(strings.Join(m.lines, "\n"), "Commands:") {
			t.Fatalf("/help did not run:\n%s", strings.Join(m.lines, "\n"))
		}
	}
	// Enter past the end of the list is a safe no-op.
	m.openPalette()
	m.paletteSel = len(m.paletteFiltered()) + 3
	mm, cmd = m.Update(key("enter"))
	if m.overlay != overlayPalette || cmd != nil {
		t.Fatal("out-of-range enter must be a no-op")
	}
}

// Given an open palette and a filter matching nothing, When paletteView
// renders, Then it lists its entries, shows the empty marker for the
// no-match filter, and clamps the cursor.
func TestPaletteViewRenders(t *testing.T) {
	m, _ := newCatalogModel(t)
	m.openPalette()
	v := m.paletteView()
	if !strings.Contains(v, "command palette") || !strings.Contains(v, "review transcript") {
		t.Fatalf("palette view missing entries:\n%s", v)
	}
	// A filter matching nothing renders the empty marker; the cursor clamps.
	m.paletteFilter = "zzzz"
	m.paletteSel = 5
	v = m.paletteView()
	if !strings.Contains(v, "no matching commands") {
		t.Fatalf("empty marker missing:\n%s", v)
	}
}

// Given a two-preset catalog picker, When the keys walk (down/up,
// filtering, clearing, enter on an entry, enter on an empty catalog),
// Then the selection moves, the filter narrows and restores, enter
// switches models through the console, and the empty-catalog enter is a
// no-op.
func TestModelsKeyFullWalk(t *testing.T) {
	m, _ := newCatalogModel(t,
		wocadb.ModelPreset{ID: "p1", Name: "Fast", Provider: "anthropic", Model: "m-fast"},
		wocadb.ModelPreset{ID: "p2", Name: "Big", Provider: "openai", Model: "m-big"},
	)
	m.openModels()

	m = press(m, key("down"))
	if m.modelsSel != 1 {
		t.Fatalf("down = %d", m.modelsSel)
	}
	m = press(m, key("up"))
	if m.modelsSel != 0 {
		t.Fatalf("up = %d", m.modelsSel)
	}
	// Filtering narrows and resets the cursor.
	for _, r := range "bi" {
		m = press(m, key(string(r)))
	}
	if got := m.modelsFiltered(); len(got) != 1 || got[0].Model != "m-big" {
		t.Fatalf("filtered = %+v", got)
	}
	m = press(m, key("backspace"))
	m = press(m, key("backspace"))
	if len(m.modelsFiltered()) != 2 {
		t.Fatalf("filter clear = %+v", m.modelsFiltered())
	}
	// Enter dispatches /model <id> through the console (factory accepts it).
	m.modelsSel = 1
	mm, _ := m.Update(key("enter"))
	m = mm.(*Model)
	if m.overlay != overlayNone {
		t.Fatal("enter must close the picker")
	}
	m.flush()
	if !strings.Contains(strings.Join(m.lines, "\n"), "model switched to m-big") {
		t.Fatalf("model switch did not run:\n%s", strings.Join(m.lines, "\n"))
	}
	if m.console.Cfg().Model != "m-big" {
		t.Fatalf("cfg model = %q", m.console.Cfg().Model)
	}
	// Enter with an empty catalog is a safe no-op.
	empty := newBareModel(t)
	empty.openModels()
	mm, cmd := empty.Update(key("enter"))
	empty = mm.(*Model)
	if empty.overlay != overlayModels || cmd != nil {
		t.Fatal("empty-catalog enter must be a no-op")
	}
}

// Given a picker whose catalog holds the current model and an empty
// picker, When modelsView renders, Then the current row carries the *
// marker and the empty catalog shows its marker.
func TestModelsViewRenders(t *testing.T) {
	m, _ := newCatalogModel(t,
		wocadb.ModelPreset{ID: "p1", Name: "Fast", Provider: "anthropic", Model: "old-model"},
	)
	m.openModels()
	v := m.modelsView()
	if !strings.Contains(v, "* ") || !strings.Contains(v, "Fast") {
		t.Fatalf("current-model marker missing:\n%s", v)
	}
	// Empty catalog renders its marker.
	empty := newBareModel(t)
	empty.openModels()
	if v := empty.modelsView(); !strings.Contains(v, "no matching models") {
		t.Fatalf("empty marker missing:\n%s", v)
	}
}

// Given an empty needle, an over-long needle, and a scattered subsequence,
// When fuzzyMatch runs, Then empty matches everything, the over-long
// needle does not match, and the subsequence does.
func TestFuzzyMatchEdges(t *testing.T) {
	if !fuzzyMatch("anything", "") {
		t.Fatal("empty needle matches everything")
	}
	if fuzzyMatch("abc", "abd") {
		t.Fatal("needle longer than a matching subsequence must not match")
	}
	if !fuzzyMatch("review transcript", "rwtr") {
		t.Fatal("subsequence must match")
	}
}

// --- ask.go decision branches ---

// Given a zero-ask approval envelope and a zero-question ask, When the
// interrupt begins, Then both self-resolve immediately instead of parking
// the model on an unanswerable prompt.
func TestPendingBeginEmptyBatchesSelfResolve(t *testing.T) {
	// An approval envelope with zero asks resolves immediately (so the
	// model never parks on an unanswerable interrupt).
	m := New(nil, nil, configStub())
	answerCh := make(chan any, 1)
	m.ch = make(chan tea.Msg, 1)
	m.Update(interruptMsg{value: agent.ApprovalRequest{}, answerCh: answerCh})
	select {
	case ans := <-answerCh:
		if _, ok := ans.(agent.ApprovalAnswer); !ok {
			t.Fatalf("answer = %#v", ans)
		}
	default:
		t.Fatal("empty envelope must self-resolve")
	}
	if m.pending != nil {
		t.Fatal("pending must clear")
	}

	// An AskUserQuestion with zero questions resolves immediately.
	m2 := New(nil, nil, configStub())
	answerCh2 := make(chan any, 1)
	m2.ch = make(chan tea.Msg, 1)
	m2.Update(interruptMsg{value: agent.AskUserRequest{}, answerCh: answerCh2})
	select {
	case ans := <-answerCh2:
		if _, ok := ans.(agent.AskUserAnswer); !ok {
			t.Fatalf("answer = %#v", ans)
		}
	default:
		t.Fatal("empty ask must self-resolve")
	}
	if m2.pending != nil {
		t.Fatal("pending must clear")
	}
}

// Given an envelope ask that is a question-less AskUserQuestion, When the
// envelope begins, Then the ask auto-allows and the envelope resolves.
func TestApprovalEnvelopeAskUserAutoAllow(t *testing.T) {
	// An envelope ask carrying an AskUserQuestion with zero questions
	// auto-allows and walks on.
	m := New(nil, nil, configStub())
	answerCh := make(chan any, 1)
	m.ch = make(chan tea.Msg, 1)
	m.Update(interruptMsg{value: agent.ApprovalRequest{Asks: []agent.Ask{{
		CallID: "c1", ToolName: "AskUserQuestion", Questions: nil,
	}}}, answerCh: answerCh})
	select {
	case ans := <-answerCh:
		apr, ok := ans.(agent.ApprovalAnswer)
		if !ok || apr.Decisions["c1"].Outcome != agent.OutcomeAllow {
			t.Fatalf("answer = %#v", ans)
		}
	default:
		t.Fatal("question-less ask must auto-allow")
	}
}

// Given a one-ask envelope, When left, tab, shift+tab, enter, and Y run,
// Then the highlight defaults to deny, left and tab reach allow,
// shift+tab returns to deny, enter executes the highlight, and Y allows.
func TestApprovalEnvelopeLeftRightEnter(t *testing.T) {
	m, answerCh := newPendingModel(t, agent.ApprovalRequest{Asks: []agent.Ask{{
		CallID: "c1", ToolName: "Bash", Reason: "runs a shell",
	}}})
	// The highlight defaults to deny; left moves to allow, enter allows.
	m = press(m, key("left"))
	if m.decSel != 0 {
		t.Fatalf("left = %d, want allow", m.decSel)
	}
	m = press(m, key("enter"))
	if ans := <-answerCh; ans.(agent.ApprovalAnswer).Decisions["c1"].Outcome != agent.OutcomeAllow {
		t.Fatalf("enter on allow denied: %#v", ans)
	}

	// Right on the default (deny) keeps deny; n and esc deny too.
	m2, ch2 := newPendingModel(t, agent.ApprovalRequest{Asks: []agent.Ask{{
		CallID: "c1", ToolName: "Bash", Reason: "runs a shell",
	}}})
	m2 = press(m2, key("tab")) // right: deny -> allow
	if m2.decSel != 0 {
		t.Fatalf("tab = %d", m2.decSel)
	}
	m2 = press(m2, key("shift+tab")) // left: allow -> deny
	if m2.decSel != 1 {
		t.Fatalf("shift+tab = %d", m2.decSel)
	}
	m2 = press(m2, key("enter"))
	if ans := <-ch2; ans.(agent.ApprovalAnswer).Decisions["c1"].Outcome != agent.OutcomeDeny {
		t.Fatalf("enter on deny allowed: %#v", ans)
	}

	m3, ch3 := newPendingModel(t, agent.ApprovalRequest{Asks: []agent.Ask{{
		CallID: "c1", ToolName: "Bash", Reason: "runs a shell",
	}}})
	m3 = press(m3, key("Y"))
	if ans := <-ch3; ans.(agent.ApprovalAnswer).Decisions["c1"].Outcome != agent.OutcomeAllow {
		t.Fatalf("Y must allow: %#v", ans)
	}
}

// Given a two-ask envelope, When ctrl+c aborts mid-walk, Then the model
// quits, every ask is denied, and pending clears.
func TestApprovalEnvelopeAbortDeniesRemaining(t *testing.T) {
	// ctrl+c mid-envelope denies the ask under the cursor and every ask
	// after it, resolving the whole envelope.
	m, answerCh := newPendingModel(t, agent.ApprovalRequest{Asks: []agent.Ask{
		{CallID: "c1", ToolName: "Bash", Reason: "one"},
		{CallID: "c2", ToolName: "Bash", Reason: "two"},
	}})
	mm, cmd := m.Update(ctrlKey("ctrl+c"))
	m = mm.(*Model)
	if !isQuitCmd(cmd) {
		t.Fatal("ctrl+c must quit")
	}
	ans := <-answerCh
	apr, ok := ans.(agent.ApprovalAnswer)
	if !ok || apr.Decisions["c1"].Outcome != agent.OutcomeDeny || apr.Decisions["c2"].Outcome != agent.OutcomeDeny {
		t.Fatalf("abort = %#v", ans)
	}
	if m.pending != nil {
		t.Fatal("pending must clear on abort")
	}
}

// Given an envelope ask with a free-text question then an options
// question, When the free text is typed, submitted with enter, and the
// rest aborted with esc, Then the ask allows with the typed answer and an
// empty answer for the aborted question.
func TestApprovalEnvelopeAskUserFreeTextAndAbort(t *testing.T) {
	// An envelope whose ask is a real AskUserQuestion: free-text answer,
	// then esc aborts remaining questions with empty answers.
	m, answerCh := newPendingModel(t, agent.ApprovalRequest{Asks: []agent.Ask{{
		CallID: "c1", ToolName: "AskUserQuestion", Questions: []tools.Question{
			{Question: "name?"}, // free text
			{Question: "pick?", Options: []tools.QuestionOption{{Label: "a"}, {Label: "b"}}},
		},
	}}})
	m = press(m, key("h"))
	m = press(m, key("i"))
	if m.input != "hi" {
		t.Fatalf("free text input = %q", m.input)
	}
	m = press(m, key("backspace"))
	if m.input != "h" {
		t.Fatalf("backspace = %q", m.input)
	}
	m = press(m, key("i"))
	m = press(m, key("enter")) // submit answer 1
	m = press(m, key("esc"))   // abort question 2 with an empty answer
	ans := <-answerCh
	apr := ans.(agent.ApprovalAnswer)
	dec := apr.Decisions["c1"]
	if dec.Outcome != agent.OutcomeAllow || len(dec.Answers) != 2 || dec.Answers[0] != "hi" || dec.Answers[1] != "" {
		t.Fatalf("decisions = %#v", dec)
	}
}

// Given a multi-select question whose toggles cancel out, When enter
// submits, Then the highlighted option is the fallback answer.
func TestApprovalEnvelopeMultiSelectPickDefaults(t *testing.T) {
	// Enter without toggling any pick falls back to the highlighted option.
	m, answerCh := newPendingModel(t, agent.ApprovalRequest{Asks: []agent.Ask{{
		CallID: "c1", ToolName: "AskUserQuestion", Questions: []tools.Question{
			{Question: "pick", MultiSelect: true, Options: []tools.QuestionOption{{Label: "a"}, {Label: "b"}}},
		},
	}}})
	m = press(m, key("down"))  // highlight b
	m = press(m, key("space")) // toggling in multi-select records the pick
	m = press(m, key("up"))
	m = press(m, key("space"))
	m = press(m, key("space")) // toggle back off
	m = press(m, key("enter"))
	ans := <-answerCh
	dec := ans.(agent.ApprovalAnswer).Decisions["c1"]
	if dec.Answers[0] != "b" {
		t.Fatalf("multi-select fallback = %#v", dec.Answers)
	}
}

// Given an envelope whose ask index is past the end, When pendingPrompt
// renders and keys arrive, Then the prompt falls back to "Continue?" and
// the keys do not resolve the interrupt.
func TestApprovalEnvelopePromptPastEndRendersContinue(t *testing.T) {
	m, _ := newPendingModel(t, agent.ApprovalRequest{Asks: []agent.Ask{{
		CallID: "c1", ToolName: "Bash", Reason: "runs a shell",
	}}})
	m.apprIdx = 5 // past the end
	if got := m.pendingPrompt(); got != "Continue?" {
		t.Fatalf("past-end prompt = %q", got)
	}
	// Keys while past the end are ignored (the interrupt stays parked).
	if model, _ := m.Update(key("y")); model.(*Model).pending == nil {
		t.Fatal("past-end key must not resolve")
	}
}

// Given an ExitPlanMode ask, When the card renders, Then the plan
// approval box shows with the plan text.
func TestApprovalEnvelopeExitPlanModePrompt(t *testing.T) {
	m, _ := newPendingModel(t, agent.ApprovalRequest{Asks: []agent.Ask{{
		CallID: "c1", ToolName: "ExitPlanMode", Plan: "do the thing",
	}}})
	if v := m.View(); !strings.Contains(v, "Approve this plan?") || !strings.Contains(v, "do the thing") {
		t.Fatalf("plan approval box missing:\n%s", v)
	}
}

// Given a multi-select question with a header and descriptions, a
// past-end index, and an options-less question, When askUserPrompt
// renders, Then it shows the (2/2) marker, header, picks, and
// descriptions, past-end shows "Continue?", and no options shows the
// free-text hint.
func TestAskUserPromptRenderVariants(t *testing.T) {
	m := New(nil, nil, configStub())
	// Header + multi-question marker + selected option + description.
	m.askIdx = 1
	m.askSel = 1
	m.askPicks = []bool{false, true}
	v := m.askUserPrompt([]tools.Question{
		{Question: "q1"},
		{Question: "pick", Header: "Choice", MultiSelect: true, Options: []tools.QuestionOption{
			{Label: "a"}, {Label: "b", Description: "second"},
		}},
	})
	for _, want := range []string{"(2/2)", "Choice: pick", "[x] b", "second", "[ ] a"} {
		if !strings.Contains(v, want) {
			t.Fatalf("prompt missing %q:\n%s", want, v)
		}
	}
	// Past the end renders the continue marker.
	if got := m.askUserPrompt(nil); got != "Continue?" {
		t.Fatalf("past-end = %q", got)
	}
	// No options renders the free-text hint.
	m.askIdx = 0
	v = m.askUserPrompt([]tools.Question{{Question: "free?"}})
	if !strings.Contains(v, "type your answer") {
		t.Fatalf("free-text hint missing:\n%s", v)
	}
}

// Given a pending free-text ask, When ctrl+d is pressed, Then the model
// quits and the batch aborts with no answers.
func TestAskKeyCtrlDQuitsAndAborts(t *testing.T) {
	m, answerCh := newPendingModel(t, agent.AskUserRequest{Questions: []tools.Question{
		{Question: "free?"},
	}})
	_, cmd := m.Update(ctrlKey("ctrl+d"))
	if !isQuitCmd(cmd) {
		t.Fatal("ctrl+d must quit")
	}
	if ans := <-answerCh; len(ans.(agent.AskUserAnswer).Answers) != 0 {
		t.Fatalf("abort answers = %#v", ans)
	}
}

// Given an ask batch whose index is past the end, When enter is pressed,
// Then askKey aborts the batch with no answers.
func TestAskAbortOnBareAskWithoutQuestions(t *testing.T) {
	// askKey with no current questions (askIdx past the end) aborts.
	m, answerCh := newPendingModel(t, agent.AskUserRequest{Questions: []tools.Question{
		{Question: "only one"},
	}})
	m.askIdx = 3
	mm, _ := m.Update(key("enter"))
	m = mm.(*Model)
	if m.pending != nil {
		t.Fatal("askKey past the end must abort the batch")
	}
	if ans := <-answerCh; len(ans.(agent.AskUserAnswer).Answers) != 0 {
		t.Fatalf("abort answers = %#v", ans)
	}
}

// Given a pending interrupt carrying an unknown value, When keys arrive,
// Then they are ignored and the interrupt stays parked.
func TestResolvePendingKeyUnknownValueIsNoop(t *testing.T) {
	m := New(nil, nil, configStub())
	answerCh := make(chan any, 1)
	m.pending = &interruptMsg{value: 42, answerCh: answerCh}
	m.pendingBegin()
	mm, _ := m.Update(key("y"))
	if mm.(*Model).pending == nil {
		t.Fatal("unknown interrupt value must ignore keys")
	}
}

// Given permission, plan, and subagent interrupts, When left/right move
// the highlight and enter, Y, and N execute, Then each kind resolves to
// the highlighted option (allow or deny).
func TestPermissionDecisionLeftRightEnter(t *testing.T) {
	m, answerCh := newPendingModel(t, agent.PermissionRequest{ToolName: "Bash", Reason: "runs a shell"})
	m = press(m, key("left")) // deny -> allow
	m = press(m, key("enter"))
	if ans := <-answerCh; ans != "y" {
		t.Fatalf("enter on allow = %v", ans)
	}
	m2, ch2 := newPendingModel(t, agent.PlanApprovalRequest{})
	m2 = press(m2, key("right"))     // deny -> allow
	m2 = press(m2, key("shift+tab")) // allow -> deny
	m2 = press(m2, key("enter"))
	if ans := <-ch2; ans != "n" {
		t.Fatalf("enter on deny = %v", ans)
	}
	// N denies a subagent interrupt like a plain permission.
	m3, ch3 := newPendingModel(t, agent.SubagentInterrupt{Subagent: "helper", Inner: agent.PermissionRequest{ToolName: "Bash", Reason: "r"}})
	m3 = press(m3, key("N"))
	if ans := <-ch3; ans != "n" {
		t.Fatalf("N = %v", ans)
	}
}
