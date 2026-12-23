// The dedup ruling's proof (spec §6.4, RULED 2026-12-09): NO middleware
// seam ships — a ToolGuard that denies duplicate identical calls covers
// kbcli's dedupeToolCallsMiddleware need, protocol-safe (every
// tool_call_id still gets its tool result).
package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/tools"
)

// dedupeGuard is the reference dedup-by-deny guard: the first call of a
// name+args signature runs; later identical calls are denied with a
// pointer to the first — their tool result is the deny reason, so the
// tool_use/tool_result pairing stays intact.
type dedupeGuard struct {
	mu   sync.Mutex
	seen map[string]string // signature -> first call id
}

func (d *dedupeGuard) Name() string { return "dedupe" }

func (d *dedupeGuard) BeforeTool(ctx context.Context, call ToolCallInfo) ToolDecision {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.seen == nil {
		d.seen = map[string]string{}
	}
	sig := call.Name + "\x00" + fmt.Sprint(call.Args)
	if first, dup := d.seen[sig]; dup {
		return DenyTool(fmt.Sprintf("duplicate of call %s (%s): reuse that result", first, call.Name))
	}
	d.seen[sig] = call.ID
	return AllowTool()
}

func (d *dedupeGuard) AfterTool(ctx context.Context, call ToolCallInfo, result ToolResultInfo) ToolPostDecision {
	return ToolPostDecision{}
}

// dupToolCallAnthropic serves ONE assistant message carrying two
// IDENTICAL tool_use blocks (same tool, same args, different ids), then a
// closing text reply.
func dupToolCallAnthropic(t *testing.T) *httptest.Server {
	t.Helper()
	var calls atomic.Int64
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			fmt.Fprint(w, `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-5","stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_a","name":"kb_search"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"woca\"}"}}

event: content_block_stop
data: {"type":"content_block_stop"}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_b","name":"kb_search"}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"woca\"}"}}

event: content_block_stop
data: {"type":"content_block_stop"}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"input_tokens":10,"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`)
			return
		}
		fmt.Fprint(w, textReply("done"))
	}))
}

// TestDedupByDenyGuard: Given a model emitting two IDENTICAL tool_use
// blocks and the dedupe-by-deny guard, When the run executes the pair,
// Then the tool runs exactly once, the duplicate is denied with a pointer
// to the first call, and BOTH tool_call_ids get their tool results — the
// protocol pairing stays intact without a middleware seam (spec §6.4).
func TestDedupByDenyGuard(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := dupToolCallAnthropic(t)

	var execs atomic.Int32
	kbSearch := tools.MustTool(coretools.FromFunc("kb_search", "search the kb",
		func(ctx context.Context, args map[string]any) (any, error) {
			execs.Add(1)
			return "host-tool-ok", nil
		}))

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := NewSession(ctx,
		WithProvider("anthropic"), WithModel("claude-sonnet-4-5"), WithAPIKey("k"), WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
		WithPermissionMode("bypassPermissions"),
		WithTools(HostTool(kbSearch, tools.CatRead)),
		WithPlugins(&dedupeGuard{}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	evs, err := s.Ask(ctx, "search woca twice")
	if err != nil {
		t.Fatal(err)
	}
	var results []string
	var res *Result
	for ev := range evs {
		switch ev.Type {
		case EventUser:
			results = append(results, ev.Message.Content)
		case EventResult:
			res = ev.Result
		}
	}
	if res == nil || res.IsError {
		t.Fatalf("turn must complete, got %+v", res)
	}
	if got := execs.Load(); got != 1 {
		t.Fatalf("duplicate call executed the tool %d times, want exactly 1", got)
	}
	if len(results) != 2 {
		t.Fatalf("want TWO tool results (one per tool_call_id, protocol pairing), got %d: %q", len(results), results)
	}
	if results[0] != "host-tool-ok" {
		t.Fatalf("first result = %q, want the tool output", results[0])
	}
	if len(results[1]) == 0 || results[1] == "host-tool-ok" {
		t.Fatalf("second result must be the deny feedback, got %q", results[1])
	}
}
