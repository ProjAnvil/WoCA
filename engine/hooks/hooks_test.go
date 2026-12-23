package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// fakeRunner returns a canned result, recording the received event.
func fakeRunner(results map[string]CommandResult, seen *[]Event) CommandRunner {
	return func(ctx context.Context, command, stdin, cwd string) (CommandResult, error) {
		var ev Event
		_ = json.Unmarshal([]byte(stdin), &ev)
		*seen = append(*seen, ev)
		if r, ok := results[command]; ok {
			return r, nil
		}
		return CommandResult{}, nil
	}
}

// Given a matcher compiled from "Edit|Write", When tool names are matched,
// Then Edit and Write match and Bash does not.
func TestMatcherToolNameRegex(t *testing.T) {
	m, err := compileMatcher("Edit|Write")
	if err != nil {
		t.Fatal(err)
	}
	if !m.Matches("Edit", nil) || !m.Matches("Write", nil) {
		t.Error("Edit|Write should match Edit and Write")
	}
	if m.Matches("Bash", nil) {
		t.Error("Edit|Write should not match Bash")
	}
}

// Given a matcher compiled from "Bash(git *)", When tool calls with
// command args are matched, Then a git command matches while rm and other
// tools do not.
func TestMatcherToolSpecificArg(t *testing.T) {
	m, err := compileMatcher("Bash(git *)")
	if err != nil {
		t.Fatal(err)
	}
	if !m.Matches("Bash", map[string]any{"command": "git status"}) {
		t.Error("Bash(git *) should match a git command")
	}
	if m.Matches("Bash", map[string]any{"command": "rm -rf /"}) {
		t.Error("Bash(git *) should not match rm")
	}
	if m.Matches("Read", map[string]any{"command": "git status"}) {
		t.Error("Bash(git *) should not match the Read tool")
	}
}

// Given a PreToolUse Bash hook whose command exits 2 with "blocked by
// policy", When PreToolUse fires for Bash, Then the decision denies with
// that feedback and the hook received exactly one event naming Bash.
func TestPreToolUseDeny(t *testing.T) {
	cfg := Config{PreToolUse: []Entry{{Matcher: "Bash", Hooks: []Hook{{Type: "command", Command: "deny"}}}}}
	var seen []Event
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
		map[string]CommandResult{"deny": {Stdout: "blocked by policy", ExitCode: 2}},
		&seen,
	)))
	d, err := r.PreToolUse(t.Context(), "Bash", map[string]any{"command": "rm"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Allowed {
		t.Fatal("expected deny")
	}
	if !strings.Contains(d.Feedback, "blocked by policy") {
		t.Fatalf("feedback = %q", d.Feedback)
	}
	if len(seen) != 1 || seen[0].ToolName != "Bash" {
		t.Fatalf("event = %+v", seen)
	}
}

// Given a PreToolUse Read hook exiting 0 with stdout "extra context",
// When PreToolUse fires for Read, Then the decision allows and carries
// the stdout as feedback.
func TestPreToolUseAllowFeedback(t *testing.T) {
	cfg := Config{PreToolUse: []Entry{{Matcher: "Read", Hooks: []Hook{{Type: "command", Command: "ok"}}}}}
	var seen []Event
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
		map[string]CommandResult{"ok": {Stdout: "extra context", ExitCode: 0}},
		&seen,
	)))
	d, err := r.PreToolUse(t.Context(), "Read", map[string]any{"file_path": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if !d.Allowed || d.Feedback != "extra context" {
		t.Fatalf("decision = %+v", d)
	}
}

// Given a PostToolUse Bash hook exiting 2 with "please stop", When
// PostToolUse runs after the tool output, Then the result blocks with that
// feedback and the event carried the tool response.
func TestPostToolUseBlock(t *testing.T) {
	cfg := Config{PostToolUse: []Entry{{Matcher: "Bash", Hooks: []Hook{{Command: "post"}}}}}
	var seen []Event
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
		map[string]CommandResult{"post": {Stdout: "please stop", ExitCode: 2}},
		&seen,
	)))
	p, err := r.PostToolUse(t.Context(), "Bash", map[string]any{"command": "x"}, "output")
	if err != nil {
		t.Fatal(err)
	}
	if !p.Blocked || p.Feedback != "please stop" {
		t.Fatalf("post = %+v", p)
	}
	if seen[0].ToolResponse != "output" {
		t.Fatalf("event tool_response = %q", seen[0].ToolResponse)
	}
}

