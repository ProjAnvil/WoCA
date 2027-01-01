// Package workflow is the dynamic-workflow plane's pure core: a
// model-authored declarative graph, validated up front and executed
// against executor seams (task sessions, commands) with journal replay,
// bounded concurrency, and a depth-capped pending queue. The vocabulary
// derives from the engine's own: a unit of subagent work is a task, an
// agent identity is a conversation reused across tasks.
package workflow

// Graph is one model-authored workflow: nodes are work units, edges are
// the dataflow between them.
type Graph struct {
	Name  string `json:"name"`
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
}

// Node is one work unit. Exactly one of the type-specific specs applies.
type Node struct {
	// ID is unique within the graph and names the node in edges and
	// report references.
	ID string `json:"id"`
	// Type is "task" (a subagent session answering a prompt), "command"
	// (a deterministic check whose exit code the graph branches on), or
	// "report" (the final handoff, rendered from prior results).
	Type string `json:"type"`

	// Task fields. Agent is the identity: tasks sharing one agent name
	// share one conversation (persona frozen at first use); per-item
	// fan-out instances each get their own when the name templates on
	// {{item}}.
	Agent  *AgentSpec `json:"agent,omitempty"`
	Prompt string     `json:"prompt,omitempty"`
	Schema *Schema    `json:"schema,omitempty"`

	// Command fields. Cmd is a literal from the graph (the confirmation
	// surface shows the whole command set); Args may template {{item}}.
	Command *CommandSpec `json:"command,omitempty"`

	// Report fields: Text templates prior node results with {{node}} and
	// {{node.field}} references.
	Text string `json:"text,omitempty"`
}

// AgentSpec names and shapes the conversation a task runs on.
type AgentSpec struct {
	Name    string `json:"name"`
	Persona string `json:"persona,omitempty"`
}

// CommandSpec is one deterministic check: fixed argv, never a shell.
type CommandSpec struct {
	Cmd       string   `json:"cmd"`
	Args      []string `json:"args,omitempty"`
	TimeoutMs int64    `json:"timeout_ms,omitempty"`
}

// Schema validates a task's structured answer.
type Schema struct {
	Fields map[string]Field `json:"fields"`
}

// Field describes one answer field.
type Field struct {
	Type string   `json:"type"` // string | number | boolean | enum | array
	Enum []string `json:"enum,omitempty"`
	Doc  string   `json:"doc,omitempty"`
}

// Edge connects two nodes. Type is "seq" (default: To runs once From
// completes), "fan" (To instantiates once per item of the list at From's
// Over field, with {{item}} bound), or "cond" (To runs when the predicate
// on From's result holds; a cond edge pointing backwards is a loop, valid
// only with MaxRounds).
type Edge struct {
	From string `json:"from"`
	To   string `json:"to"`
	Type string `json:"type"`

	// Over is the from-result field the fan expands over ("files",
	// "findings" — a dotted path).
	Over string `json:"over,omitempty"`

	// When guards a cond edge.
	When *Predicate `json:"when,omitempty"`

	// MaxRounds bounds a back-pointing cond edge (a loop); forward cond
	// edges ignore it.
	MaxRounds int `json:"max_rounds,omitempty"`
}

// Predicate is one declarative test over a node's result.
type Predicate struct {
	// Path is a dotted field path into the node's result ("approved",
	// "review.severity").
	Path string `json:"path"`
	// Op is one of eq, ne, in, exists, gte, lte, empty.
	Op string `json:"op"`
	// Value is the JSON literal for eq/ne/in/gte/lte.
	Value any `json:"value,omitempty"`
}

// Node type and edge type vocabulary.
const (
	NodeTask    = "task"
	NodeCommand = "command"
	NodeReport  = "report"

	EdgeSeq  = "seq"
	EdgeFan  = "fan"
	EdgeCond = "cond"
)

// Size caps: a graph beyond these is refused whole, never trimmed.
const (
	MaxNodes = 64
	MaxEdges = 128
)
