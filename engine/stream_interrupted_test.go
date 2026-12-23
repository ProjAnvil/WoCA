// Finish-signal integration (fork v0.17.0, #42321): BuildModel pins
// WithRequireFinishSignal(true) on both providers, so a provider stream that
// ends without its terminal event fails the turn with the
// stream_interrupted subtype instead of silently returning a truncated reply.
package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// truncatedAnthropic serves one SSE turn that cuts off after a text delta —
// no message_stop, connection closed mid-stream.
func truncatedAnthropic(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `event: message_start
data: {"type":"message_start","message":{"id":"msg_x","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-5","stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial answ"}}

`)
		// No message_stop: the stream simply ends.
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestTruncatedStreamSurfacesSubtype: Given a provider stream cut off
// after a text delta (no message_stop), When the turn ends, Then the
// finish-signal pin (WithRequireFinishSignal on both providers) fails the
// turn with the stream_interrupted subtype instead of silently returning
// the truncated reply.
func TestTruncatedStreamSurfacesSubtype(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	srv := truncatedAnthropic(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	s, err := Query(ctx, "say hi",
		WithProvider("anthropic"),
		WithModel("claude-sonnet-4-5"),
		WithAPIKey("test-key"),
		WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var res *Result
	for ev := range s.Events() {
		if ev.Type == EventResult {
			res = ev.Result
		}
	}
	if res == nil {
		t.Fatal("no result event")
	}
	if !res.IsError {
		t.Fatalf("truncated stream must error, got text %q", res.Text)
	}
	if res.Subtype != "stream_interrupted" {
		t.Fatalf("subtype = %q, want stream_interrupted (error: %s)", res.Subtype, res.ErrorText)
	}
}
