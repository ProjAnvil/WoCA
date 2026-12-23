package agent_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"
	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
)

// TestDeepSeekTwoRoundReplayProbe: given a live deepseek anthropic endpoint
// (skipped without a key) and woca's own stream merge,
// When a two-round tool replay runs — the full round-1 reply replayed, then
// one with the thinking block stripped —
// Then the probe locates which layer drops the thinking block: the adapter
// replay, or the graph/history assembly above this probe.
func TestDeepSeekTwoRoundReplayProbe(t *testing.T) {
	model := os.Getenv("PROBE_MODEL")
	if model == "" {
		model = "deepseek-chat"
	}
	key := os.Getenv("DEEPSEEK_API_KEY")
	if key == "" {
		t.Skip("no key")
	}
	// Vendor gateways ride the standard providers: deepseek via the
	// OpenAI Chat Completions shape plus --base-url.
	cfg := config.Config{Provider: config.ProviderOpenAI, Model: model,
		APIKey: key, BaseURL: "https://api.deepseek.com"}
	cfg, err := cfg.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	m, err := config.BuildModel(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	echo, err := coretools.FromFunc("Echo", "Echo the text back.",
		func(ctx context.Context, args struct{ Text string }) (any, error) {
			return args.Text, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	m, err = m.BindTools([]coretools.Tool{echo})
	if err != nil {
		t.Fatal(err)
	}

	round := func(hist []messages.Message) (messages.Message, error) {
		st, err := m.Stream(ctx, hist)
		if err != nil {
			return messages.Message{}, err
		}
		defer func() { _ = st.Close() }()
		var full messages.Message
		for {
			chunk, ok, err := st.Next(ctx)
			if err != nil {
				return messages.Message{}, err
			}
			if !ok {
				if full.Role == "" {
					full = messages.AI("")
				}
				agent.FinishToolCallMerge(&full)
				return full, nil
			}
			agent.MergeStreamChunks(&full, chunk)
		}
	}

	hist := []messages.Message{messages.Human("Think carefully step by step about why the sky is blue, reasoning thoroughly, then call the Echo tool with text=hi.")}
	full, err := round(hist)
	if err != nil {
		t.Fatalf("round1: %v", err)
	}
	nThinking := 0
	for _, b := range full.ContentBlocks {
		if rb, ok := b.(messages.ReasoningBlock); ok && rb.Reasoning != "" {
			nThinking++
		}
	}
	rc, _ := full.AdditionalKwargs["reasoning_content"].(string)
	fmt.Printf("R1: blocks=%d thinking=%d toolcalls=%d reasoning_content=%d chars\n",
		len(full.ContentBlocks), nThinking, len(full.ToolCalls), len(rc))
	if len(full.ToolCalls) == 0 {
		t.Fatal("round1 produced no tool call; the probe needs a tool round")
	}

	tr := messages.Tool(full.ToolCalls[0].ID, "hello")
	if _, err := round(append(hist, full, tr)); err != nil {
		t.Fatalf("round2 (replay full): %v", err)
	}
	fmt.Println("R2-full: OK")

	noBlocks := full
	noBlocks.ContentBlocks = nil
	if _, err := round(append(hist, noBlocks, tr)); err != nil {
		fmt.Printf("R2-noBlocks: %v\n", err)
	} else {
		fmt.Println("R2-noBlocks: unexpectedly OK")
	}
}
