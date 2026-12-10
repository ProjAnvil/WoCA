package engine_test

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/projanvil/woca/engine"
)

// reportingPlugin shows the smallest useful plugin: an observe-only audit
// trail of the run lifecycle.
type reportingPlugin struct {
	runID string
}

func (p *reportingPlugin) Name() string { return "reporting" }

func (p *reportingPlugin) Observe(_ context.Context, ev engine.RunEvent) {
	switch ev.Kind {
	case engine.RunEventStart:
		p.runID = ev.RunID
		fmt.Println("run started:", p.runID)
	case engine.RunEventMessage:
		if ev.Message != nil && ev.Message.Role == "assistant" && ev.Message.Content != "" {
			fmt.Println("assistant:", ev.Message.Content)
		}
	case engine.RunEventEnd:
		fmt.Println("run finished:", ev.Result.Subtype, "cost known:", ev.Result.CostUSD != nil)
	}
}

// httpSink is a custom TelemetrySink — WithTelemetry accepts any
// implementation; the built-in OTLP/Langfuse export needs no code —
// it is enabled by the langfuse_* settings keys or WOCA_LANGFUSE_* env.
type httpSink struct{}

func (httpSink) Record(_ context.Context, sp engine.Span) {
	fmt.Println("span:", sp.Name, sp.Kind)
}

// ExampleQuery_withPlugins wires a custom reporting plugin and a custom
// telemetry sink into one embedded run.
func ExampleQuery_withPlugins() {
	s, err := engine.Query(context.Background(), "list the files in this repo",
		engine.WithModel("claude-sonnet-4-5"),
		engine.WithPermissionMode("bypassPermissions"),
		engine.WithMaxTurns(10),
		engine.WithPlugins(&reportingPlugin{}),
		engine.WithTelemetry(httpSink{}),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	for ev := range s.Events() {
		if ev.Type == engine.EventResult {
			fmt.Println("done:", ev.Result.Subtype)
		}
	}
}

// ExampleEngine shows the engine form: assemble once, converse over the
// shared parts — with a memory-style model hook (the pattern the built-in
// ladyM memory uses internally): retrieved context is attached ahead of
// each model request, scoped to that request only.
func ExampleEngine() {
	knowledge := knowledgePlugin{fetch: func(prompt string) string {
		return "quarterly revenue is up" // a real plugin retrieves this
	}}

	ctx := context.Background()
	eng, err := engine.New(ctx,
		engine.WithModel("claude-sonnet-4-5"),
		engine.WithPermissionMode("bypassPermissions"),
		engine.WithPlugins(knowledge),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer eng.Close()

	s, err := eng.Session(ctx)
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()

	for _, q := range []string{"read the Makefile", "summarize what you saw"} {
		evs, err := s.Ask(ctx, q)
		if err != nil {
			log.Fatal(err)
		}
		for ev := range evs {
			if ev.Type == engine.EventResult {
				fmt.Println(q, "->", ev.Result.Subtype)
			}
		}
	}
}

// knowledgePlugin injects retrieved context ahead of every model request.
type knowledgePlugin struct {
	fetch func(prompt string) string
}

func (p knowledgePlugin) Name() string { return "knowledge" }

func (p knowledgePlugin) BeforeModel(_ context.Context, turn *engine.ModelTurn) engine.BeforeModelResult {
	return engine.BeforeModelResult{PrependContext: p.fetch(turn.Prompt)}
}

func (p knowledgePlugin) AfterModel(_ context.Context, _ *engine.ModelTurn, r *engine.ModelReply) *engine.ModelReply {
	return nil // keep the reply unchanged
}

func ExampleQuery() {
	s, err := engine.Query(context.Background(), "list the files in this repo",
		engine.WithModel("claude-sonnet-4-5"),
		engine.WithPermissionMode("bypassPermissions"),
		engine.WithMaxTurns(10),
	)
	if err != nil {
		panic(err)
	}
	defer s.Close()
	for ev := range s.Events() {
		switch ev.Type {
		case engine.EventAssistant:
			fmt.Println("assistant:", ev.Message.Content)
		case engine.EventResult:
			if ev.Result.CostUSD != nil {
				fmt.Println("cost:", *ev.Result.CostUSD)
			}
			fmt.Println("done:", ev.Result.Subtype)
		}
	}
}

// The built-in presets: fill the key, everything else defaults — and the
// zero Options already mean DefaultAnthropic.
func ExampleNewSession_defaultPresets() {
	ctx := context.Background()
	// anthropic + the default claude + the SDK base URL:
	_, _ = engine.NewSession(ctx,
		engine.WithModelSpec(engine.DefaultAnthropic),
		engine.WithAPIKey(os.Getenv("ANTHROPIC_API_KEY")))
	// Equivalent, relying on the zero value:
	_, _ = engine.NewSession(ctx, engine.WithAPIKey(os.Getenv("ANTHROPIC_API_KEY")))
	// A bare model name infers its provider (gpt-* means openai):
	_, _ = engine.NewSession(ctx,
		engine.WithModel("gpt-5"),
		engine.WithAPIKey(os.Getenv("OPENAI_API_KEY")))
}
