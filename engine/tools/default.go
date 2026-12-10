package tools

import (
	"context"
	"slices"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/platform/executor"
)

// builtinFactory pairs a default-layer tool name with its constructor. The
// shared state (dir, todo store, background shells, file history, LSP pool,
// executor resolver) is captured by the factories' closure, so a subset
// build (NewRegistryWithBuiltins) constructs exactly the same tool values
// the full build would.
type builtinFactory struct {
	name string
	make func() coretools.Tool
}

// builtinFactories assembles the default layer in registration order.
// Task-family tools (subagents) are built by the agent package because they
// need the subagent runner; they are not part of this layer.
func builtinFactories(d *Dir, todos *TodoStore, bg *BackgroundShells, fh *FileHistory, lsp *lspPool, execFor func(context.Context) executor.Executor) []builtinFactory {
	return []builtinFactory{
		{"Bash", func() coretools.Tool { return bashTool(d, bg, execFor) }},
		{"BashOutput", func() coretools.Tool { return bashOutputTool(bg) }},
		{"BashInput", func() coretools.Tool { return bashInputTool(bg) }},
		{"KillShell", func() coretools.Tool { return killShellTool(bg) }},
		{"Read", func() coretools.Tool { return readTool(d, execFor) }},
		{"Write", func() coretools.Tool { return writeTool(d, fh, execFor) }},
		{"Edit", func() coretools.Tool { return editTool(d, fh, execFor) }},
		{"NotebookEdit", func() coretools.Tool { return notebookEditTool(d, fh, execFor) }},
		{"Glob", func() coretools.Tool { return globTool(d, execFor) }},
		{"Grep", func() coretools.Tool { return grepTool(d, execFor) }},
		{"ListDir", func() coretools.Tool { return listDirTool(d, execFor) }},
		{"LSP", func() coretools.Tool { return lspTool(d, lsp) }},
		{"TodoWrite", func() coretools.Tool { return todoWriteTool(todos) }},
		{"WebFetch", func() coretools.Tool { return webFetchTool() }},
		{"WebSearch", func() coretools.Tool { return webSearchTool() }},
		{"AskUserQuestion", func() coretools.Tool { return AskUserQuestionTool() }},
		{"EnterPlanMode", func() coretools.Tool { return EnterPlanModeTool() }},
		{"ExitPlanMode", func() coretools.Tool { return ExitPlanModeTool() }},
	}
}

// builtinNames is the name list independent of any state — BuiltinNames'
// source and the unknown-name error's "valid names" listing.
func builtinNames() []string {
	return []string{
		"Bash", "BashOutput", "BashInput", "KillShell",
		"Read", "Write", "Edit", "NotebookEdit",
		"Glob", "Grep", "ListDir", "LSP", "TodoWrite",
		"WebFetch", "WebSearch",
		"AskUserQuestion", "EnterPlanMode", "ExitPlanMode",
	}
}

// BuiltinNames lists the default layer's tool names, in registration
// order — the discovery feed for subset builds (NewRegistryWithBuiltins)
// and host-side tool composition.
func BuiltinNames() []string {
	return slices.Clone(builtinNames())
}

// defaultTools assembles the built-in tool set, bound to the harness working
// directory and sharing the session todo store. Shell and file side effects
// resolve through execFor — the registry's per-invocation executor resolver
// (run executor from the context when present, the build-time executor
// otherwise).
func defaultTools(d *Dir, todos *TodoStore, bg *BackgroundShells, fh *FileHistory, lsp *lspPool, execFor func(context.Context) executor.Executor) []coretools.Tool {
	factories := builtinFactories(d, todos, bg, fh, lsp, execFor)
	out := make([]coretools.Tool, 0, len(factories))
	for _, f := range factories {
		out = append(out, f.make())
	}
	return out
}
