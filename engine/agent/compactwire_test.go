package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
)

// wireRequest is the shape of an Anthropic Messages request the compacted
// history must produce.
type wireRequest struct {
	// Stream is the request's stream flag: a summarization sets it, like
	// the conversation's own requests.
	Stream     bool   `json:"stream"`
	SystemText string `json:"system"`
	Messages   []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

// blocks returns a wire message's content as a block array (nil for a bare
// string content).
func (w wireRequest) blocks(i int) []map[string]any {
	var blocks []map[string]any
	_ = json.Unmarshal(w.Messages[i].Content, &blocks)
	return blocks
}

// firstBlock returns the type of a wire message's first content block
// ("text" for a bare string content).
func (w wireRequest) firstBlock() string {
	if len(w.Messages) == 0 {
		return ""
	}
	if blocks := w.blocks(0); len(blocks) > 0 {
		t, _ := blocks[0]["type"].(string)
		return t
	}
	return "text"
}

// firstUserText returns the plain text of the first user message.
func (w wireRequest) firstUserText() string {
	for i, msg := range w.Messages {
		if msg.Role != "user" {
			continue
		}
		var text string
		if json.Unmarshal(msg.Content, &text) == nil {
			return text
		}
		var sb strings.Builder
		for _, block := range w.blocks(i) {
			if t, ok := block["text"].(string); ok {
				sb.WriteString(t)
			}
		}
		return sb.String()
	}
	return ""
}

// writeAnthropicText answers an Anthropic Messages stream with one text
// block holding text.
func writeAnthropicText(w http.ResponseWriter, text string) {
	flusher, _ := w.(http.Flusher)
	emit := func(event string, v any) {
		data, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
		if flusher != nil {
			flusher.Flush()
		}
	}
	emit("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_wire", "type": "message", "role": "assistant", "model": "glm-4.6", "content": []any{},
		"usage": map[string]int{"input_tokens": 16, "output_tokens": 1},
	}})
	emit("content_block_start", map[string]any{
		"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""},
	})
	emit("content_block_delta", map[string]any{
		"type": "content_block_delta", "index": 0, "delta": map[string]string{"type": "text_delta", "text": text},
	})
	emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	emit("message_delta", map[string]any{
		"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil},
		"usage": map[string]int{"output_tokens": 4},
	})
	emit("message_stop", map[string]any{"type": "message_stop"})
}

// TestCompactedHistoryReachesTheAnthropicWire: given histories whose budget
// cut lands on a tool result, that end in tool results, and that cut an
// assistant reply before a user message,
// When the real partner client builds the Anthropic Messages request (which
// takes system text only at the top and a tool result only right behind its
// issuing assistant turn — GLM, DeepSeek and Anthropic all ride that
// protocol) against a recording local double,
// Then the compacted history reaches the wire with the summary folded into
// the top-level system field alongside the prompt and a tail that opens
// legally (assistant:text, assistant:tool_use, user:text respectively).
func TestCompactedHistoryReachesTheAnthropicWire(t *testing.T) {
	bigCall := func(ids ...string) messages.Message {
		m := messages.Message{Role: messages.RoleAI}
		for _, id := range ids {
			m.ToolCalls = append(m.ToolCalls, messages.ToolCall{
				ID: id, Name: "Read",
				Args: map[string]any{"file_path": strings.Repeat("word ", 200)},
			})
		}
		return m
	}
	cases := []struct {
		name    string
		history []messages.Message
		// wantOpen is the wire shape the tail must open with.
		wantOpen string
	}{
		{
			// The budget cut lands on the tool result: it is summarized
			// with its call, and the tail opens at the next message.
			name: "cut on a tool result",
			history: []messages.Message{
				messages.Human("an old question"), bigCall("t1"), messages.Tool("t1", "ok"), messages.AI("done"),
			},
			wantOpen: "assistant:text",
		},
		{
			// The history ends in tool results: the tail opens with the
			// call that issued them.
			name: "history ends in tool results",
			history: []messages.Message{
				messages.Human("an old question"), bigCall("t1", "t2"), messages.Tool("t1", "ok"), messages.Tool("t2", "ok"),
			},
			wantOpen: "assistant:tool_use",
		},
		{
			// The budget cut lands on an assistant reply and a user
			// message follows: the cut moves on to it.
			name: "cut on an assistant reply",
			history: []messages.Message{
				messages.Human("an old question " + strings.Repeat("word ", 150)),
				messages.AI("an old reply"),
				messages.Human("the next question"),
			},
			wantOpen: "user:text",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu       sync.Mutex
				captured []wireRequest
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				var req wireRequest
				if err := json.Unmarshal(body, &req); err != nil {
					t.Errorf("request is not JSON: %v", err)
				}
				mu.Lock()
				captured = append(captured, req)
				mu.Unlock()
				// The request is what this test is about; the reply ends
				// the run.
				http.Error(w, `{"type":"error","error":{"type":"api_error","message":"test double"}}`, http.StatusBadRequest)
			}))
			defer srv.Close()

			m, err := config.BuildModel(config.Config{
				Provider: config.ProviderAnthropic, Model: "glm-4.6", APIKey: "k", BaseURL: srv.URL,
			})
			if err != nil {
				t.Fatal(err)
			}
			a, err := New(Config{
				Model:            m,
				Registry:         tools.NewRegistry(t.TempDir()),
				SystemPrompt:     "test prompt",
				PermissionMode:   config.ModeBypass,
				CompactThreshold: 120,
				Summarizer:       language.NewFakeChatModel(language.WithResponses(messages.AI("SUMMARY-TEXT"))),
			})
			if err != nil {
				t.Fatal(err)
			}
			// The run itself fails on the double's reply; the request has
			// been recorded by then.
			_, _ = a.Invoke(t.Context(), tc.history, NewThreadID())

			mu.Lock()
			defer mu.Unlock()
			if len(captured) != 1 {
				t.Fatalf("captured %d chat requests, want 1", len(captured))
			}
			got := captured[0]
			if !strings.Contains(got.SystemText, "test prompt") || !strings.Contains(got.SystemText, "SUMMARY-TEXT") {
				t.Fatalf("the summary must ride the top-level system field with the prompt, system = %q", got.SystemText)
			}
			if open := got.Messages[0].Role + ":" + got.firstBlock(); open != tc.wantOpen {
				t.Fatalf("the tail opens with %s, want %s: %+v", open, tc.wantOpen, got.Messages)
			}
		})
	}
}

