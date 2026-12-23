package agent

// Session grants (design §3.3): an "allow for session" approval answer keys
// the grant by Bash command prefix, WebFetch domain or WebSearch query prefix,
// and every later gate evaluation consults the session's grants AFTER the
// explicit permission rules (deny and ask always win) and BEFORE the mode
// arms. These tests pin the key shapes, the mutators' copy-on-write contract
// (Task 2's aliasing fix), the gate ordering, and speculativeAllowed's grant
// consultation (§3.1: "grants consulted here AND in speculativeAllowed").

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/permissions"
	"github.com/projanvil/woca/engine/tools"
)

// Given calls across Bash (segments, whitespace, empty/missing), WebFetch
// (hosts, ports, casing, unparseable), WebSearch (queries), the file plane
// (descending paths, root files, notebooks, escaping/absolute paths), and
// other tools,
// When GrantKey keys each,
// Then Bash keys its first two command segments with a star, WebFetch keys
// the lowercased host (no port), WebSearch its first two query words, a
// descending write grants its top directory and a root file exactly itself,
// and non-grantable inputs (empty, escaping, absolute, other tools) key "".
func TestGrantKeyShapes(t *testing.T) {
	cases := []struct {
		name string
		call messages.ToolCall
		want string
	}{
		{
			name: "bash first two segments plus star",
			call: messages.ToolCall{Name: "Bash", Args: map[string]any{"command": "git push --force origin main"}},
			want: "bash:git push*",
		},
		{
			name: "bash single segment still grantable",
			call: messages.ToolCall{Name: "Bash", Args: map[string]any{"command": "make"}},
			want: "bash:make*",
		},
		{
			name: "bash whitespace normalized",
			call: messages.ToolCall{Name: "Bash", Args: map[string]any{"command": "  ls   -la /tmp "}},
			want: "bash:ls -la*",
		},
		{
			name: "bash empty command not grantable",
			call: messages.ToolCall{Name: "Bash", Args: map[string]any{"command": "   "}},
			want: "",
		},
		{
			name: "bash missing command not grantable",
			call: messages.ToolCall{Name: "Bash", Args: map[string]any{}},
			want: "",
		},
		{
			name: "webfetch host",
			call: messages.ToolCall{Name: "WebFetch", Args: map[string]any{"url": "https://example.com/a/b?x=1"}},
			want: "domain:example.com",
		},
		{
			name: "webfetch port not part of the domain key",
			call: messages.ToolCall{Name: "WebFetch", Args: map[string]any{"url": "http://localhost:3000/docs"}},
			want: "domain:localhost",
		},
		{
			// Task 3 review ruling #2: hosts are case-insensitive; the key is
			// lowercased so an approval stored from one casing matches every
			// later casing of the same site.
			name: "webfetch host lowercased into the key",
			call: messages.ToolCall{Name: "WebFetch", Args: map[string]any{"url": "https://EXAMPLE.com/a/b?x=1"}},
			want: "domain:example.com",
		},
		{
			name: "webfetch unparseable url not grantable",
			call: messages.ToolCall{Name: "WebFetch", Args: map[string]any{"url": "not a url"}},
			want: "",
		},
		{
			name: "websearch first two query words",
			call: messages.ToolCall{Name: "WebSearch", Args: map[string]any{"query": "latest AI news today"}},
			want: "websearch:latest AI*",
		},
		{
			name: "websearch single word",
			call: messages.ToolCall{Name: "WebSearch", Args: map[string]any{"query": "gophers"}},
			want: "websearch:gophers*",
		},
		{
			name: "websearch empty query not grantable",
			call: messages.ToolCall{Name: "WebSearch", Args: map[string]any{"query": "  "}},
			want: "",
		},
		{
			// The file plane (deepagents borrow): approving one write grants
			// its top directory, a root file grants exactly itself.
			name: "write descending path grants its top directory",
			call: messages.ToolCall{Name: "Write", Args: map[string]any{"file_path": "src/parse/x.go", "content": "y"}},
			want: "file:src/*",
		},
		{
			name: "edit root file grants exactly itself",
			call: messages.ToolCall{Name: "Edit", Args: map[string]any{"file_path": "notes.txt", "old_string": "a", "new_string": "b"}},
			want: "file:notes.txt",
		},
		{
			name: "notebook edit keyed on notebook_path",
			call: messages.ToolCall{Name: "NotebookEdit", Args: map[string]any{"notebook_path": "nb/analysis.ipynb", "new_source": "x"}},
			want: "file:nb/*",
		},
		{
			name: "write without file_path not grantable",
			call: messages.ToolCall{Name: "Write", Args: map[string]any{"content": "y"}},
			want: "",
		},
		{
			name: "write escaping the workspace not grantable",
			call: messages.ToolCall{Name: "Write", Args: map[string]any{"file_path": "../outside.txt", "content": "y"}},
			want: "",
		},
		{
			name: "write absolute path not grantable",
			call: messages.ToolCall{Name: "Write", Args: map[string]any{"file_path": "/etc/passwd", "content": "y"}},
			want: "",
		},
		{
			name: "other tools not grantable",
			call: messages.ToolCall{Name: "KillShell", Args: map[string]any{"id": "x"}},
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := GrantKey(tc.call); got != tc.want {
				t.Fatalf("GrantKey(%s) = %q, want %q", tc.call.Name, got, tc.want)
			}
		})
	}
}

