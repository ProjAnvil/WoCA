// Package tools implements the coding-agent tool set for the woca harness:
// shell execution, file read/write/edit, glob/grep search, a todo list, and
// web access. Each tool is a langchain-golang core/tools.Tool built with
// FromFunc, so they plug directly into a language.ChatModel.BindTools.

package tools

import (
	"context"
	"fmt"
	"slices"
	"strings"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/tracing"

	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/runexec"
)

// Category classifies a tool for the permission system.
type Category int

const (
	CatRead  Category = iota // read-only filesystem inspection
	CatWrite                 // mutates the filesystem
	CatShell                 // executes shell commands
	CatWeb                   // network access
	CatMeta                  // harness state (todo list)
)

// ReadOnly reports whether the category never mutates external state.
func (c Category) ReadOnly() bool { return c == CatRead || c == CatWeb }

// Safe reports whether the category can run without prompting in default mode.
func (c Category) Safe() bool { return c == CatRead || c == CatWeb || c == CatMeta }

var categoryByName = map[string]Category{
	"Bash":            CatShell,
	"BashOutput":      CatRead,
	"BashInput":       CatMeta, // writes to a background shell's stdin (harness state, KillShell class)
	"KillShell":       CatMeta,
	"Read":            CatRead,
	"Write":           CatWrite,
	"Edit":            CatWrite,
	"Glob":            CatRead,
	"Grep":            CatRead,
	"ListDir":         CatRead,
	"TodoWrite":       CatMeta,
	"WebFetch":        CatWeb,
	"WebSearch":       CatWeb,
	"AskUserQuestion": CatMeta,
	"EnterPlanMode":   CatMeta,
	"ExitPlanMode":    CatMeta,
	"Skill":           CatMeta, // expands a loaded skill body into the conversation — no external state
	"Task":            CatMeta,
	"TaskOutput":      CatMeta,
	"TaskStop":        CatMeta,
	"TaskCreate":      CatMeta,
	// WorkflowRun executes a whole graph of tasks and commands: the shell
	// class is deliberate (it runs commands), so the default posture asks
	// before every run — the graph JSON and its literal command set ride
	// the approval card's structured args (the confirmation surface).
	"WorkflowRun":   CatShell,
	"TaskList":      CatMeta,
	"TaskGet":       CatMeta,
	"TaskUpdate":    CatMeta,
	"ScheduleCron":  CatMeta,
	"ScheduledTask": CatMeta,
	"GetGoal":       CatMeta,
	"UpdateGoal":    CatMeta,
	"McpAuth":       CatMeta,
	"EnterWorktree": CatShell,
	"ExitWorktree":  CatShell,
	"LSP":           CatRead,
	"recall_memory": CatRead,
	"search_code":   CatRead,
	"remember_fact": CatMeta,  // one row into the local memory DB (TodoWrite class)
	"index_code":    CatWrite, // cost consent gate: walks and indexes a source tree
	// Built-in capability plugins (woca-plugins/; see internal/pluginrt).
	// Browsing pages is read-only web access; acting on them (click/fill —
	// submits forms, changes state) is a write. PDF reads are read-only.
	// Office reads are read-only; the three writers create files.
	"BrowserNavigate": CatWeb,
	"BrowserSnapshot": CatWeb,
	"BrowserText":     CatWeb,
	"BrowserAction":   CatWrite,
	"PdfRead":         CatRead,
	"PdfWrite":        CatWrite,
	"OfficeRead":      CatRead,
	"DocxWrite":       CatWrite,
	"XlsxWrite":       CatWrite,
	"PptxWrite":       CatWrite,
	// Interactive app writer (assembly-registered, engine/tools/app.go): a
	// workspace write confined to .woca/apps/.
	"AppWrite": CatWrite,
}

// CategoryOf returns the permission category of a tool by name. Unknown tools
// are treated as shell (most sensitive).
func CategoryOf(name string) Category {
	if c, ok := categoryByName[name]; ok {
		return c
	}
	return CatShell
}

// IsReadOnly reports whether a tool invocation only reads state. It is
// input-sensitive: Bash is read-only when its command is a read-only command.
func IsReadOnly(name string, args map[string]any) bool {
	switch CategoryOf(name) {
	case CatRead, CatWeb, CatMeta:
		return true
	case CatWrite:
		return false
	default: // CatShell
		if name == "Bash" {
			if command, ok := args["command"].(string); ok {
				return IsReadOnlyCommand(command)
			}
		}
		return false
	}
}

