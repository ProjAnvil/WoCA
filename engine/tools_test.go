package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/tools"
)

// toolCallAnthropic answers the first /v1/messages call with one tool_use
// block naming the host tool, and every later call with plain text — the
// two-round shape a host-tool run takes.
func toolCallAnthropic(t *testing.T) *httptest.Server {
	t.Helper()
	var calls atomic.Int64
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			fmt.Fprint(w, `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-5","stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"HostEcho"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"Text\":\"ping\"}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"input_tokens":10,"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`)
			return
		}
		fmt.Fprint(w, `event: message_start
data: {"type":"message_start","message":{"id":"msg_2","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-5","stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":10,"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`)
	}))
}

// TestQueryWithTools verifies WithTools host tools reach the agent's
// toolset: Given a declared host tool and a model that calls it,
// When the turn runs, Then the tool_use round invokes the injected tool
// exactly once, its result is observable on the event stream, and the
// follow-up text finishes the run.
func TestQueryWithTools(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	srv := toolCallAnthropic(t)
	defer srv.Close()

	var invocations atomic.Int64
	hostTool := tools.MustTool(coretools.FromFunc("HostEcho", "Echo the text back, prefixed.",
		func(_ context.Context, args struct{ Text string }) (coretools.Result, error) {
			invocations.Add(1)
			return coretools.Result{Content: "echo: " + args.Text}, nil
		}))

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	s, err := Query(ctx, "use the host tool",
		WithProvider("anthropic"),
		WithModel("claude-sonnet-4-5"),
		WithAPIKey("test-key"),
		WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
		WithPermissionMode("bypassPermissions"),
		WithTools(HostTool(hostTool, tools.CatRead)),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var res *Result
	var toolOutputs []string
	for ev := range s.Events() {
		switch ev.Type {
		case EventUser:
			toolOutputs = append(toolOutputs, ev.Message.Content)
		case EventResult:
			res = ev.Result
		}
	}
	if res == nil {
		t.Fatal("no result event")
	}
	if res.IsError {
		t.Fatalf("run errored: %s", res.ErrorText)
	}
	if got := invocations.Load(); got != 1 {
		t.Fatalf("host tool invoked %d times, want 1", got)
	}
	joined := strings.Join(toolOutputs, "|")
	if !strings.Contains(joined, "echo: ping") {
		t.Fatalf("tool result missing from stream; messages: %s", joined)
	}
	if res.Text != "done" {
		t.Fatalf("result text = %q, want %q", res.Text, "done")
	}
}