// TestSummarizerStreamsLikeTheConversation: given a server double that
// answers only streams (as a streaming-only provider or gateway would — the
// regression this pins) and the production wiring where the summarizer is
// the chat model itself,
// When a run triggers compaction and then its own call,
// Then compaction depends on the one transport the run depends on: the
// summarization is a streaming request, the streamed summary rides the run's
// system field, and the summarization prompt does not leak into the run's
// request.
func TestSummarizerStreamsLikeTheConversation(t *testing.T) {
	var (
		mu       sync.Mutex
		captured []wireRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req wireRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("request is not JSON: %v", err)
		}
		mu.Lock()
		captured = append(captured, req)
		mu.Unlock()
		if strings.HasPrefix(req.firstUserText(), "You are performing a context compaction") {
			w.Header().Set("Content-Type", "text/event-stream")
			writeAnthropicText(w, "WIRED-SUMMARY")
			return
		}
		// The run itself fails on the double's reply; by then both
		// requests have been recorded.
		http.Error(w, `{"type":"error","error":{"type":"api_error","message":"test double"}}`, http.StatusBadRequest)
	}))
	defer srv.Close()

	m, err := config.BuildModel(config.Config{
		Provider: config.ProviderAnthropic, Model: "glm-4.6", APIKey: "k", BaseURL: srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(Config{
		Model:            m,
		Registry:         tools.NewRegistry(t.TempDir()),
		SystemPrompt:     "test prompt",
		PermissionMode:   config.ModeBypass,
		CompactThreshold: 120,
		// The production wiring: the summarizer is the chat model itself.
		SummarizerFollowsModel: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = a.Invoke(t.Context(), []messages.Message{
		messages.Human("an old question " + strings.Repeat("word ", 150)),
		messages.AI("an old reply"),
		messages.Human("the next question"),
	}, NewThreadID())

	mu.Lock()
	defer mu.Unlock()
	if len(captured) != 2 {
		t.Fatalf("captured %d requests, want the summarization and the run's", len(captured))
	}
	summary, run := captured[0], captured[1]
	if !summary.Stream {
		t.Fatal("the summarization must be a streaming request")
	}
	if !strings.Contains(run.SystemText, "WIRED-SUMMARY") {
		t.Fatalf("the streamed summary must ride the run's system field, system = %q", run.SystemText)
	}
	if strings.Contains(run.firstUserText(), "Summarize this conversation") {
		t.Fatal("the summarization prompt must not leak into the run's request")
	}
}