// Registry is an ordered, name-indexed collection of tools.
type Registry struct {
	byName     map[string]coretools.Tool
	order      []string
	categories map[string]Category // declared category overrides (RegisterCategorized)
	todos      *TodoStore
	dir        *Dir
	bg         *BackgroundShells
	history    *FileHistory
	lspPool    *lspPool
	exec       executor.Executor
}

// NewRegistry builds a registry populated with the default tool set, bound to
// the given working directory. Local side effects run on the current machine.
func NewRegistry(workdir string) *Registry {
	return NewRegistryWithExecutor(workdir, nil)
}

// NewRegistryWithExecutor is NewRegistry with an explicit execution backend:
// the shell and file tools perform their side effects through x. A nil
// executor falls back to the local machine.
func NewRegistryWithExecutor(workdir string, x executor.Executor) *Registry {
	return NewRegistryWithBackground(workdir, x, nil)
}

// NewRegistryWithBackground is NewRegistryWithExecutor with a SHARED
// background-shell manager (graph-native HITL §3.7, A6): the registry stays
// per-workspace (todos, dir, history, LSP pool, executor), but Bash
// run_in_background shells land in the caller-supplied manager so ids never
// collide across the main graph and its subagent children and every shell
// carries its initiator (see WithShellOwner). A nil bg keeps a private
// manager, exactly like NewRegistryWithExecutor.
func NewRegistryWithBackground(workdir string, x executor.Executor, bg *BackgroundShells) *Registry {
	r := newBareRegistry(workdir, x, bg)
	for _, t := range defaultTools(r.dir, r.todos, r.bg, r.history, r.lspPool, r.ExecForFn()) {
		r.Register(t)
	}
	return r
}

// NewEmptyRegistry builds a registry with NO builtin tools — only the shared
// plumbing (todo store, dir, file history, LSP pool, executor, background
// shells). Hosts that own their entire tool surface start here and Register
// (or RegisterCategorized) their own tools.
func NewEmptyRegistry(workdir string, x executor.Executor) *Registry {
	return newBareRegistry(workdir, x, nil)
}

// NewRegistryWithBuiltins builds a registry whose builtin layer is exactly
// the named builtins, in the default layer's registration order (the given
// order is ignored; the default order is the stable contract). Unknown
// names are an error listing the valid names (BuiltinNames).
func NewRegistryWithBuiltins(workdir string, x executor.Executor, names ...string) (*Registry, error) {
	valid := builtinNames()
	for _, n := range names {
		if !slices.Contains(valid, n) {
			return nil, fmt.Errorf("tools: unknown builtin %q (valid: %s)", n, strings.Join(valid, ", "))
		}
	}
	r := newBareRegistry(workdir, x, nil)
	factories := builtinFactories(r.dir, r.todos, r.bg, r.history, r.lspPool, r.ExecForFn())
	for _, f := range factories {
		if slices.Contains(names, f.name) {
			r.Register(f.make())
		}
	}
	return r, nil
}

// newBareRegistry builds the plumbing with no tools registered: the shared
// constructor behind NewRegistryWithBackground, NewEmptyRegistry, and
// NewRegistryWithBuiltins.
func newBareRegistry(workdir string, x executor.Executor, bg *BackgroundShells) *Registry {
	if workdir == "" {
		workdir = "."
	}
	if x == nil {
		x = executor.NewLocal()
	}
	r := &Registry{
		byName:  map[string]coretools.Tool{},
		todos:   NewTodoStore(),
		dir:     NewDir(workdir),
		history: NewFileHistory(),
		lspPool: newLSPPool(
			func(cmd []string) (lspTransport, error) { return startLSPWith(x, cmd) },
			lspInitialize, // one handshake per spawned server, owned by the pool
		),
		exec: x,
	}
	if bg == nil {
		bg = NewBackgroundShellsWithExecFor(r.ExecForFn())
	}
	r.bg = bg
	return r
}

// ExecFor resolves the executor for one invocation: the run executor
// injected into ctx (runexec.WithRunExecutor — a per-run sandbox) wins;
// otherwise the build-time executor applies (the local machine by
// default), keeping every non-sandboxed run byte-identical.
func (r *Registry) ExecFor(ctx context.Context) executor.Executor {
	if x, ok := runexec.RunExecutorFrom(ctx); ok && x != nil {
		return x
	}
	return r.exec
}

// ExecForFn returns ExecFor as a closure, so tool constructors capture
// the resolver instead of a fixed executor and pick up run overrides at
// invoke time.
func (r *Registry) ExecForFn() func(context.Context) executor.Executor {
	return r.ExecFor
}