// TestGrantMutatorsCopyOnWrite pins the SessionPolicySource grant contract
// (Task 2's aliasing fix): given grants added to the base and a snapshot
// taken by For,
// When further mutations land and named sessions enter the picture,
// Then snapshots never share (or observe) the live grants map — mutations
// are copy-on-write — the "" session writes the inherited base, a named
// session reads the base until its entry exists and then freezes that
// inheritance, RevokeGrant removes exactly the named key and revoking an
// absent key creates no entry, and the empty key is never stored.
func TestGrantMutatorsCopyOnWrite(t *testing.T) {
	src := NewPerSessionPolicySource(config.ModeDefault)

	src.AddGrant("", "bash:make*")
	if got := src.ListGrants(""); !slices.Equal(got, []string{"bash:make*"}) {
		t.Fatalf("ListGrants(\"\") = %v, want [bash:make*]", got)
	}

	// Snapshot isolation: a policy returned by For must not observe (or
	// alias) later mutations — the exact Task 2 aliasing defect.
	p := src.For("")
	src.AddGrant("", "bash:go test*")
	if _, leaked := p.Grants["bash:go test*"]; leaked {
		t.Fatal("For aliased the live grants map: a later AddGrant showed up in the snapshot")
	}
	if got := src.ListGrants(""); !slices.Equal(got, []string{"bash:go test*", "bash:make*"}) {
		t.Fatalf("ListGrants(\"\") after second grant = %v, want sorted [bash:go test* bash:make*]", got)
	}

	// A named session without an entry reads the base (the inheritance rule,
	// same as For)...
	if got := src.ListGrants("s1"); !slices.Equal(got, []string{"bash:go test*", "bash:make*"}) {
		t.Fatalf("ListGrants(s1) = %v, want the base grants while s1 has no entry", got)
	}
	// ...and creating the entry (any named-session write) freezes that
	// inheritance: later base grants must not reach it.
	src.SetMode("s1", config.ModeReadOnly)
	src.AddGrant("", "domain:example.com")
	if got := src.ListGrants("s1"); slices.Contains(got, "domain:example.com") {
		t.Fatalf("base grant leaked into session s1: %v", got)
	}
	src.AddGrant("s1", "websearch:go*")
	if got := src.ListGrants(""); slices.Contains(got, "websearch:go*") {
		t.Fatalf("session grant leaked into the base: %v", got)
	}

	// Revoke removes exactly the named key.
	src.RevokeGrant("s1", "websearch:go*")
	if got := src.ListGrants("s1"); !slices.Equal(got, []string{"bash:go test*", "bash:make*"}) {
		t.Fatalf("ListGrants(s1) after revoke = %v, want the two seeded keys", got)
	}
	// Revoking an absent key is a no-op — and must not create an entry (a
	// created entry would freeze the base and hide later base grants).
	src.RevokeGrant("s1", "domain:nope.example")
	src.RevokeGrant("never-seen", "bash:make*")
	src.AddGrant("", "bash:late*")
	if got := src.ListGrants("never-seen"); !slices.Contains(got, "bash:late*") {
		t.Fatalf("revoke created an entry for never-seen (later base grant invisible): %v", got)
	}

	// The empty key is unmatchable by construction (GrantKey returns "" for
	// non-grantable tools); mutators must not store it.
	src.AddGrant("", "")
	if got := src.ListGrants(""); slices.Contains(got, "") {
		t.Fatalf("empty grant key stored: %v", got)
	}
}

