// fakemodel is the regression runner's scripted Anthropic-Messages-API
// stand-in: same wire shape as e2e/sandboxlab/fakemodel (pinned there
// against the real partner), with the regression scenarios keyed by
// marker tokens riding the first user message:
//
//   - "woca-reg:chat"  turn 1 Write out.txt (the approval round the
//     stage answers through the HITL API), turn 2 the
//     final text;
//   - "woca-reg:mcp"   turn 1 one call to the MCP stub tool
//     mcp__mcpstub__echo (proves MCP binding by
//     executing it), turn 2 the final text;
//   - a request opening with the harness's summarization prompt
//     (stage 07)        "woca-reg:summary" — the compaction
//     summary;
//   - "woca-reg:slow"  plain text after a pause, for checks that need a
//     run still in flight (cancel, queued input);
//   - a request without "stream": true gets the Messages API's one JSON
//     message (a forced tool choice — the goal verdict's structured
//     output — gets a tool_use block carrying a canned verdict);
//   - "woca-reg:bgshell" / "woca-reg:cron" / "woca-reg:bgtask"
//     turn 1 starts a background shell / schedules a prompt / starts a
//     background task, turn 2 the final text (the activity surface);
//   - anything else    plain text reply (a no-tool chat).
//
// Single-file, stdlib-only, no woca imports.

package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	addr := flag.String("addr", ":13885", "listen address")
	flag.Parse()

	fmt.Fprintf(os.Stderr, "regression fakemodel: %s\n", *addr)
	if err := http.ListenAndServe(*addr, newHandler()); err != nil {
		fmt.Fprintf(os.Stderr, "regression fakemodel: %v\n", err)
		os.Exit(1)
	}
}

func newHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	// The anthropic partner posts to {BaseURL}/messages; serve both the
	// bare and the /v1-prefixed forms so either base_url convention works.
	mux.HandleFunc("POST /messages", serve)
	mux.HandleFunc("POST /v1/messages", serve)
	return mux
}

// scriptStep is one model turn: a tool call (tool != "") or the final
// text that ends the run.
type scriptStep struct {
	tool string
	args string
	text string
}

const (
	tokenChat = "woca-reg:chat"
	tokenMCP  = "woca-reg:mcp"

	// summarizePrompt opens the prompt the harness sends its summarizer
	// (agent.SummarizeWithModel). The summary reply is matched by the stage
	// in the persisted transcript, so it carries the marker too.
	summarizePrompt = "You are performing a context compaction"
	summaryReply    = "woca-reg:summary"

	// verdictAsk opens the JSON instruction the goal loop's verdict prompt
	// ends with.
	verdictAsk  = "Respond with ONLY a JSON object"
	verdictJSON = `{"verdict":"complete","confidence":0.95,"evidence":"woca-reg: the scripted evidence","gaps":"","next_step":"none"}`

	tokenBgShell = "woca-reg:bgshell"
	tokenCron    = "woca-reg:cron"
	tokenBgTask  = "woca-reg:bgtask"

	tokenSlow = "woca-reg:slow"
	// slowPause is how long a slow run holds its reply.
	slowPause = 4 * time.Second
)

func scriptFor(body []byte) []scriptStep {
	// Route on the FIRST user message only: the raw body also carries
	// tool results and injected memory episodes, whose recorded text can
	// contain earlier markers and would misroute the script.
	s := firstUserText(body)
	switch {
	case strings.HasPrefix(s, summarizePrompt):
		return []scriptStep{{text: summaryReply}}
	case strings.Contains(s, verdictAsk):
		// The goal loop's verdict ask (prompt-guided JSON): a verdict that
		// completes the goal, so a one-cycle goal run ends complete.
		return []scriptStep{{text: verdictJSON}}
	case strings.Contains(s, tokenBgShell):
		return []scriptStep{
			{tool: "Bash", args: `{"command":"sleep 60","run_in_background":true}`},
			{text: "woca-reg:bgshell complete"},
		}
	case strings.Contains(s, tokenCron):
		return []scriptStep{
			{tool: "ScheduleCron", args: `{"prompt":"woca-reg cron ping","cron":"0 3 * * *","name":"reg-cron"}`},
			{text: "woca-reg:cron complete"},
		}
	case strings.Contains(s, tokenBgTask):
		// The child's prompt carries the slow marker, so the task is still
		// running when the parent run completes.
		return []scriptStep{
			{tool: "Task", args: `{"description":"reg background task","prompt":"woca-reg:slow child work","run_in_background":true}`},
			{text: "woca-reg:bgtask complete"},
		}
	case strings.Contains(s, tokenChat):
		return []scriptStep{
			{tool: "Write", args: `{"file_path":"out.txt","content":"woca-reg-chat-side"}`},
			{text: "woca-reg:chat complete"},
		}
	case strings.Contains(s, tokenMCP):
		return []scriptStep{
			{tool: "mcp__mcpstub__echo", args: `{"text":"reg-mcp-ping"}`},
			{text: "woca-reg:mcp complete"},
		}
	}
	return []scriptStep{{text: "woca-reg:plain reply"}}
}

