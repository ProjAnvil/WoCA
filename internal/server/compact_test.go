package server

// Context compaction in the serve form. Two paths rewrite a session's
// history: the auto-compaction at a run's start and the /compact command.
// Both must persist the compaction summary — the session store keeps the
// conversation, and after a compaction the summary is what stands in for the
// messages it replaced.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/core/runnables"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/compact"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/machinetag"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/runstate"
	"github.com/projanvil/woca/internal/wocadb"
	"github.com/rs/zerolog"
)

const compactSummaryText = "earlier work summarized"

// compactedReport pins the manual command's report shape: exactly the
// machine tag machinetag.CompactedTag builds (the streamed delta carries it
// with the command run's trailing newline).
var compactedReport = regexp.MustCompile(`^<context-compacted before="\d+" after="\d+"/>\n?$`)

// failingSummarizer answers every summarization request with an error.
type failingSummarizer struct{ *language.FakeChatModel }

func (failingSummarizer) Invoke(context.Context, []messages.Message, ...runnables.Option) (messages.Message, error) {
	return messages.Message{}, errors.New("summarizer unavailable")
}

// The summarizer streams (agent.SummarizeWithModel), so that call must fail
// as well.
func (failingSummarizer) Stream(context.Context, []messages.Message, ...runnables.Option) (runnables.Stream[messages.Message], error) {
	return nil, errors.New("summarizer unavailable")
}

func workingSummarizer() language.ChatModel {
	return language.NewFakeChatModel(language.WithResponses(messages.AI(compactSummaryText)))
}