// Given a Stop hook exiting 0 with stdout "do more", When the stop gate
// runs, Then it reports the feedback unblocked (exit 0 never blocks).
func TestStopHook(t *testing.T) {
	cfg := Config{Stop: []Entry{{Matcher: "*", Hooks: []Hook{{Command: "stop"}}}}}
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
		map[string]CommandResult{"stop": {Stdout: "do more", ExitCode: 0}},
		&[]Event{},
	)))
	feedback, blocked, err := r.Stop(t.Context(), "completed")
	if err != nil {
		t.Fatal(err)
	}
	if feedback != "do more" || blocked {
		t.Fatalf("stop = %q blocked=%v", feedback, blocked)
	}
}

// Given a SessionStart hook echoing a padded greeting, When the session
// starts, Then the trimmed stdout is returned as context and one event
// fired.
func TestSessionStartHook(t *testing.T) {
	cfg := Config{SessionStart: []Entry{{Matcher: "*", Hooks: []Hook{{Command: "start"}}}}}
	var seen []Event
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
		map[string]CommandResult{"start": {Stdout: "  hello session  \n", ExitCode: 0}},
		&seen,
	)))
	out, err := r.SessionStart(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if out != "hello session" {
		t.Fatalf("out = %q", out)
	}
	if len(seen) != 1 {
		t.Fatalf("expected 1 event, got %d", len(seen))
	}
}

// Given a SubagentStart hook, When a subagent named "researcher" spawns,
// Then its stdout is returned and the event carried the agent name.
func TestSubagentStartPassesAgentName(t *testing.T) {
	cfg := Config{SubagentStart: []Entry{{Matcher: "*", Hooks: []Hook{{Command: "spawn"}}}}}
	var seen []Event
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
		map[string]CommandResult{"spawn": {Stdout: "spawn noted", ExitCode: 0}},
		&seen,
	)))
	out, err := r.SubagentStart(t.Context(), "researcher")
	if err != nil {
		t.Fatal(err)
	}
	if out != "spawn noted" {
		t.Fatalf("out = %q", out)
	}
	if len(seen) != 1 || seen[0].AgentName != "researcher" {
		t.Fatalf("event = %+v", seen)
	}
}

// Given a SubagentStop hook with empty output, When a subagent named
// "general-purpose" stops, Then the event still carried the agent name.
func TestSubagentStopPassesAgentName(t *testing.T) {
	cfg := Config{SubagentStop: []Entry{{Matcher: "*", Hooks: []Hook{{Command: "sub"}}}}}
	var seen []Event
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
		map[string]CommandResult{"sub": {Stdout: "", ExitCode: 0}},
		&seen,
	)))
	if _, _, err := r.SubagentStop(t.Context(), "general-purpose"); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0].AgentName != "general-purpose" {
		t.Fatalf("event = %+v", seen)
	}
}

// Given a SubagentStop hook exiting 2 with "stop subagent", When the
// subagent stops, Then the stop is blocked with that feedback and the
// event named the agent.
func TestSubagentStopBlock(t *testing.T) {
	cfg := Config{SubagentStop: []Entry{{Matcher: "*", Hooks: []Hook{{Command: "sub"}}}}}
	var seen []Event
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
		map[string]CommandResult{"sub": {Stdout: "stop subagent", ExitCode: 2}},
		&seen,
	)))
	out, blocked, err := r.SubagentStop(t.Context(), "researcher")
	if err != nil {
		t.Fatal(err)
	}
	if !blocked || out != "stop subagent" {
		t.Fatalf("out = %q blocked = %v", out, blocked)
	}
	if len(seen) != 1 || seen[0].AgentName != "researcher" {
		t.Fatalf("event = %+v", seen)
	}
}