// TestDefaultSourceGrantsAgentGlobal pins the default adapter: given an
// agent with no injected store,
// When a grant is added and a snapshot taken,
// Then grants live on the agent's own fields and the gate sees them (the
// granted call is allowed), the adapter's For stays snapshot-isolated, and
// the TUI/CLI single-session surface keeps working.
func TestDefaultSourceGrantsAgentGlobal(t *testing.T) {
	a := &Agent{mode: config.ModeDefault, perms: nil}
	src := a.PolicySource()
	call := messages.ToolCall{ID: "1", Name: "Bash", Args: map[string]any{"command": "make test"}}
	src.AddGrant("", GrantKey(call))
	if got := src.ListGrants(""); !slices.Equal(got, []string{GrantKey(call)}) {
		t.Fatalf("default source ListGrants = %v", got)
	}
	// Snapshot isolation through the adapter too.
	p := src.For("")
	src.AddGrant("", "bash:other*")
	if _, leaked := p.Grants["bash:other*"]; leaked {
		t.Fatal("default source For aliased the live grants map")
	}
	if ok, err := a.checkPermission(t.Context(), call); err != nil || !ok {
		t.Fatalf("granted call via default source = %v/%v, want allowed", ok, err)
	}
}

// TestGrantSuppressesReAsk pins the once-vs-session behavior end to end:
// given a default-mode non-read-only Bash call asked in round 1 and
// approved for the session THROUGH the envelope (Task 5's Grant field),
// When the identical call runs in round 2,
// Then it does not ask again — the session grant suppresses the re-ask and
// both rounds execute their command.
func TestGrantSuppressesReAsk(t *testing.T) {
	workdir := t.TempDir()
	marker := filepath.Join(workdir, "marker.txt")
	bashCall := func(id string) messages.ToolCall {
		return messages.ToolCall{ID: id, Name: "Bash", Args: map[string]any{"command": "touch marker.txt"}}
	}
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{bashCall("1")}},
			messages.AI("did it once"),
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{bashCall("2")}},
			messages.AI("did it twice"),
		),
	)
	src := NewPerSessionPolicySource(config.ModeDefault)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(workdir),
		SystemPrompt:   "t",
		PermissionMode: config.ModeDefault,
		PolicySource:   src,
		WorkDir:        workdir,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Round 1: default mode + a non-read-only command must ask.
	_, err = a.Invoke(t.Context(), []messages.Message{messages.Human("touch the marker")}, "grants-t1")
	ie := interruptFromError(t, err)
	req, ok := ie.Value.(ApprovalRequest)
	if !ok || len(req.Asks) != 1 || req.Asks[0].ToolName != "Bash" {
		t.Fatalf("round 1 interrupt = %#v, want one Bash ask", ie.Value)
	}
	// Approve for the session THROUGH the envelope (Task 5's Grant field).
	if _, err := a.Resume(t.Context(), "grants-t1", ApprovalAnswer{Decisions: map[string]AskDecision{
		req.Asks[0].CallID: {Outcome: OutcomeAllow, Grant: GrantSession},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("approved round-1 command did not run: %v", err)
	}

	// Seed the session grant exactly as the Task 5 "allow for session"
	// answer will (the same mutator write).
	src.AddGrant("", GrantKey(bashCall("2")))

	// Round 2: the identical command must not ask again.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("touch it again")}, "grants-t2")
	if err != nil {
		t.Fatalf("second identical call interrupted or failed: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("granted round-2 command did not run: %v", err)
	}
	if got := out[len(out)-1].Content; got != "did it twice" {
		t.Fatalf("round 2 final message = %q", got)
	}
}

// TestPlainAllowAnswerIsOncePerCall pins the once-semantics of a plain
// allow (Task 3 review ruling #3): given a permission ask answered "y"
// WITHOUT a grant,
// When the identical call runs in round 2,
// Then it asks again — a plain allow permits only that call, and only an
// explicit "allow for session" answer may add a grant (pinned so Task 5's
// approval envelope cannot regress it).
func TestPlainAllowAnswerIsOncePerCall(t *testing.T) {
	workdir := t.TempDir()
	marker := filepath.Join(workdir, "marker.txt")
	bashCall := func(id string) messages.ToolCall {
		return messages.ToolCall{ID: id, Name: "Bash", Args: map[string]any{"command": "touch marker.txt"}}
	}
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{bashCall("1")}},
			messages.AI("did it once"),
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{bashCall("2")}},
			messages.AI("did it twice"),
		),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(workdir),
		SystemPrompt:   "t",
		PermissionMode: config.ModeDefault,
		WorkDir:        workdir,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Round 1: default mode + a non-read-only command asks; answer a plain
	// allow (Grant stays none).
	_, err = a.Invoke(t.Context(), []messages.Message{messages.Human("touch the marker")}, "once-t1")
	ie := interruptFromError(t, err)
	req, ok := ie.Value.(ApprovalRequest)
	if !ok || len(req.Asks) != 1 || req.Asks[0].ToolName != "Bash" {
		t.Fatalf("round 1 interrupt = %#v, want one Bash ask", ie.Value)
	}
	if _, err := a.Resume(t.Context(), "once-t1", ApprovalAnswer{Decisions: map[string]AskDecision{
		req.Asks[0].CallID: {Outcome: OutcomeAllow},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("approved round-1 command did not run: %v", err)
	}

	// Round 2: the identical command must ask again — the plain allow created
	// no session grant.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	_, err = a.Invoke(t.Context(), []messages.Message{messages.Human("touch it again")}, "once-t2")
	ie = interruptFromError(t, err)
	if req, ok := ie.Value.(ApprovalRequest); !ok || len(req.Asks) != 1 || req.Asks[0].ToolName != "Bash" {
		t.Fatalf("round 2 interrupt = %#v, want a second Bash ask (plain allow is once)", ie.Value)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("SESSION GRANT LEAK: the second identical call ran without asking after a plain once-allow")
	}
}

// TestDenyRuleBeatsSessionGrant pins review-focus #2: given a Bash call
// with both a deny rule and a session grant,
// When the gate and speculativeAllowed evaluate it,
// Then the grant never overrides the explicit deny — the gate consults
// grants only after the explicit rules, and a denied call never pre-starts.
func TestDenyRuleBeatsSessionGrant(t *testing.T) {
	src := NewPerSessionPolicySource(config.ModeDefault)
	a := &Agent{mode: config.ModeDefault, perms: &permissions.Rules{Deny: []string{"Bash"}}}
	a.policy = src
	call := messages.ToolCall{ID: "d1", Name: "Bash", Args: map[string]any{"command": "touch x.txt"}}
	src.AddGrant("", GrantKey(call))
	if ok, err := a.checkPermission(t.Context(), call); err != nil || ok {
		t.Fatalf("deny rule vs session grant = %v/%v, want denied without asking", ok, err)
	}
	// Same ordering in speculativeAllowed: a denied call never pre-starts,
	// grant or not.
	if a.speculativeAllowed(t.Context(), call) {
		t.Fatal("denied call speculatively dispatched despite the deny rule")
	}
}

// TestAskRuleStillAsksWithGrant: given a Bash call with both an ask rule
// and a session grant,
// When the gate and speculativeAllowed evaluate it,
// Then the explicit ask wins — the grant may only lift the mode-arm ask,
// never an explicit ask, and the call still never pre-runs.
func TestAskRuleStillAsksWithGrant(t *testing.T) {
	src := NewPerSessionPolicySource(config.ModeDefault)
	a := &Agent{mode: config.ModeDefault, perms: &permissions.Rules{Ask: []string{"Bash"}}}
	a.policy = src
	call := messages.ToolCall{ID: "a1", Name: "Bash", Args: map[string]any{"command": "make test"}}
	src.AddGrant("", GrantKey(call))
	askOutsideRun(t, func() {
		_, _ = a.checkPermission(t.Context(), call)
	})
	// And speculativeAllowed keeps refusing to pre-run an ask-rule call.
	if a.speculativeAllowed(t.Context(), call) {
		t.Fatal("ask-rule call speculatively dispatched despite the ask rule")
	}
}

// TestSpeculativeAllowedHonorsGrant pins §3.1's "grants consulted here AND
// in speculativeAllowed": given granted read-only Bash and WebFetch calls,
// a granted non-read-only write, and another session's grant,
// When speculativeAllowed and the gate evaluate each,
// Then grants occupy the same slot as in the gate — after the explicit
// rules, before the read-only classification: granted read-only calls
// still speculate and pass the gate, the granted write never speculates
// (speculation stays read-only-gated whatever permitted it) but the gate
// allows it, and grants stay session-scoped (no cross-session leak).
func TestSpeculativeAllowedHonorsGrant(t *testing.T) {
	src := NewPerSessionPolicySource(config.ModeDefault)
	a := &Agent{mode: config.ModeDefault, perms: nil}
	a.policy = src
	ctx := WithSessionPolicy(t.Context(), "spec", src)

	// A classifier-read-only Bash with a grant still speculates (it did
	// before grants; the consultation must not break it).
	roBash := messages.ToolCall{ID: "1", Name: "Bash", Args: map[string]any{"command": "git status --short"}}
	src.AddGrant("spec", GrantKey(roBash))
	if !a.speculativeAllowed(ctx, roBash) {
		t.Fatal("granted classifier-read-only Bash must still speculate")
	}
	if ok, err := a.checkPermission(ctx, roBash); err != nil || !ok {
		t.Fatalf("granted read-only bash at the gate = %v/%v, want allowed", ok, err)
	}

	// A granted WebFetch speculates (CatWeb is classifier-read-only).
	fetch := messages.ToolCall{ID: "2", Name: "WebFetch", Args: map[string]any{"url": "https://example.com/x"}}
	src.AddGrant("spec", GrantKey(fetch))
	if !a.speculativeAllowed(ctx, fetch) {
		t.Fatal("granted WebFetch must speculate")
	}

	// A granted NON-read-only call never speculates: speculation stays
	// read-only-gated whatever permitted it (a restarted stream would have
	// executed the call twice) — the grant only removes the gate's ask.
	write := messages.ToolCall{ID: "3", Name: "Bash", Args: map[string]any{"command": "touch w.txt"}}
	src.AddGrant("spec", GrantKey(write))
	if a.speculativeAllowed(ctx, write) {
		t.Fatal("granted non-read-only call must not speculate")
	}
	if ok, err := a.checkPermission(ctx, write); err != nil || !ok {
		t.Fatalf("granted write at the gate = %v/%v, want allowed (the grant replaces the ask)", ok, err)
	}

	// Grants stay session-scoped: another session's grant is invisible to
	// this run's policy.
	other := messages.ToolCall{ID: "4", Name: "Bash", Args: map[string]any{"command": "rm -rf /tmp/nope"}}
	src.AddGrant("other", GrantKey(other))
	if _, leaked := src.For("spec").Grants[GrantKey(other)]; leaked {
		t.Fatal("session 'other' grant leaked into session 'spec'")
	}
	if a.speculativeAllowed(ctx, other) {
		t.Fatal("cross-session grant enabled speculation")
	}
}

// TestPlanBeatsBypassDirect (parked from Task 4): given a bypass-mode
// session with the plan flag on and a non-read-only call,
// When evalPermission evaluates it and again after the flag flips off,
// Then enforced plan mode overrides even bypass — the ask routes (never
// silently allowed; the hooks node turns it into an ApprovalRequest) —
// while post-approval bypass allows the same call outright.
func TestPlanBeatsBypassDirect(t *testing.T) {
	src := NewPerSessionPolicySource(config.ModeBypass)
	a := &Agent{mode: config.ModeBypass}
	a.policy = src
	ctx := WithSessionPolicy(t.Context(), "plan-bypass", src)
	call := messages.ToolCall{ID: "pb1", Name: "Bash", Args: map[string]any{"command": "touch x.txt"}}
	src.SetPlan("plan-bypass", true)

	allow, _ := a.evalPermission(ctx, call)
	if allow {
		t.Fatal("PLAN LEAK: plan=true over bypass allowed a non-read-only call (plan outranks the mode)")
	}

	// Once the plan flag flips off (ExitPlanMode approved), bypass allows
	// the same call outright.
	src.SetPlan("plan-bypass", false)
	allow, ask := a.evalPermission(ctx, call)
	if !allow || ask {
		t.Fatalf("bypass after plan approval = allow=%v ask=%v, want allowed", allow, ask)
	}
}

// TestSpeculativeGrantPlanClampDirect (parked from Task 4): given a
// plan-flag session with granted write and read calls,
// When speculativeAllowed and evalPermission evaluate each,
// Then a session grant never lifts the plan-mode restriction in the
// speculative path — the read-only clamp holds and plan denies before
// grants lift — while granted read-only calls still speculate.
func TestSpeculativeGrantPlanClampDirect(t *testing.T) {
	src := NewPerSessionPolicySource(config.ModeDefault)
	a := &Agent{mode: config.ModeDefault}
	a.policy = src
	ctx := WithSessionPolicy(t.Context(), "plan-clamp", src)
	write := messages.ToolCall{ID: "pc1", Name: "Bash", Args: map[string]any{"command": "touch y.txt"}}
	read := messages.ToolCall{ID: "pc2", Name: "Bash", Args: map[string]any{"command": "git status --short"}}
	src.AddGrant("plan-clamp", GrantKey(write))
	src.AddGrant("plan-clamp", GrantKey(read))
	src.SetPlan("plan-clamp", true)

	if a.speculativeAllowed(ctx, write) {
		t.Fatal("PLAN LEAK: granted non-read-only call speculated under plan=true")
	}
	if allow, ask := a.evalPermission(ctx, write); allow {
		t.Fatalf("PLAN LEAK: granted non-read-only call allowed (ask=%v) under plan=true — plan must deny before grants lift", ask)
	}
	// Read-only stays fine under plan, grant or no grant.
	if !a.speculativeAllowed(ctx, read) {
		t.Fatal("granted classifier-read-only call must still speculate under plan=true")
	}
}