// newCompactionAgent builds an agent that auto-compacts above 200 estimated
// tokens. The summarizer is a separate fake so its reply is deterministic
// whatever the conversation model is asked.
func newCompactionAgent(t *testing.T, summarizer language.ChatModel) *agent.Agent {
	t.Helper()
	a, err := agent.New(agent.Config{
		Model:            language.NewFakeChatModel(language.WithResponses(messages.AI("reply"))),
		Registry:         tools.NewRegistry(t.TempDir()),
		SystemPrompt:     "test",
		PermissionMode:   config.ModeBypass,
		CompactThreshold: 200,
		Summarizer:       summarizer,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func newCompactServer(t *testing.T, summarizer language.ChatModel) (*Server, *httptest.Server) {
	t.Helper()
	return newWakeServer(t, newCompactionAgent(t, summarizer), nil)
}

// longHistory returns n exchanges of ~52 estimated tokens each — five of
// them sit well over the 200-token threshold. The manual rule keys on the
// latest assistant reply, so the exchanges are complete.
func longHistory(n int) []messages.Message {
	out := make([]messages.Message, 0, 2*n)
	for range n {
		out = append(out, messages.Human(strings.Repeat("word ", 50)), messages.AI("an answer"))
	}
	return out
}

// saveSession seeds a session's history.
func saveSession(t *testing.T, s *Server, sid string, history []messages.Message) {
	t.Helper()
	if err := s.sessions.save(t.Context(), sid, history, s.workdir); err != nil {
		t.Fatal(err)
	}
}

// postCompact sends /compact as a run and streams it to completion.
func postCompact(t *testing.T, ts *httptest.Server, sid string) string {
	t.Helper()
	return postRunPrompt(t, ts, sid, "/compact", nil)
}

// postRunPrompt posts a run with the given prompt and optional attachments
// and streams it to completion, returning the concatenated delta text.
func postRunPrompt(t *testing.T, ts *httptest.Server, sid, prompt string, atts []runAttachment) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"session_id": sid, "prompt": prompt, "attachments": atts})
	resp, err := http.Post(ts.URL+"/api/runs", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var created struct {
		RunID string `json:"run_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || created.RunID == "" {
		t.Fatalf("create run (%q) = %d %s", prompt, resp.StatusCode, created.RunID)
	}
	return driveCommandRun(t, ts.URL, created.RunID)
}

// recordingSummarizer answers from the wrapped fake while recording every
// streaming call's input — the prompt agent.SummarizeWithModel builds (the
// summarizer streams, so Stream is the tap).
type recordingSummarizer struct {
	*language.FakeChatModel
	mu     sync.Mutex
	inputs [][]messages.Message
}

func (r *recordingSummarizer) Stream(ctx context.Context, input []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	r.mu.Lock()
	r.inputs = append(r.inputs, input)
	r.mu.Unlock()
	return r.FakeChatModel.Stream(ctx, input, opts...)
}

// lastPrompt returns the most recent summarizer call's prompt text ("" when
// none).
func (r *recordingSummarizer) lastPrompt() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.inputs) == 0 || len(r.inputs[len(r.inputs)-1]) == 0 {
		return ""
	}
	return r.inputs[len(r.inputs)-1][0].Content
}

// assertOpensWithSummary checks that got opens with the summarizer's
// summary and carries no assembled system prompt.
func assertOpensWithSummary(t *testing.T, got []messages.Message) {
	t.Helper()
	if len(got) == 0 || !compact.IsSummary(got[0]) || !strings.Contains(got[0].Content, compactSummaryText) {
		t.Fatalf("the transcript must open with the compaction summary: %+v", got)
	}
	for _, m := range got {
		if m.Role == messages.RoleSystem && !compact.IsSummary(m) {
			t.Fatalf("the assembled system prompt must not be persisted: %+v", m)
		}
	}
}

// Given a session with a history over the compaction threshold,
// When a run auto-compacts at its start and persists,
// Then the saved transcript opens with the compaction summary (no assembled
// system prompt persisted), the summarized messages are gone, and the run's
// reply closes the transcript — the summary stands in for what it replaced.
func TestCompactedRunPersistsTheSummary(t *testing.T) {
	s, _ := newCompactServer(t, workingSummarizer())
	const sid = "sess-compact-auto"
	history := longHistory(5)
	saveSession(t, s, sid, history)
	saved := trackSaves(s)

	if _, _, _, err := s.startRun(t.Context(), sid, messages.Human("next question"), "", nil); err != nil {
		t.Fatal(err)
	}
	awaitSave(t, saved, 1)
	got := s.sessions.load(t.Context(), sid)
	assertOpensWithSummary(t, got)
	if len(got) >= len(history) {
		t.Fatalf("the summarized messages must be gone, got %d messages", len(got))
	}
	if last := got[len(got)-1]; last.Role != messages.RoleAI || last.Content != "reply" {
		t.Fatalf("last message = %+v, want the run's reply", last)
	}
}

// Given a session whose next run compacts at its start,
// When the run's event stream is drained,
// Then exactly one compaction event arrives before any delta or tool-call
// chat traffic (admission events may lead), and its payload shows the
// conversation shrank.
func TestCompactedRunStreamsACompactionEvent(t *testing.T) {
	s, ts := newCompactServer(t, workingSummarizer())
	const sid = "sess-compact-event"
	saveSession(t, s, sid, longHistory(5))
	saved := trackSaves(s)

	body, _ := json.Marshal(map[string]any{"session_id": sid, "workspace": s.workdir, "prompt": "next question"})
	resp, err := http.Post(ts.URL+"/api/runs", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var created struct {
		RunID string `json:"run_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	names, compactions := streamRunEvents(t, ts, created.RunID)
	awaitSave(t, saved, 1)

	// The admission events may lead; no answer or tool traffic may.
	var firstChat int
	for i, name := range names {
		if name == EventDelta || name == EventToolCall {
			firstChat = i
			break
		}
	}
	at := slices.Index(names, EventCompaction)
	if at < 0 || at > firstChat || len(compactions) != 1 {
		t.Fatalf("event order = %v, want one %s ahead of the chat traffic", names, EventCompaction)
	}
	if compactions[0].Before <= compactions[0].After {
		t.Fatalf("compaction payload = %+v, want one that shrank the conversation", compactions[0])
	}
}

// streamRunEvents drains a run's event stream to its terminal event and
// returns the event names in order with every compaction payload.
func streamRunEvents(t *testing.T, ts *httptest.Server, runID string) ([]string, []compactionPayload) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/runs/"+runID+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	httpResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer httpResp.Body.Close()
	sc := bufio.NewScanner(httpResp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var names []string
	var compactions []compactionPayload
	for {
		ev, ok := readSSEEvent(sc)
		if !ok {
			t.Fatal("stream ended before a terminal event")
		}
		if ev.Type == "" {
			continue
		}
		names = append(names, ev.Type)
		if ev.Type == EventCompaction {
			var p compactionPayload
			if err := json.Unmarshal([]byte(ev.Data), &p); err != nil {
				t.Fatalf("compaction payload %q: %v", ev.Data, err)
			}
			compactions = append(compactions, p)
		}
		if ev.Type == EventDone || ev.Type == EventError {
			if ev.Type == EventError {
				t.Fatalf("run errored: %s", ev.Data)
			}
			return names, compactions
		}
	}
}

// Given a session whose title was derived from a first prompt that a
// compaction has since summarized away,
// When the transcript is saved again,
// Then the title stays "original question" instead of following the user
// message now opening the transcript; without a compaction the title still
// follows the first prompt.
func TestCompactionKeepsTheSessionTitle(t *testing.T) {
	st := newSessionStore(t.TempDir())
	const sid = "sess-compact-title"
	save := func(msgs ...messages.Message) {
		t.Helper()
		if err := st.save(t.Context(), sid, msgs, t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	save(messages.Human("original question"), messages.AI("an answer"))
	save(messages.System("<summary of earlier conversation>\nthe user asked about the build"),
		messages.Human("later question"), messages.AI("later answer"))
	if got := st.index[sid].Title; got != "original question" {
		t.Fatalf("title after the compaction = %q, want the first prompt's", got)
	}
	// Without a compaction the title still follows the first prompt.
	save(messages.Human("rewound question"), messages.AI("an answer"))
	if got := st.index[sid].Title; got != "rewound question" {
		t.Fatalf("title = %q, want the first prompt's", got)
	}
}

// Given a long session history and POST /api/runs with /compact (a command
// run, under the session gate),
// When the run completes,
// Then it reports the compaction machine tag in the chat (the card the web
// renders for the auto path), the persisted history opens with the summary,
// and the /compact command turn rides behind the compacted history.
func TestCompactCommandRewritesTheSession(t *testing.T) {
	s, ts := newCompactServer(t, workingSummarizer())
	const sid = "sess-compact-command"
	history := longHistory(5)
	saveSession(t, s, sid, history)
	saved := trackSaves(s)

	out := postCompact(t, ts, sid)
	if !compactedReport.MatchString(out) {
		t.Fatalf("/compact reported %q", out)
	}
	awaitSave(t, saved, 1)
	got := s.sessions.load(t.Context(), sid)
	assertOpensWithSummary(t, got)
	// The command turn rides behind the compacted history.
	n := len(got)
	if n >= len(history) {
		t.Fatalf("the summarized messages must be gone, got %d messages", n)
	}
	if got[n-2].Role != messages.RoleHuman || got[n-2].Content != "/compact" || got[n-1].Role != messages.RoleAI || !strings.HasPrefix(got[n-1].Content, machinetag.ContextCompacted) {
		t.Fatalf("the command turn must follow the compacted history: %+v", got[n-2:])
	}
}

// Given a session holding a single turn (nothing ahead of the latest),
// When /compact runs,
// Then it reports "nothing to compact", the history stays intact, and only
// the command turn is appended.
func TestCompactCommandSingleTurnKeepsTheHistory(t *testing.T) {
	s, ts := newCompactServer(t, workingSummarizer())
	const sid = "sess-compact-small"
	history := []messages.Message{messages.Human("short question"), messages.AI("short answer")}
	saveSession(t, s, sid, history)
	saved := trackSaves(s)

	out := postCompact(t, ts, sid)
	if !strings.HasPrefix(out, "nothing to compact") {
		t.Fatalf("/compact reported %q", out)
	}
	awaitSave(t, saved, 1)
	got := s.sessions.load(t.Context(), sid)
	if len(got) != 4 || got[0].Content != "short question" || got[1].Content != "short answer" ||
		got[2].Content != "/compact" || got[3].Role != messages.RoleAI {
		t.Fatalf("the history must stay ahead of the command turn: %+v", got)
	}
}

// Given a two-turn history far under the compaction threshold,
// When /compact runs,
// Then it still summarizes: the transcript opens with the summary, the
// turns ahead of the latest are gone while the latest turn stays, and the
// command turn follows.
func TestCompactCommandSummarizesUnderTheThreshold(t *testing.T) {
	s, ts := newCompactServer(t, workingSummarizer())
	const sid = "sess-compact-small-turns"
	history := []messages.Message{
		messages.Human("first question"), messages.AI("first answer"),
		messages.Human("second question"), messages.AI("second answer"),
	}
	saveSession(t, s, sid, history)
	saved := trackSaves(s)

	out := postCompact(t, ts, sid)
	if !compactedReport.MatchString(out) {
		t.Fatalf("/compact reported %q", out)
	}
	awaitSave(t, saved, 1)
	got := s.sessions.load(t.Context(), sid)
	assertOpensWithSummary(t, got)
	// summary, the kept turn, and the command turn.
	if len(got) != 5 || got[1].Content != "second question" || got[2].Content != "second answer" {
		t.Fatalf("the latest turn must stay ahead of the command turn: %+v", got)
	}
}

// Given /compact prompts in bare, argument-carrying, whitespace-padded,
// and lookalike forms,
// When parseCompactPrompt resolves each,
// Then only a standing-alone command word yields instructions.
func TestParseCompactPrompt(t *testing.T) {
	for _, tt := range []struct {
		prompt       string
		instructions string
		isCommand    bool
	}{
		{prompt: "/compact", isCommand: true},
		{prompt: "  /compact  ", isCommand: true},
		{prompt: "/compact keep the api work", instructions: "keep the api work", isCommand: true},
		{prompt: "/compact\tkeep  the api work", instructions: "keep the api work", isCommand: true},
		{prompt: "/compaction notes", isCommand: false},
		{prompt: "/compacto", isCommand: false},
		{prompt: "compact me please", isCommand: false},
		{prompt: "", isCommand: false},
	} {
		instructions, ok := parseCompactPrompt(tt.prompt)
		if ok != tt.isCommand || instructions != tt.instructions {
			t.Errorf("parseCompactPrompt(%q) = (%q, %v), want (%q, %v)", tt.prompt, instructions, ok, tt.instructions, tt.isCommand)
		}
	}
}

// Given a /compact run carrying free-text instructions,
// When it completes,
// Then the instructions reached the summarizer prompt as one trailing
// directive, the report is the compaction machine tag, and the persisted
// command turn keeps the arguments.
func TestCompactRunWithInstructionsThreadsThemToTheSummarizer(t *testing.T) {
	summarizer := &recordingSummarizer{FakeChatModel: language.NewFakeChatModel(language.WithResponses(messages.AI(compactSummaryText)))}
	s, ts := newCompactServer(t, summarizer)
	const sid = "sess-compact-instructions"
	saveSession(t, s, sid, longHistory(5))
	saved := trackSaves(s)

	out := postRunPrompt(t, ts, sid, "/compact keep the api decisions", nil)
	if !compactedReport.MatchString(out) {
		t.Fatalf("/compact with instructions reported %q", out)
	}
	if prompt := summarizer.lastPrompt(); !strings.Contains(prompt, "\n\nFocus the summary on: keep the api decisions") {
		t.Fatalf("the summarizer prompt missed the instructions: %q", prompt)
	}
	awaitSave(t, saved, 1)
	got := s.sessions.load(t.Context(), sid)
	assertOpensWithSummary(t, got)
	n := len(got)
	if got[n-2].Role != messages.RoleHuman || got[n-2].Content != "/compact keep the api decisions" {
		t.Fatalf("the command turn must persist with its arguments: %+v", got[n-2])
	}
}

// Given a lookalike word or the command arriving with attachments,
// When the run starts,
// Then it stays a model run — the whole text goes to the model as the
// user prompt and the command never fires.
func TestCompactPrefixLookalikesAndAttachmentsStayModelRuns(t *testing.T) {
	s, ts := newCompactServer(t, workingSummarizer())
	const sid = "sess-compact-lookalike"
	saveSession(t, s, sid, longHistory(5))
	saved := trackSaves(s)

	// 1x1 PNG (server_test.go's TestRunWithImageAttachment payload).
	png := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	cases := []struct {
		name        string
		prompt      string
		attachments []runAttachment
	}{
		{"lookalike word", "/compaction notes please", nil},
		{"command with an attachment", "/compact keep the api decisions", []runAttachment{{Name: "shot.png", MimeType: "image/png", Data: png}}},
	}
	for i, tt := range cases {
		out := postRunPrompt(t, ts, sid, tt.prompt, tt.attachments)
		if out != "reply" {
			t.Fatalf("%s: the run must be a model turn, reported %q", tt.name, out)
		}
		awaitSave(t, saved, 1)
		got := s.sessions.load(t.Context(), sid)
		if got[len(got)-2].Content != tt.prompt || got[len(got)-1].Content != "reply" {
			t.Fatalf("%s: the whole text must persist as the user prompt: %+v", tt.name, got[len(got)-2:])
		}
		if i == 1 && len(got[len(got)-2].ContentBlocks) == 0 {
			t.Fatalf("%s: the attachment block must ride the user turn", tt.name)
		}
	}
}

// Given a dispatch-mode server where model runs go to remote workers (the
// /compact command still executes here, like /undo),
// When /compact runs,
// Then it rewrites the session history under the session gate, reports the
// compaction machine tag, and takes a run-ledger row like any local run —
// finished, not left claiming the session.
func TestCompactCommandUnderDispatch(t *testing.T) {
	db, err := wocadb.Open("sqlite:" + filepath.Join(t.TempDir(), "gate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ledger, err := runstate.New(db)
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{
		Agent: newCompactionAgent(t, workingSummarizer()), Static: nil, Logger: zerolog.Nop(),
		SessionDir: t.TempDir(), WorkDir: t.TempDir(),
		RunLedger: ledger, DispatchToQueue: true, RunStateDB: db,
	})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	if !s.dispatch {
		t.Fatal("the server must be in dispatch mode for this test")
	}
	const sid = "sess-compact-dispatch"
	saveSession(t, s, sid, longHistory(5))
	saved := trackSaves(s)

	out := postCompact(t, ts, sid)
	if !compactedReport.MatchString(out) {
		t.Fatalf("/compact under dispatch reported %q", out)
	}
	awaitSave(t, saved, 1)
	got := s.sessions.load(t.Context(), sid)
	assertOpensWithSummary(t, got)
	// The command run is a ledger run like any other: it is finished, not
	// left claiming the session.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		_, active, err := ledger.ActiveRun(t.Context(), sid)
		if err != nil {
			t.Fatal(err)
		}
		if !active {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the /compact run still holds the session in the ledger")
		}
	}
}

// Given a dispatch-mode server whose session's run is held by another
// instance in the ledger (the constraint the other way around),
// When /compact is posted,
// Then the run terminates with a cross-instance refusal mentioning "another
// instance", and the history is left unchanged — nothing rewritten under
// that run.
func TestCompactCommandRefusedWhileAnotherInstanceHoldsTheSession(t *testing.T) {
	db, err := wocadb.Open("sqlite:" + filepath.Join(t.TempDir(), "gate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ledger, err := runstate.New(db)
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{
		Agent: newCompactionAgent(t, workingSummarizer()), Static: nil, Logger: zerolog.Nop(),
		SessionDir: t.TempDir(), WorkDir: t.TempDir(),
		RunLedger: ledger, DispatchToQueue: true, RunStateDB: db,
	})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	const sid = "sess-compact-held"
	history := longHistory(5)
	saveSession(t, s, sid, history)
	// A run another instance is executing for this session.
	if err := ledger.Start(t.Context(), runstate.Run{RunID: "run-elsewhere", SessionID: sid, ThreadID: "th-elsewhere"},
		"srv-other-1", 90*time.Second); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(map[string]any{"session_id": sid, "workspace": s.workdir, "prompt": "/compact"})
	resp, err := http.Post(ts.URL+"/api/runs", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var created struct {
		RunID string `json:"run_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if message := terminalError(t, ts, created.RunID); !strings.Contains(message, "another instance") {
		t.Fatalf("/compact while the session is held = %q, want the cross-instance refusal", message)
	}
	// Nothing was rewritten under the run the other instance holds.
	if got := s.sessions.load(t.Context(), sid); len(got) != len(history) {
		t.Fatalf("history changed under a run another instance holds: %d messages, want %d", len(got), len(history))
	}
}

// terminalError drains a run's event stream to its terminal event and
// returns the error message ("" when the run completed).
func terminalError(t *testing.T, ts *httptest.Server, runID string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/runs/"+runID+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	httpResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer httpResp.Body.Close()
	sc := bufio.NewScanner(httpResp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for {
		ev, ok := readSSEEvent(sc)
		if !ok {
			t.Fatal("stream ended before a terminal event")
		}
		switch ev.Type {
		case EventError:
			var payload struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal([]byte(ev.Data), &payload)
			return payload.Message
		case EventDone:
			return ""
		}
	}
}

// Given a session with a compactable history and a summarizer that fails,
// When /compact runs,
// Then the run reports an Error carrying "summarizer unavailable" — not
// "nothing to compact" — and the history is left exactly as it was plus the
// command turn.
func TestCompactCommandReportsSummarizerFailure(t *testing.T) {
	s, ts := newCompactServer(t, failingSummarizer{language.NewFakeChatModel()})
	const sid = "sess-compact-failing"
	history := longHistory(5)
	saveSession(t, s, sid, history)
	saved := trackSaves(s)

	out := postCompact(t, ts, sid)
	if !strings.HasPrefix(out, "Error:") || !strings.Contains(out, "summarizer unavailable") {
		t.Fatalf("/compact reported %q", out)
	}
	awaitSave(t, saved, 1)
	got := s.sessions.load(t.Context(), sid)
	if len(got) != len(history)+2 || got[0].Content != history[0].Content {
		t.Fatalf("a failed compaction must keep the history: %d messages", len(got))
	}
}
