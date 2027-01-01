package workflow

import (
	"fmt"
)

// Validate checks a graph whole and returns every problem found (an empty
// slice is a valid graph). Caps refuse rather than trim.
func Validate(g Graph) []error {
	var errs []error
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}

	if g.Name == "" {
		add("graph name is required")
	}
	if len(g.Nodes) == 0 {
		add("graph has no nodes")
		return errs
	}
	if len(g.Nodes) > MaxNodes {
		add("graph has %d nodes, over the cap of %d", len(g.Nodes), MaxNodes)
	}
	if len(g.Edges) > MaxEdges {
		add("graph has %d edges, over the cap of %d", len(g.Edges), MaxEdges)
	}

	nodes := map[string]Node{}
	anyWork := false
	persona := map[string]string{} // agent name -> frozen persona
	for _, n := range g.Nodes {
		if n.ID == "" {
			add("a node has an empty id")
			continue
		}
		if _, dup := nodes[n.ID]; dup {
			add("duplicate node id %q", n.ID)
			continue
		}
		nodes[n.ID] = n
		switch n.Type {
		case NodeTask:
			anyWork = true
			if n.Agent == nil || n.Agent.Name == "" {
				add("task %q requires an agent name", n.ID)
			} else if n.Agent != nil {
				if p, seen := persona[n.Agent.Name]; seen && p != n.Agent.Persona {
					add("agent %q has two personas (%q and %q): a persona is frozen at first use", n.Agent.Name, p, n.Agent.Persona)
				} else if n.Agent != nil {
					persona[n.Agent.Name] = n.Agent.Persona
				}
			}
			if n.Prompt == "" {
				add("task %q requires a prompt", n.ID)
			}
			if err := validateSchema(n.Schema); err != nil {
				add("task %q: %v", n.ID, err)
			}
		case NodeCommand:
			anyWork = true
			if n.Command == nil || n.Command.Cmd == "" {
				add("command %q requires a command spec with a cmd", n.ID)
			}
		case NodeReport:
			if n.Text == "" {
				add("report %q requires text", n.ID)
			}
		default:
			add("node %q has unknown type %q (want task, command, or report)", n.ID, n.Type)
		}
	}
	if !anyWork {
		add("graph has no task or command nodes")
	}

	for _, e := range g.Edges {
		from, okFrom := nodes[e.From]
		if !okFrom {
			add("edge %q->%q: unknown from node", e.From, e.To)
		}
		to, okTo := nodes[e.To]
		if !okTo {
			add("edge %q->%q: unknown to node", e.From, e.To)
		}
		if !okFrom || !okTo {
			continue
		}
		switch e.Type {
		case "", EdgeSeq:
		case EdgeFan:
			if from.Type != NodeTask {
				add("fan edge %q->%q: fan expands over a task result, %q is %q", e.From, e.To, e.From, from.Type)
			}
			if e.Over == "" {
				add("fan edge %q->%q requires an over field", e.From, e.To)
			}
			if to.Type == NodeReport {
				add("fan edge %q->%q: a report cannot be fanned", e.From, e.To)
			}
		case EdgeCond:
			if e.When == nil || e.When.Op == "" {
				add("cond edge %q->%q requires a when predicate", e.From, e.To)
			} else if err := validatePredicate(*e.When); err != nil {
				add("cond edge %q->%q: %v", e.From, e.To, err)
			}
			if e.From == e.To {
				add("cond edge %q->%q points at itself", e.From, e.To)
			}
		default:
			add("edge %q->%q has unknown type %q", e.From, e.To, e.Type)
		}
	}

	// Cycles: only cond back-edges (loops) may close one, and only with a
	// round bound. A fan edge inside a cycle is refused outright.
	if cyc := findIllegalCycle(g, nodes); cyc != "" {
		add("cycle %s: only a cond edge with max_rounds may close a loop", cyc)
	}

	// A fan target takes exactly one incoming edge (the fan): mixing a
	// fan with other inputs has no defined join. A report is a sink, and
	// at most one report exists.
	reports := 0
	fanTargets := map[string]bool{}
	outDeg := map[string]int{}
	for _, e := range g.Edges {
		if e.Type == EdgeFan {
			fanTargets[e.To] = true
		}
		outDeg[e.From]++
	}
	for _, n := range g.Nodes {
		if n.Type == NodeReport {
			reports++
			if outDeg[n.ID] > 0 {
				add("report %q must be a sink (no outgoing edges)", n.ID)
			}
		}
		if fanTargets[n.ID] && inDegree(g, n.ID) > 1 {
			add("node %q is a fan target and takes more than the fan edge alone", n.ID)
		}
	}
	if reports > 1 {
		add("graph has %d report nodes; at most one", reports)
	}

	return errs
}