// Given a Notification hook, When a notification "hello there" fires,
// Then its stdout is returned and the event carried the message.
func TestNotificationPassesMessage(t *testing.T) {
	cfg := Config{Notification: []Entry{{Matcher: "*", Hooks: []Hook{{Command: "notify"}}}}}
	var seen []Event
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
		map[string]CommandResult{"notify": {Stdout: "ack", ExitCode: 0}},
		&seen,
	)))
	out, err := r.Notification(t.Context(), "hello there")
	if err != nil {
		t.Fatal(err)
	}
	if out != "ack" {
		t.Fatalf("out = %q", out)
	}
	if len(seen) != 1 || seen[0].Message != "hello there" {
		t.Fatalf("event = %+v", seen)
	}
}

// Given a PreCompact hook exiting 2, When compaction begins, Then it is
// blocked with the hook's feedback.
func TestPreCompactBlock(t *testing.T) {
	cfg := Config{PreCompact: []Entry{{Matcher: "*", Hooks: []Hook{{Command: "pre"}}}}}
	var seen []Event
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
		map[string]CommandResult{"pre": {Stdout: "too big", ExitCode: 2}},
		&seen,
	)))
	out, blocked, err := r.PreCompact(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !blocked || out != "too big" {
		t.Fatalf("out = %q blocked = %v", out, blocked)
	}
}

// Given a PostCompact hook echoing padded output, When compaction ends,
// Then the trimmed stdout is returned.
func TestPostCompactHook(t *testing.T) {
	cfg := Config{PostCompact: []Entry{{Matcher: "*", Hooks: []Hook{{Command: "postc"}}}}}
	var seen []Event
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
		map[string]CommandResult{"postc": {Stdout: "  compacted  ", ExitCode: 0}},
		&seen,
	)))
	out, err := r.PostCompact(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if out != "compacted" {
		t.Fatalf("out = %q", out)
	}
}

// Given SessionStart entries for matcher "Bash" and "*", When the
// non-tool session-start event fires, Then only the wildcard entry runs —
// tool matchers never match non-tool events.
func TestNonToolEventOnlyWildcardMatcher(t *testing.T) {
	cfg := Config{SessionStart: []Entry{
		{Matcher: "Bash", Hooks: []Hook{{Command: "never"}}},
		{Matcher: "*", Hooks: []Hook{{Command: "always"}}},
	}}
	var seen []Event
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
		map[string]CommandResult{"always": {Stdout: "ran", ExitCode: 0}},
		&seen,
	)))
	out, err := r.SessionStart(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if out != "ran" {
		t.Fatalf("out = %q", out)
	}
	if len(seen) != 1 {
		t.Fatalf("expected 1 event, got %d", len(seen))
	}
}

// Given a settings.json carrying a {"hooks": ...} PreToolUse entry,
// When Load reads it, Then the config parses to one entry with the echo
// command.
func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	content := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo hi"}]}]}}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.PreToolUse) != 1 || cfg.PreToolUse[0].Hooks[0].Command != "echo hi" {
		t.Fatalf("cfg = %+v", cfg)
	}
}

// Given a path with no settings file, When Load reads it, Then it returns
// an empty config and no error.
func TestLoadConfigMissingFile(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "nope.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.PreToolUse) != 0 {
		t.Fatalf("expected empty config, got %+v", cfg)
	}
}

