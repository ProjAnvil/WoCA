package hooks

import (
	"testing"
)

// Given a SessionEnd hook, When the session ends with reason "exit",
// Then its stdout is returned and the event carried the stop reason.
func TestSessionEndPassesReason(t *testing.T) {
	cfg := Config{SessionEnd: []Entry{{Hooks: []Hook{{Type: "command", Command: "cleanup"}}}}}
	var seen []Event
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
		map[string]CommandResult{"cleanup": {Stdout: "cleaned"}}, &seen,
	)))
	out, err := r.SessionEnd(t.Context(), "exit")
	if err != nil {
		t.Fatal(err)
	}
	if out != "cleaned" {
		t.Fatalf("output = %q", out)
	}
	if len(seen) != 1 || seen[0].StopReason != "exit" {
		t.Fatalf("event = %+v", seen)
	}
}

// Given permission hooks returning exit 2, "allow", "APPROVE", "deny",
// empty stdout, and unrelated text, When PermissionRequest evaluates each,
// Then the decisions map to deny / allow (case-insensitive) / deny /
// no-opinion / defer while the event always carried the tool name and
// input.
func TestPermissionRequestDecisions(t *testing.T) {
	cases := []struct {
		name   string
		result CommandResult
		want   string
	}{
		{"exit2 denies", CommandResult{Stdout: "policy says no", ExitCode: 2}, "deny"},
		{"stdout allow", CommandResult{Stdout: "allow"}, "allow"},
		{"stdout APPROVE case-insensitive", CommandResult{Stdout: "APPROVE\n"}, "allow"},
		{"stdout deny", CommandResult{Stdout: "deny"}, "deny"},
		{"no opinion", CommandResult{Stdout: ""}, ""},
		{"unrelated text defers", CommandResult{Stdout: "logged for review"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{PermissionRequest: []Entry{{Matcher: "Bash", Hooks: []Hook{{Type: "command", Command: "decide"}}}}}
			var seen []Event
			r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
				map[string]CommandResult{"decide": tc.result}, &seen,
			)))
			d, err := r.PermissionRequest(t.Context(), "Bash", map[string]any{"command": "ls"})
			if err != nil {
				t.Fatal(err)
			}
			if d.Decision != tc.want {
				t.Fatalf("decision = %q, want %q", d.Decision, tc.want)
			}
			if len(seen) != 1 || seen[0].ToolName != "Bash" || seen[0].ToolInput["command"] != "ls" {
				t.Fatalf("event = %+v", seen)
			}
		})
	}
}

// Given a PermissionRequest entry scoped to Bash(git *), When a git
// command and then a curl command request permission, Then the git call
// is pre-approved by the hook and the non-matching call defers without
// the hook even running.
func TestPermissionRequestMatcherScopes(t *testing.T) {
	cfg := Config{PermissionRequest: []Entry{{Matcher: "Bash(git *)", Hooks: []Hook{{Type: "command", Command: "ok"}}}}}
	var seen []Event
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(
		map[string]CommandResult{"ok": {Stdout: "allow"}}, &seen,
	)))
	// Matching command pre-approved.
	d, err := r.PermissionRequest(t.Context(), "Bash", map[string]any{"command": "git push"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Decision != "allow" {
		t.Fatalf("git push should be pre-approved: %+v", d)
	}
	// Non-matching command: hook not even run.
	d, err = r.PermissionRequest(t.Context(), "Bash", map[string]any{"command": "curl example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Decision != "" || len(seen) != 1 {
		t.Fatalf("non-matching call should defer: %+v seen=%d", d, len(seen))
	}
}

// Given a PostSampling hook, When the model response text is posted,
// Then the event carried it as the message.
func TestPostSamplingReceivesResponse(t *testing.T) {
	cfg := Config{PostSampling: []Entry{{Hooks: []Hook{{Type: "command", Command: "log"}}}}}
	var seen []Event
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(fakeRunner(nil, &seen)))
	if err := r.PostSampling(t.Context(), "the model said this"); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0].Message != "the model said this" {
		t.Fatalf("event = %+v", seen)
	}
}