// findIllegalCycle returns a cycle description when an edge closing a
// cycle is not a bounded cond back-edge ("" when clean). A cond edge to a
// node that precedes its from is a loop and requires MaxRounds.
func findIllegalCycle(g Graph, nodes map[string]Node) string {
	// DFS with colors; on a back edge, check it is cond with MaxRounds>0.
	adj := map[string][]Edge{}
	for _, e := range g.Edges {
		adj[e.From] = append(adj[e.From], e)
	}
	const (
		white = 0
		grey  = 1
		black = 2
	)
	color := map[string]int{}
	stack := []string{}
	var visit func(id string) string
	visit = func(id string) string {
		color[id] = grey
		stack = append(stack, id)
		for _, e := range adj[id] {
			switch color[e.To] {
			case grey:
				loopOK := e.Type == EdgeCond && e.MaxRounds > 0
				if !loopOK {
					return fmt.Sprintf("%q->%q", e.From, e.To)
				}
			case white:
				if found := visit(e.To); found != "" {
					return found
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[id] = black
		return ""
	}
	// Deterministic order.
	ids := make([]string, 0, len(nodes))
	for _, n := range g.Nodes {
		ids = append(ids, n.ID)
	}
	for _, id := range ids {
		if color[id] == white {
			if found := visit(id); found != "" {
				return found
			}
		}
	}
	return ""
}

// reachesWithout reports whether src reaches dst without using edge skipIdx.
func reachesWithout(g Graph, src, dst string, skipIdx int) bool {
	adj := map[string][]string{}
	for i, e := range g.Edges {
		if i == skipIdx {
			continue
		}
		adj[e.From] = append(adj[e.From], e.To)
	}
	seen := map[string]bool{src: true}
	queue := []string{src}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, nxt := range adj[cur] {
			if nxt == dst {
				return true
			}
			if !seen[nxt] {
				seen[nxt] = true
				queue = append(queue, nxt)
			}
		}
	}
	return false
}

// inDegree counts a node's incoming edges.
func inDegree(g Graph, id string) int {
	n := 0
	for _, e := range g.Edges {
		if e.To == id {
			n++
		}
	}
	return n
}

// CmdSet lists the graph's literal commands — the confirmation surface's
// command whitelist.
func CmdSet(g Graph) []CommandSpec {
	var out []CommandSpec
	for _, n := range g.Nodes {
		if n.Type == NodeCommand && n.Command != nil {
			out = append(out, *n.Command)
		}
	}
	return out
}

// validateSchema checks field types.
func validateSchema(s *Schema) error {
	if s == nil {
		return nil
	}
	if len(s.Fields) == 0 {
		return fmt.Errorf("schema has no fields")
	}
	for name, f := range s.Fields {
		switch f.Type {
		case "string", "number", "boolean", "array":
		case "enum":
			if len(f.Enum) == 0 {
				return fmt.Errorf("field %q: an enum needs values", name)
			}
		default:
			return fmt.Errorf("field %q has unknown type %q", name, f.Type)
		}
	}
	return nil
}

// validatePredicate checks op spelling and value presence.
func validatePredicate(p Predicate) error {
	switch p.Op {
	case "eq", "ne", "in", "gte", "lte":
		if p.Value == nil {
			return fmt.Errorf("op %q requires a value", p.Op)
		}
	case "exists", "empty":
	default:
		return fmt.Errorf("unknown op %q", p.Op)
	}
	return nil
}
