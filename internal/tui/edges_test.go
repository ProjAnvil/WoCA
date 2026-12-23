package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/machinetag"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/session"
	"github.com/projanvil/woca/internal/wocadb"
)

// Long-tail interaction edges: store error paths, run interruption and
// steering guards, the external-editor hint, and status-bar rendering
// branches that only trigger on specific context shapes.

// Given a sidebar model, When switchSession gets an empty id, the active
// id, a disabled store, and a corrupt transcript, Then each is a no-op
// and the corrupt load surfaces a hint while keeping the conversation.
func TestSwitchSessionErrorPaths(t *testing.T) {
	m := newSidebarModel(t)

	// Guard rails: empty id, the active id, and a disabled store are no-ops.
	if cmd := m.switchSession(""); cmd != nil {
		t.Fatalf("empty id switched: %v", cmd)
	}
	if cmd := m.switchSession(m.sess.id); cmd != nil {
		t.Fatalf("active id switched: %v", cmd)
	}
	disabled := New(nil, nil, config.Config{})
	if cmd := disabled.switchSession("any"); cmd != nil {
		t.Fatalf("disabled store switched: %v", cmd)
	}

	// A corrupt transcript surfaces as a hint and keeps the conversation.
	if err := os.WriteFile(filepath.Join(m.sess.dir, "corrupt.jsonl"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := session.UpsertIndexEntry(m.sess.dir, session.Meta{ID: "corrupt", Workspace: m.cfg.WorkDir}); err != nil {
		t.Fatal(err)
	}
	m.history = []messages.Message{messages.Human("current")}
	if cmd := m.switchSession("corrupt"); cmd != nil || m.sess.id == "corrupt" {
		t.Fatalf("corrupt transcript must not switch (id=%q cmd=%v)", m.sess.id, cmd)
	}
	if m.hint == "" || !strings.Contains(m.hint, "load session") {
		t.Fatalf("corrupt transcript must explain itself: %q", m.hint)
	}
}

// Given a transcript path that is a directory and then an index path that
// is a directory, When saveActiveSession runs, Then the transcript
// failure surfaces a hint and records no index entry, and the index
// failure surfaces its own hint with the transcript still saved.
func TestSaveActiveSessionWriteFailures(t *testing.T) {
	// A transcript path that collides with a directory fails the save and
	// surfaces as a hint.
	m := newSidebarModel(t)
	m.history = []messages.Message{messages.Human("hello")}
	if err := os.Mkdir(filepath.Join(m.sess.dir, m.sess.id+".jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	m.saveActiveSession()
	if m.hint == "" || !strings.Contains(m.hint, "save session") {
		t.Fatalf("save failure must surface: %q", m.hint)
	}
	// Nothing landed in the index.
	if _, ok := session.ReadIndex(m.sess.dir)[m.sess.id]; ok {
		t.Fatal("failed save must not record an index entry")
	}

	// A transcript that saves but an index that cannot (index.json is a
	// directory) reports the index failure.
	m2 := newSidebarModel(t)
	m2.history = []messages.Message{messages.Human("hi")}
	if err := os.Mkdir(session.IndexFile(m2.sess.dir), 0o755); err != nil {
		t.Fatal(err)
	}
	m2.saveActiveSession()
	if m2.hint == "" || !strings.Contains(m2.hint, "save session index") {
		t.Fatalf("index failure must surface: %q", m2.hint)
	}
	// The transcript itself did save.
	if _, err := os.Stat(m2.sess.transcriptPath(m2.sess.id)); err != nil {
		t.Fatalf("transcript should have saved: %v", err)
	}
}

// Given an agent with one in-progress todo and history, When
// saveActiveSession runs, Then the todo sidecar is written with the
// active form preserved.
func TestTodosToSidecarMapping(t *testing.T) {
	m := newSidebarModel(t)
	// Drive a todo through the agent so the save exercises the mapping.
	if m.agent == nil {
		t.Fatal("sidebar model needs an agent")
	}
	m.agent.SetTodos([]tools.Todo{{Content: "a", Status: "in_progress", ActiveForm: "doing a"}})
	m.history = []messages.Message{messages.Human("x")}
	m.saveActiveSession()
	items, _, ok := session.ReadTodos(m.sess.dir, m.sess.id)
	if !ok || len(items) != 1 || items[0].ActiveForm != "doing a" {
		t.Fatalf("todos sidecar = %+v ok=%v", items, ok)
	}
}

// Given VISUAL and EDITOR unset, When openEditorCmd runs, Then no process
// starts and a $VISUAL hint renders.
func TestOpenEditorCmdHintsWithoutEditor(t *testing.T) {
	m := newSidebarModel(t)
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")
	if cmd := m.openEditorCmd(); cmd != nil {
		t.Fatalf("no editor must not start a process: %v", cmd)
	}
	if m.hint == "" || !strings.Contains(m.hint, "$VISUAL") {
		t.Fatalf("missing-editor hint = %q", m.hint)
	}
}

// Given a model with no console attached, When modelsList and openModels
// run, Then the list is nil and the picker renders the empty marker.
func TestModelsListWithoutConsole(t *testing.T) {
	m := New(nil, nil, configStub())
	if got := m.modelsList(); got != nil {
		t.Fatalf("modelsList without a console = %+v", got)
	}
	m.openModels()
	if v := m.View(); !strings.Contains(v, "no matching models") {
		t.Fatalf("picker without a catalog must render the empty marker:\n%s", v)
	}
}

// Given an idle model, a running model with pending steers, and a running
// model without a cancel function, When interrupt runs, Then idle does
// nothing, the running case cancels, flags resubmission, and renders its
// marker, and the missing cancel only marks intent.
func TestInterruptGuards(t *testing.T) {
	// Idle interrupt is a no-op (no cancel function to call).
	m := newSidebarModel(t)
	m.interrupt()
	if m.interrupting || len(m.lines) != 0 {
		t.Fatal("idle interrupt must do nothing")
	}
	// While running with steers pending, the interrupt marks resubmission.
	m.running = true
	cancelCalled := false
	m.cancelRun = func() { cancelCalled = true }
	m.pendingSteers = []string{"queued thought"}
	m.interrupt()
	if !cancelCalled || !m.interrupting || !m.resubmitSteersAfterInterrupt {
		t.Fatalf("interrupt state wrong: called=%v interrupting=%v resubmit=%v",
			cancelCalled, m.interrupting, m.resubmitSteersAfterInterrupt)
	}
	m.flush()
	if !strings.Contains(strings.Join(m.lines, "\n"), "interrupting") {
		t.Fatal("interrupt must render its marker")
	}
	// A running model without a cancel function still only marks intent.
	m2 := newSidebarModel(t)
	m2.running = true
	m2.cancelRun = nil
	m2.interrupt()
	if m2.interrupting {
		t.Fatal("no cancel function must not mark interrupting")
	}
}

// Given a model with a nil agent, When steer gets blank input and then
// real input, Then blank input queues nothing and real input queues the
// steer while clearing the input and cursor.
func TestSteerGuards(t *testing.T) {
	m := New(nil, nil, configStub()) // nil agent: the queue step is skipped
	m.input = "   "
	m.steer()
	if len(m.pendingSteers) != 0 {
		t.Fatal("blank input must not steer")
	}
	m.input = "real steer"
	m.steer()
	if len(m.pendingSteers) != 1 || m.input != "" || m.cursor != 0 {
		t.Fatalf("steer state wrong: %+v input=%q", m.pendingSteers, m.input)
	}
}

// Given an empty draft and then a half-typed one, When holdDraft and
// restoreDraft run, Then the empty draft is not held, the typed draft
// parks and returns with the cursor at its end, and restoring without a
// hold is a no-op.
func TestHoldAndRestoreDraft(t *testing.T) {
	m := New(nil, nil, configStub())
	// An empty draft is not held.
	m.holdDraft()
	if m.draftHeld {
		t.Fatal("empty draft must not be held")
	}
	// A typed draft parks and comes back with the cursor at its end.
	m.input = "half-typed"
	m.cursor = 5
	m.holdDraft()
	if !m.draftHeld || m.input != "" || m.draft != "half-typed" {
		t.Fatalf("hold state wrong: held=%v input=%q draft=%q", m.draftHeld, m.input, m.draft)
	}
	m.restoreDraft()
	if m.draftHeld || m.input != "half-typed" || m.cursor != len("half-typed") {
		t.Fatalf("restore state wrong: input=%q cursor=%d", m.input, m.cursor)
	}
	// Restoring without a hold is a no-op.
	m.restoreDraft()
	if m.input != "half-typed" {
		t.Fatalf("double restore clobbered the draft: %q", m.input)
	}
}

// Given a model with a nil agent, When refreshContext runs, Then it does
// not panic and ctxInfo stays nil.
func TestRefreshContextWithoutAgent(t *testing.T) {
	m := New(nil, nil, configStub())
	m.refreshContext() // must not panic; ctxInfo stays nil
	if m.ctxInfo != nil {
		t.Fatal("nil agent must leave ctxInfo empty")
	}
}

// Given a nil context info and usage with neither window nor threshold,
// When ctxFooter renders, Then nil yields an empty segment and unknown
// limits omit the k figures.
func TestCtxFooterUnknownLimits(t *testing.T) {
	// No usage at all: empty segment.
	if s := ctxFooter(nil); s != "" {
		t.Fatalf("nil info footer = %q", s)
	}
	// Usage with neither window nor threshold: percentage 0, no k figures.
	s := ctxFooter(&agent.ContextInfo{EstimatedTotal: 12000})
	if s == "" || strings.Contains(s, "k/") {
		t.Fatalf("unknown-limit footer = %q", s)
	}
}

// Given a review of twelve blocks in a short window, When the selection
// moves to the last block and then beyond the list, Then the view scrolls
// to keep the selection visible, drops the top, and clamps the
// out-of-range selection harmlessly.
func TestReviewViewScrollsSelectionIntoWindow(t *testing.T) {
	m, _ := newCatalogModel(t)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 10}) // height-4 = 6 visible lines
	for i := range 12 {
		m.blocks = append(m.blocks, block{kind: blockSystem, text: "line " + string(rune('a'+i))})
	}
	m.openReview()
	m.reviewSel = 11 // the last block: the window must scroll to it
	v := m.reviewView()
	if !strings.Contains(v, "line l") {
		t.Fatalf("scrolled review lost the selected block:\n%s", v)
	}
	if strings.Contains(v, "line a") {
		t.Fatalf("scrolled review still shows the top:\n%s", v)
	}
	// Selection beyond the block list clamps harmlessly.
	m.reviewSel = 99
	if v := m.reviewView(); v == "" {
		t.Fatal("out-of-range selection must still render")
	}
}

// Given an envelope whose ask is an AskUserQuestion, When ctrl+c aborts,
// Then the model quits and the ask is denied through the envelope's abort
// path.
func TestAskAbortOnEnvelopeAskUser(t *testing.T) {
	// ctrl+c on an envelope's AskUserQuestion ask denies that ask (the
	// envelope's abort path through askAbort).
	m := New(nil, nil, configStub())
	answerCh := make(chan any, 1)
	m.ch = make(chan tea.Msg, 1)
	m.Update(interruptMsg{value: agent.ApprovalRequest{Asks: []agent.Ask{{
		CallID: "c1", ToolName: "AskUserQuestion", Questions: []tools.Question{
			{Question: "pick?", Options: []tools.QuestionOption{{Label: "a"}}},
		},
	}}}, answerCh: answerCh})
	_, cmd := m.Update(ctrlKey("ctrl+c"))
	if !isQuitCmd(cmd) {
		t.Fatal("ctrl+c must quit")
	}
	ans := <-answerCh
	dec := ans.(agent.ApprovalAnswer).Decisions["c1"]
	if dec.Outcome != agent.OutcomeDeny {
		t.Fatalf("aborted ask = %#v", dec)
	}
}

// Given a non-envelope pending interrupt and an envelope walked past its
// end, When apprAdvance runs, Then neither records a decision.
func TestApprAdvanceOutsideEnvelopeIsNoop(t *testing.T) {
	m := New(nil, nil, configStub())
	m.pending = &interruptMsg{value: agent.PermissionRequest{ToolName: "Bash"}} // not an envelope
	m.apprDec = map[string]agent.AskDecision{}
	m.apprAdvance(agent.AskDecision{Outcome: agent.OutcomeAllow})
	if len(m.apprDec) != 0 {
		t.Fatalf("advance outside an envelope must record nothing: %+v", m.apprDec)
	}
	// An envelope walked past its end ignores further advances.
	m.pending = &interruptMsg{value: agent.ApprovalRequest{Asks: []agent.Ask{{CallID: "c1", ToolName: "Bash"}}}}
	m.apprIdx = 1
	m.apprAdvance(agent.AskDecision{Outcome: agent.OutcomeAllow})
	if len(m.apprDec) != 0 {
		t.Fatalf("past-end advance must record nothing: %+v", m.apprDec)
	}
}

// Given a history ending on a stop notice, one of only stop notices, and
// a plain trailing prompt, When historyForRun runs, Then the notice folds
// back to the previous real prompt, all-notice histories pass through,
// and the plain prompt is kept.
func TestHistoryForRunFoldsStopNotices(t *testing.T) {
	m := newSidebarModel(t)
	// History ending on a stop notice folds back to the previous real
	// prompt for promptref expansion.
	m.history = []messages.Message{
		messages.Human("real prompt"),
		messages.AI("answer"),
		messages.Human(machinetag.StopNotice("run-1", "user")),
	}
	got, err := m.historyForRun()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Content != "real prompt" {
		t.Fatalf("stop-notice history = %+v", got)
	}
	// Only stop notices: no prompt to fold, history passes through.
	m.history = []messages.Message{
		messages.Human(machinetag.StopNotice("run-1", "user")),
		messages.Human(machinetag.StopNotice("run-2", "user")),
	}
	got, err = m.historyForRun()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("all-stop-notice history = %+v", got)
	}
	// A normal trailing prompt expands against the prior history.
	m.history = []messages.Message{messages.Human("plain")}
	got, err = m.historyForRun()
	if err != nil || len(got) != 1 {
		t.Fatalf("plain history = %+v err=%v", got, err)
	}
}

// Given a model with a nil agent, When isSkillName resolves a name, Then
// nothing resolves as a skill.
func TestIsSkillNameWithoutAgent(t *testing.T) {
	m := New(nil, nil, configStub())
	if m.isSkillName("anything") {
		t.Fatal("nil agent must not resolve skill names")
	}
}

// Given an interrupt handler, When it is invoked with an empty pause,
// Then it returns an error instead of hanging.
func TestInterruptHandlerRejectsEmptyPause(t *testing.T) {
	ch := make(chan tea.Msg, 1)
	handler := interruptHandler(ch)
	if _, err := handler(nil, nil); err == nil {
		t.Fatal("an empty pause must be an error, never a silent hang")
	}
}

// Given an empty stream delta, When appendStreamText appends it, Then no
// block is created.
func TestAppendStreamTextSkipsEmpty(t *testing.T) {
	m := New(nil, nil, configStub())
	m.appendStreamText(blockAssistant, "")
	if len(m.blocks) != 0 {
		t.Fatalf("empty delta must not create a block: %+v", m.blocks)
	}
}

// Given an open palette with the selection at the top, When up is
// pressed, Then the selection clamps at zero.
func TestPaletteKeyUpClamps(t *testing.T) {
	m, _ := newCatalogModel(t)
	m.openPalette()
	m = press(m, key("up"))
	if m.paletteSel != 0 {
		t.Fatalf("up at the top = %d", m.paletteSel)
	}
}

// Given usage at 90%, at 99%, and against a threshold-only window, When
// ctxFooter renders, Then the warn and danger segments show their
// percentages and the threshold backs the figure without a window.
func TestCtxFooterThresholdColors(t *testing.T) {
	// 90% of the window renders the warn segment with k figures.
	s := ctxFooter(&agent.ContextInfo{EstimatedTotal: 90_000, ContextWindow: 100_000})
	if !strings.Contains(s, "90%") || !strings.Contains(s, "90k/100k") {
		t.Fatalf("warn footer = %q", s)
	}
	// 99% renders the danger segment.
	s = ctxFooter(&agent.ContextInfo{EstimatedTotal: 99_000, ContextWindow: 100_000})
	if !strings.Contains(s, "99%") {
		t.Fatalf("danger footer = %q", s)
	}
	// Without a window, the compact threshold backs the percentage.
	s = ctxFooter(&agent.ContextInfo{EstimatedTotal: 5_000, CompactThreshold: 10_000})
	if !strings.Contains(s, "50%") || !strings.Contains(s, "5k/10k") {
		t.Fatalf("threshold footer = %q", s)
	}
}

// Given an open models picker with two presets, When up is pressed at the
// top and the terminal shrinks to six rows, Then the selection clamps and
// the picker still renders.
func TestModelsPickerClampsAndTinyTerminal(t *testing.T) {
	m, _ := newCatalogModel(t,
		wocadb.ModelPreset{ID: "p1", Name: "A", Provider: "p", Model: "m-a"},
		wocadb.ModelPreset{ID: "p2", Name: "B", Provider: "p", Model: "m-b"},
	)
	m.openModels()
	m = press(m, key("up")) // up at the top clamps
	if m.modelsSel != 0 {
		t.Fatalf("up at top = %d", m.modelsSel)
	}
	// A tiny terminal still renders (max-rows clamp to 1).
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 6})
	if v := m.View(); !strings.Contains(v, "switch model") {
		t.Fatalf("tiny-terminal picker must render:\n%s", v)
	}
}

// Given an index entry recorded without a workspace, When switchSession
// switches to it, Then the session keeps its current workspace.
func TestSwitchSessionKeepsWorkspaceWhenMetaLacksOne(t *testing.T) {
	m := newSidebarModel(t)
	if err := session.UpsertIndexEntry(m.sess.dir, session.Meta{
		ID: "sess-bare", UpdatedAt: time.Now().Format(time.RFC3339),
	}); err != nil { // no Workspace recorded
		t.Fatal(err)
	}
	before := m.sess.workspace
	if cmd := m.switchSession("sess-bare"); cmd != nil {
		t.Fatalf("switch returned %v", cmd)
	}
	if m.sess.workspace != before {
		t.Fatalf("workspace = %q, want kept %q", m.sess.workspace, before)
	}
}