// writeSettings writes a raw settings JSON body to a temp file, returning its path.
func writeSettings(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// Given a hook with "timeout": 2, When Load parses it, Then the seconds
// alias fills both TimeoutSec 2 and TimeoutMS 2000.
func TestLoadTimeoutSecAlias(t *testing.T) {
	path := writeSettings(t,
		`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo hi","timeout":2}]}]}}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	h := cfg.Stop[0].Hooks[0]
	if h.TimeoutSec != 2 || h.TimeoutMS != 2000 {
		t.Fatalf("TimeoutSec = %d, TimeoutMS = %d; want 2, 2000", h.TimeoutSec, h.TimeoutMS)
	}
}

// Given a hook with both "timeout": 2 and "timeout_ms": 500, When Load
// parses it, Then timeout_ms wins (TimeoutMS 500).
func TestLoadTimeoutMSWinsOverTimeoutSec(t *testing.T) {
	path := writeSettings(t,
		`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo hi","timeout":2,"timeout_ms":500}]}]}}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if h := cfg.Stop[0].Hooks[0]; h.TimeoutMS != 500 {
		t.Fatalf("TimeoutMS = %d; want 500 (timeout_ms wins)", h.TimeoutMS)
	}
}

// Given a hook with no timeout fields, When Load parses it, Then
// TimeoutMS stays 0 (unbounded).
func TestLoadTimeoutSecZeroKeepsUnbounded(t *testing.T) {
	path := writeSettings(t,
		`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo hi"}]}]}}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if h := cfg.Stop[0].Hooks[0]; h.TimeoutMS != 0 {
		t.Fatalf("TimeoutMS = %d; want 0 (unbounded)", h.TimeoutMS)
	}
}

// TestParseBytes: Parse is the byte-level equivalent of Load (plugin
// hooks files and inline manifest objects carry no path) — Given the same
// {"hooks": {...}} wrapper shape with a timeout-seconds alias, When Parse
// runs, Then it yields the same config with the alias normalized
// (TimeoutMS 3000).
func TestParseBytes(t *testing.T) {
	cfg, err := Parse([]byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo hi","timeout":3}]}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Stop) != 1 || cfg.Stop[0].Hooks[0].Command != "echo hi" {
		t.Fatalf("cfg = %+v", cfg)
	}
	if ms := cfg.Stop[0].Hooks[0].TimeoutMS; ms != 3000 {
		t.Fatalf("TimeoutMS = %d; want alias-normalized 3000", ms)
	}
}

// Given malformed JSON, When Parse runs, Then it errors.
func TestParseInvalidJSON(t *testing.T) {
	if _, err := Parse([]byte("{")); err == nil {
		t.Fatal("Parse accepted invalid JSON")
	}
}

// Given a hook command referencing ${CLAUDE_PROJECT_DIR}, When it runs in
// a runner rooted at the temp project dir, Then the variable expands to
// that dir (the flag file is read).
func TestProjectDirSubstitution(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "flag.txt"), []byte("claude-flag"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{UserPromptSubmit: []Entry{{Matcher: "*", Hooks: []Hook{
		{Type: "command", Command: "cat ${CLAUDE_PROJECT_DIR}/flag.txt"},
	}}}}
	r := NewRunner(cfg, dir, "s1", WithCommandRunner(DefaultCommandRunner))
	out, err := r.UserPromptSubmit(t.Context(), "hi")
	if err != nil {
		t.Fatal(err)
	}
	if out != "claude-flag" {
		t.Fatalf("out = %q; want %q", out, "claude-flag")
	}
}

// Given a hook command referencing ${WOCA_PROJECT_DIR}, When it runs in a
// runner rooted at the temp project dir, Then the variable expands to
// that dir (the flag file is read).
func TestWocaProjectDirSubstitution(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "flag.txt"), []byte("woca-flag"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{UserPromptSubmit: []Entry{{Matcher: "*", Hooks: []Hook{
		{Type: "command", Command: "cat ${WOCA_PROJECT_DIR}/flag.txt"},
	}}}}
	r := NewRunner(cfg, dir, "s1", WithCommandRunner(DefaultCommandRunner))
	out, err := r.UserPromptSubmit(t.Context(), "hi")
	if err != nil {
		t.Fatal(err)
	}
	if out != "woca-flag" {
		t.Fatalf("out = %q; want %q", out, "woca-flag")
	}
}

// Given a 2-second hook with TimeoutMS 300, When the stop gate runs it,
// Then the command is killed around 300ms (sub-second) and the kill
// surfaces as an error.
func TestHookTimeoutKillsLongCommand(t *testing.T) {
	cfg := Config{Stop: []Entry{{Matcher: "*", Hooks: []Hook{
		{Type: "command", Command: "sleep 2", TimeoutMS: 300},
	}}}}
	r := NewRunner(cfg, ".", "s1", WithCommandRunner(DefaultCommandRunner))
	start := time.Now()
	_, _, err := r.Stop(t.Context(), "done")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected an error from the killed command")
	}
	// The local executor's CommandContext kill surfaces as an os/exec
	// "signal: killed" error (not wrapped in context.DeadlineExceeded); what
	// matters is that it propagates and the 2s command died at ~300ms.
	if elapsed >= time.Second {
		t.Fatalf("hook ran for %v; want a sub-second kill after 300ms", elapsed)
	}
}

// Given a shell command writing to stdout and stderr, a command that
// exits 5, and a cancelled context, When DefaultCommandRunner runs each,
// Then streams are captured, exit codes are captured (not errors), and a
// cancelled context surfaces as an error.
func TestDefaultCommandRunner(t *testing.T) {
	res, err := DefaultCommandRunner(t.Context(), "echo out; echo err 1>&2", "", "")
	if err != nil || res.Stdout == "" || res.Stderr == "" {
		t.Fatalf("res = %+v %v", res, err)
	}
	// Exit codes are captured, not errors.
	res, err = DefaultCommandRunner(t.Context(), "exit 5", "", "")
	if err != nil || res.ExitCode != 5 {
		t.Fatalf("exit = %+v %v", res, err)
	}
	// A cancelled context surfaces as an error.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := DefaultCommandRunner(ctx, "sleep 5", "", ""); err == nil {
		t.Fatal("expected ctx error")
	}
}

func mkRunner(cfg Config) *Runner {
	return NewRunner(cfg, ".", "sess", WithLogger(zerolog.Nop()))
}

func hookCmd(event string, command string) Config {
	return Config{
		PreToolUse:        []Entry{{Hooks: []Hook{{Type: "command", Command: command}}}},
		PostToolUse:       []Entry{{Hooks: []Hook{{Type: "command", Command: command}}}},
		UserPromptSubmit:  []Entry{{Hooks: []Hook{{Type: "command", Command: command}}}},
		Stop:              []Entry{{Hooks: []Hook{{Type: "command", Command: command}}}},
		SessionStart:      []Entry{{Hooks: []Hook{{Type: "command", Command: command}}}},
		SessionEnd:        []Entry{{Hooks: []Hook{{Type: "command", Command: command}}}},
		SubagentStart:     []Entry{{Hooks: []Hook{{Type: "command", Command: command}}}},
		SubagentStop:      []Entry{{Hooks: []Hook{{Type: "command", Command: command}}}},
		Notification:      []Entry{{Hooks: []Hook{{Type: "command", Command: command}}}},
		PreCompact:        []Entry{{Hooks: []Hook{{Type: "command", Command: command}}}},
		PostCompact:       []Entry{{Hooks: []Hook{{Type: "command", Command: command}}}},
		PermissionRequest: []Entry{{Hooks: []Hook{{Type: "command", Command: command}}}},
		PostSampling:      []Entry{{Hooks: []Hook{{Type: "command", Command: command}}}},
	}
}

// Given a runner wired on every event with an echoing hook, and a runner
// whose injected command runner always fails, When each event entry point
// fires, Then the healthy runner returns feedback (no block) and the
// failing one errors on every event.
func TestAllHookEventsHappyAndError(t *testing.T) {
	ctx := t.Context()
	ok := mkRunner(hookCmd("", "echo feedback"))
	// The sh -c of a missing binary only yields exit code 127; a genuine
	// runner error needs injection.
	fail := NewRunner(hookCmd("", "echo x"), ".", "sess",
		WithLogger(zerolog.Nop()),
		WithCommandRunner(func(ctx context.Context, command, stdin, cwd string) (CommandResult, error) {
			return CommandResult{}, errors.New("runner broke")
		}))

	if d, err := ok.PreToolUse(ctx, "Bash", nil); err != nil || !d.Allowed {
		t.Fatalf("pre ok = %+v %v", d, err)
	}
	if _, err := fail.PreToolUse(ctx, "Bash", nil); err == nil {
		t.Fatal("pre fail")
	}
	if p, err := ok.PostToolUse(ctx, "Bash", nil, "res"); err != nil || p.Feedback == "" {
		t.Fatalf("post ok = %+v %v", p, err)
	}
	if _, err := fail.PostToolUse(ctx, "Bash", nil, "res"); err == nil {
		t.Fatal("post fail")
	}
	if fb, err := ok.UserPromptSubmit(ctx, "prompt"); err != nil || fb != "feedback" {
		t.Fatalf("ups ok = %q %v", fb, err)
	}
	if _, err := fail.UserPromptSubmit(ctx, "prompt"); err == nil {
		t.Fatal("ups fail")
	}
	if fb, blocked, err := ok.Stop(ctx, "end"); err != nil || fb != "feedback" || blocked {
		t.Fatalf("stop ok = %q %v %v", fb, blocked, err)
	}
	if _, _, err := fail.Stop(ctx, "end"); err == nil {
		t.Fatal("stop fail")
	}
	if fb, err := ok.SessionStart(ctx); err != nil || fb != "feedback" {
		t.Fatalf("start ok = %q %v", fb, err)
	}
	if _, err := fail.SessionStart(ctx); err == nil {
		t.Fatal("start fail")
	}
	if fb, err := ok.SessionEnd(ctx, "exit"); err != nil || fb != "feedback" {
		t.Fatalf("end ok = %q %v", fb, err)
	}
	if _, err := fail.SessionEnd(ctx, "exit"); err == nil {
		t.Fatal("end fail")
	}
	if fb, err := ok.SubagentStart(ctx, "researcher"); err != nil || fb != "feedback" {
		t.Fatalf("substart ok = %q %v", fb, err)
	}
	if _, err := fail.SubagentStart(ctx, "researcher"); err == nil {
		t.Fatal("substart fail")
	}
	if fb, blocked, err := ok.SubagentStop(ctx, "researcher"); err != nil || fb != "feedback" || blocked {
		t.Fatalf("substop ok = %q %v %v", fb, blocked, err)
	}
	if _, _, err := fail.SubagentStop(ctx, "researcher"); err == nil {
		t.Fatal("substop fail")
	}
	if fb, err := ok.Notification(ctx, "tool needs approval"); err != nil || fb != "feedback" {
		t.Fatalf("notify ok = %q %v", fb, err)
	}
	if _, err := fail.Notification(ctx, "x"); err == nil {
		t.Fatal("notify fail")
	}
	if fb, blocked, err := ok.PreCompact(ctx); err != nil || fb != "feedback" || blocked {
		t.Fatalf("precompact ok = %q %v %v", fb, blocked, err)
	}
	if _, _, err := fail.PreCompact(ctx); err == nil {
		t.Fatal("precompact fail")
	}
	if fb, err := ok.PostCompact(ctx); err != nil || fb != "feedback" {
		t.Fatalf("postcompact ok = %q %v", fb, err)
	}
	if _, err := fail.PostCompact(ctx); err == nil {
		t.Fatal("postcompact fail")
	}
	if _, err := ok.PermissionRequest(ctx, "Bash", nil); err != nil {
		t.Fatalf("perm ok: %v", err)
	}
	if _, err := fail.PermissionRequest(ctx, "Bash", nil); err == nil {
		t.Fatal("perm fail")
	}
	if err := ok.PostSampling(ctx, "resp"); err != nil {
		t.Fatalf("sampling ok = %v", err)
	}
	if err := fail.PostSampling(ctx, "resp"); err == nil {
		t.Fatal("sampling fail")
	}
}

// Given an empty config and one with two PreToolUse entries and a Stop
// entry, When Configured summarizes, Then an empty config yields nothing
// and the other reports "PreToolUse(2)..." plus the Stop entry.
func TestConfiguredSummary(t *testing.T) {
	empty := mkRunner(Config{})
	if got := empty.Configured(); len(got) != 0 {
		t.Fatalf("empty = %v", got)
	}
	h := []Hook{{Type: "command", Command: "echo x"}}
	cfg := Config{
		PreToolUse: []Entry{{Hooks: h}, {Hooks: h}},
		Stop:       []Entry{{Hooks: h}},
	}
	r := mkRunner(cfg)
	got := r.Configured()
	if len(got) != 2 || !strings.HasPrefix(got[0], "PreToolUse(2)") {
		t.Fatalf("Configured = %v", got)
	}
}

// Given a PreToolUse entry mixing a "lua" hook with a command hook,
// When PreToolUse fires, Then only the command hook runs (its feedback
// reaches the decision) and the unsupported type is skipped.
func TestUnsupportedHookTypeSkipped(t *testing.T) {
	cfg := Config{
		PreToolUse: []Entry{{Hooks: []Hook{
			{Type: "lua", Command: "echo x"},
			{Type: "command", Command: "echo kept"},
		}}},
	}
	r := mkRunner(cfg)
	d, err := r.PreToolUse(t.Context(), "Bash", nil)
	if err != nil || !strings.Contains(d.Feedback, "kept") {
		t.Fatalf("decision = %+v %v", d, err)
	}
}

// Given an invalid regex matcher and an invalid arg-pattern matcher,
// When compileMatcher runs, Then both fail to compile, while the empty
// glob compiles fine.
func TestMatcherCompileErrors(t *testing.T) {
	if _, err := compileMatcher("[invalid"); err == nil {
		t.Fatal("expected matcher compile error")
	}
	if _, err := compileMatcher("Bash([bad"); err == nil {
		t.Fatal("expected arg-pattern compile error")
	}
	if _, err := globToRegexp(""); err != nil {
		t.Fatalf("empty glob: %v", err)
	}
	_ = errors.New
}

// TestEachEventCoversAllEventFields keeps EachEvent in lockstep with
// Config's field set: Given Config's exported []Entry fields via
// reflection, When EachEvent visits them, Then every field is visited
// exactly once, in struct order, under its field name — and the pointer
// handed to fn really addresses the config (an append through it is
// visible on the field), so a future event field can only be forgotten
// from Config itself, never from EachEvent's consumers.
func TestEachEventCoversAllEventFields(t *testing.T) {
	var cfg Config
	entryType := reflect.TypeOf(Entry{})
	v := reflect.ValueOf(&cfg).Elem()
	var want []string
	for i := range v.Type().NumField() {
		f := v.Type().Field(i)
		if f.PkgPath == "" && f.Type.Kind() == reflect.Slice && f.Type.Elem() == entryType {
			want = append(want, f.Name)
		}
	}
	if len(want) == 0 {
		t.Fatal("Config has no exported []Entry fields to cover")
	}

	var got []string
	cfg.EachEvent(func(name string, entries *[]Entry) {
		got = append(got, name)
		*entries = append(*entries, Entry{Matcher: name})
	})
	if !slices.Equal(got, want) {
		t.Fatalf("EachEvent visited %v, want %v (struct order)", got, want)
	}
	for _, name := range want {
		f := v.FieldByName(name)
		if f.Len() != 1 || f.Index(0).FieldByName("Matcher").String() != name {
			t.Fatalf("field %s not mutated through EachEvent's pointer", name)
		}
	}
}