// Close shuts down pooled LSP servers. Safe to call multiple times.
func (r *Registry) Close() {
	if r.lspPool != nil {
		r.lspPool.Close()
	}
}

// LSPStats reports pooled/broken LSP server counts (for /api/stats).
func (r *Registry) LSPStats() (active, broken int) {
	if r.lspPool == nil {
		return 0, 0
	}
	return r.lspPool.stats()
}

// FileHistory returns the file-level undo/redo log shared by the mutating
// file tools (backs /undo and /redo).
func (r *Registry) FileHistory() *FileHistory { return r.history }

// Background returns the manager for run_in_background Bash commands,
// BashOutput, and KillShell.
func (r *Registry) Background() *BackgroundShells { return r.bg }

// Dir returns the session's mutable working directory (worktree switching).
func (r *Registry) Dir() *Dir { return r.dir }

// Register adds (or replaces) a tool.
func (r *Registry) Register(t coretools.Tool) {
	if t == nil {
		return
	}
	if _, ok := r.byName[t.Name()]; !ok {
		r.order = append(r.order, t.Name())
	}
	r.byName[t.Name()] = t
}

// RegisterCategorized adds (or replaces) a tool with a DECLARED permission
// category. Declared categories take precedence over the static name table
// (see CategoryOf) — this is how host tools escape the unknown-name
// fail-closed default and enter the mode arms with their real class.
func (r *Registry) RegisterCategorized(t coretools.Tool, cat Category) {
	r.Register(t)
	if r.categories == nil {
		r.categories = map[string]Category{}
	}
	r.categories[t.Name()] = cat
}

// Unregister removes a tool (and any declared category for it).
func (r *Registry) Unregister(name string) {
	delete(r.byName, name)
	r.order = slices.DeleteFunc(r.order, func(n string) bool { return n == name })
	delete(r.categories, name)
}

// CategoryOf returns the effective permission category of a tool in this
// registry: a declared category (RegisterCategorized) first, then the
// static name table (package CategoryOf), then CatShell (fail-closed,
// unchanged).
func (r *Registry) CategoryOf(name string) Category {
	if c, ok := r.categories[name]; ok {
		return c
	}
	return CategoryOf(name)
}

// IsReadOnly is the registry-aware IsReadOnly: input-sensitive read-only
// detection with declared categories honored.
func (r *Registry) IsReadOnly(name string, args map[string]any) bool {
	switch r.CategoryOf(name) {
	case CatRead, CatWeb, CatMeta:
		return true
	case CatWrite:
		return false
	default: // CatShell
		if name == "Bash" {
			if command, ok := args["command"].(string); ok {
				return IsReadOnlyCommand(command)
			}
		}
		return false
	}
}

// Get returns a tool by name.
func (r *Registry) Get(name string) (coretools.Tool, bool) {
	t, ok := r.byName[name]
	return t, ok
}

// All returns the tools in registration order.
func (r *Registry) All() []coretools.Tool {
	out := make([]coretools.Tool, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.byName[name])
	}
	return out
}

// Count reports the number of registered tools.
func (r *Registry) Count() int { return len(r.order) }

// TodoStore returns the todo store used by this registry's TodoWrite. Lists
// are keyed by the invoking run's session id ("" for TUI/REPL/CLI callers
// without a run scope); subagents own a separate registry and store, so
// their todos stay out of other sessions' panels.
func (r *Registry) TodoStore() *TodoStore { return r.todos }

// Execute runs a single tool invocation. Tool-level errors are converted into
// the result content (mirroring langgraph's ToolNode behavior) so the model
// can observe and recover from them; it does not return an error except for
// infrastructure failures.
func (r *Registry) Execute(ctx context.Context, name string, args map[string]any) coretools.Result {
	t, ok := r.byName[name]
	if !ok {
		return coretools.Result{Content: fmt.Sprintf("Error: unknown tool %q", name)}
	}
	sp := tracing.Start(ctx, "invoke_tool", tracing.KindTool).
		Set(tracing.AttrOperationName, "invoke_tool").
		Set(tracing.AttrToolName, name)
	res, err := t.Invoke(ctx, args)
	sp.End(ctx, err)
	if err != nil {
		return coretools.Result{Content: fmt.Sprintf("Error: %v", err)}
	}
	return res
}

// sortedEntries is a small helper for deterministic directory listings.
func sortedEntries(entries []string) []string {
	slices.Sort(entries)
	return entries
}