// firstUserText extracts the first message with role "user": its plain
// string content, or the concatenated text blocks when the partner sends
// content as a block array. Missing/odd shapes fall back to the whole body.
func firstUserText(body []byte) string {
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return string(body)
	}
	for _, m := range req.Messages {
		if m.Role != "user" {
			continue
		}
		var s string
		if err := json.Unmarshal(m.Content, &s); err == nil && s != "" {
			return s
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(m.Content, &blocks); err == nil {
			var sb strings.Builder
			for _, b := range blocks {
				if b.Type == "text" {
					sb.WriteString(b.Text)
				}
			}
			if sb.Len() > 0 {
				return sb.String()
			}
		}
	}
	return string(body)
}

// countToolResults counts accumulated tool_result blocks in the request:
// the turn discriminator (turn N of a script sees N-1 results).
func countToolResults(body []byte) int {
	var req struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return 0
	}
	n := 0
	for _, m := range req.Messages {
		var blocks []struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(m.Content, &blocks); err != nil {
			continue // string content, not a block array
		}
		for _, b := range blocks {
			if b.Type == "tool_result" {
				n++
			}
		}
	}
	return n
}

func serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	// One line per request: the routing text and the tool-result count —
	// enough to debug script misrouting without dumping conversations.
	fmt.Fprintf(os.Stderr, "fakemodel: results=%d first-user=%q\n", countToolResults(body), firstUserText(body))
	var head struct {
		Stream     *bool `json:"stream"`
		ToolChoice *struct {
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"tool_choice"`
	}
	if json.Unmarshal(body, &head) == nil && (head.Stream == nil || !*head.Stream) {
		answerOnce(w, head.ToolChoice, firstUserText(body))
		return
	}
	steps := scriptFor(body)
	if strings.Contains(firstUserText(body), tokenSlow) {
		time.Sleep(slowPause)
	}
	// Past the script's end keep answering plain text so an over-long
	// loop still terminates.
	step := steps[min(countToolResults(body), len(steps)-1)]

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	emit := func(event string, v any) {
		data, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
		if flusher != nil {
			flusher.Flush()
		}
	}
	emit("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": "msg_regfake", "type": "message", "role": "assistant",
			"model": "fake-claude", "content": []any{},
			"usage": map[string]int{"input_tokens": 16, "output_tokens": 16},
		},
	})
	if step.tool != "" {
		// One tool call as the turn's answer.
		emit("content_block_start", map[string]any{
			"type": "content_block_start", "index": 0,
			"content_block": map[string]any{
				// NOTE: no "input" here — the partner seeds the argument
				// accumulator from content_block_start.input when present,
				// which would corrupt the partial_json stream ({}{...}).
				"type": "tool_use", "id": "toolu_regfake", "name": step.tool,
			},
		})
		emit("content_block_delta", map[string]any{
			"type": "content_block_delta", "index": 0,
			"delta": map[string]string{
				"type":         "input_json_delta",
				"partial_json": step.args,
			},
		})
		emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		emit("message_delta", map[string]any{
			"type":  "message_delta",
			"delta": map[string]any{"stop_reason": "tool_use", "stop_sequence": nil},
			"usage": map[string]int{"output_tokens": 8},
		})
	} else {
		emit("content_block_start", map[string]any{
			"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""},
		})
		emit("content_block_delta", map[string]any{
			"type": "content_block_delta", "index": 0,
			"delta": map[string]string{"type": "text_delta", "text": step.text},
		})
		emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		emit("message_delta", map[string]any{
			"type":  "message_delta",
			"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil},
			"usage": map[string]int{"output_tokens": 8},
		})
	}
	emit("message_stop", map[string]any{"type": "message_stop"})
}

// cannedVerdict is the input the forced-tool (structured) call returns: a
// goal verdict that completes the goal, so a one-cycle goal run ends.
var cannedVerdict = map[string]any{
	"verdict": "complete", "confidence": 0.95,
	"evidence": "woca-reg: the scripted evidence", "gaps": "", "next_step": "none",
}

// answerOnce replies to a non-streaming request the way the Messages API
// does: one JSON message. The goal loop's verdict arrives here both ways the
// harness sends it — as a forced tool choice (native structured output) and
// as a prompt-guided text ask — and gets the completing verdict either way.
func answerOnce(w http.ResponseWriter, forced *struct {
	Type string `json:"type"`
	Name string `json:"name"`
}, firstUser string) {
	w.Header().Set("Content-Type", "application/json")
	msg := map[string]any{
		"id": "msg_regfake", "type": "message", "role": "assistant", "model": "fake-claude",
		"content":     []any{map[string]any{"type": "text", "text": "woca-reg:plain reply"}},
		"stop_reason": "end_turn", "stop_sequence": nil,
		"usage": map[string]int{"input_tokens": 16, "output_tokens": 16},
	}
	switch {
	case forced != nil && forced.Type == "tool":
		msg["content"] = []any{map[string]any{"type": "tool_use", "id": "toolu_regfake", "name": forced.Name, "input": cannedVerdict}}
		msg["stop_reason"] = "tool_use"
	case strings.Contains(firstUser, verdictAsk):
		msg["content"] = []any{map[string]any{"type": "text", "text": verdictJSON}}
	}
	_ = json.NewEncoder(w).Encode(msg)
}
