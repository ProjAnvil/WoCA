package workflow

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Options wires one run to its executor seams and limits.
type Options struct {
	Task    TaskExecutor
	Command CommandExecutor
	Journal Journal

	// MaxAgents caps concurrently executing task/command instances;
	// over-cap instances wait in the queue. Zero runs one at a time.
	MaxAgents int
	// QueueDepth caps the pending (ready-but-not-admitted) instances; a
	// deeper fan-out fails the run. Zero applies DefaultQueueDepth.
	QueueDepth int

	// OnEvent observes the run for live surfaces (the chat card). Called
	// from the runner's driver goroutine after each state change; a
	// callback must not call back into Run.
	OnEvent func(Event)
}

// DefaultQueueDepth mirrors settings.DefaultWorkflowsQueueDepth.
const DefaultQueueDepth = 256

// ErrQueueDepth fails a run whose pending queue grew past QueueDepth: a
// fan-out deeper than the configured queue is refused whole, never
// trimmed.
var ErrQueueDepth = errors.New("workflow: pending queue over workflows.queue-depth")

// RunResult is the settled outcome.
type RunResult struct {
	// Report is the report node's rendered text ("" without a report node).
	Report string
	// Nodes carries each node's latest result (a fan target's result is
	// its instance results in order).
	Nodes map[string]any
}

type nodeState int

const (
	statePending nodeState = iota
	stateRunning
	stateDone
	stateSkipped
)

// instance is one runnable execution of a node: either the node itself,
// or one fan item of it (key carries node, fan index, and round).
type instance struct {
	node string
	key  string
	item any // fan item (nil otherwise)
}

// completion is one instance's outcome.
type completion struct {
	inst instance
	res  any
	err  error
}

type run struct {
	g    Graph
	opts Options

	mu        sync.Mutex
	state     map[string]nodeState
	results   map[string]any
	delivered map[string]map[string]bool // node -> from-node -> delivered this round
	rounds    map[string]int             // back-edge "from->to" -> rounds taken
	nodeRound map[string]int             // node -> current round (1-based)
	fanLeft   map[string]int             // fan target -> outstanding instances
	fanItems  map[string]map[int]any     // fan target -> index -> result
	fanCount  map[string]int             // fan target -> instance count this round
	queueFan  []instance                 // pending fan instances (FIFO)
	inFlight  map[string]bool            // admitted instance keys
	fanFail   error                      // a fan expansion error surfaced to the driver
	running   int                        // admitted-but-unsettled instances
	reportID  string
	nodes     map[string]Node
	backEdges map[int]bool // edge index -> closes a loop (a re-entry, not a dependency)
	pending   []Event      // events queued under mu, flushed on the driver goroutine
}

// Run validates and executes a graph to settlement: journal hits replay,
// ready instances execute up to MaxAgents concurrently, deeper fan-outs
// queue up to QueueDepth, and the report renders from final results.
func Run(ctx context.Context, g Graph, opts Options) (RunResult, error) {
	if errs := Validate(g); len(errs) > 0 {
		msgs := make([]string, len(errs))
		for i, e := range errs {
			msgs[i] = e.Error()
		}
		return RunResult{}, fmt.Errorf("workflow: invalid graph: %s", strings.Join(msgs, "; "))
	}
	if opts.MaxAgents <= 0 {
		opts.MaxAgents = 1
	}
	if opts.QueueDepth <= 0 {
		opts.QueueDepth = DefaultQueueDepth
	}

	r := &run{
		g: g, opts: opts,
		state:     map[string]nodeState{},
		results:   map[string]any{},
		delivered: map[string]map[string]bool{},
		rounds:    map[string]int{},
		nodeRound: map[string]int{},
		fanLeft:   map[string]int{},
		fanItems:  map[string]map[int]any{},
		fanCount:  map[string]int{},
		inFlight:  map[string]bool{},
		nodes:     map[string]Node{},
		backEdges: map[int]bool{},
	}
	for _, n := range g.Nodes {
		r.state[n.ID] = statePending
		r.nodeRound[n.ID] = 1
		if n.Type == NodeReport {
			r.reportID = n.ID
		}
		r.nodes[n.ID] = n
	}
	for i, e := range g.Edges {
		if e.Type == EdgeCond && isBackEdge(g, e) {
			r.backEdges[i] = true
		}
	}

	if opts.OnEvent != nil {
		opts.OnEvent(initialEvent(g, ""))
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	completions := make(chan completion, 64)

	var wg sync.WaitGroup
	var runErr error
	for {
		r.mu.Lock()
		r.resolveSkipsLocked()
		ready := r.readyInstancesLocked()
		running := r.running
		r.mu.Unlock()

		r.flushEvents()
		if err := r.fanFailure(); err != nil {
			runErr = err
			break
		}
		if len(ready) == 0 && running == 0 {
			break // quiescent: every node done or skipped
		}
		// The pending queue is the ready set plus the settled-but-waiting
		// count; over-depth fan-outs fail the run rather than trim.
		if len(ready)+running > opts.QueueDepth+opts.MaxAgents {
			runErr = fmt.Errorf("%w (pending %d over %d)", ErrQueueDepth, len(ready)+running-opts.MaxAgents, opts.QueueDepth)
			break
		}
		admit := opts.MaxAgents - running
		if admit > len(ready) {
			admit = len(ready)
		}
		if admit > 0 {
			batch := ready[:admit]
			r.mu.Lock()
			admitted := map[string]bool{}
			for _, inst := range batch {
				admitted[inst.key] = true
				r.inFlight[inst.key] = true
				r.running++
				if r.state[inst.node] == statePending && r.fanLeft[inst.node] == 0 {
					r.state[inst.node] = stateRunning
				}
			}
			// Dequeue the admitted fan instances: they run exactly once.
			kept := r.queueFan[:0]
			for _, inst := range r.queueFan {
				if !admitted[inst.key] {
					kept = append(kept, inst)
				}
			}
			r.queueFan = kept
			for _, inst := range batch {
				r.emitLocked(Event{Kind: EvNode, Name: r.g.Name, Node: inst.node, NodeState: NodeRunning})
			}
			r.mu.Unlock()
			for _, inst := range batch {
				wg.Add(1)
				go func(inst instance) {
					defer wg.Done()
					res, err := r.execute(runCtx, inst)
					select {
					case completions <- completion{inst: inst, res: res, err: err}:
					case <-runCtx.Done():
					}
				}(inst)
			}
		}
		if r.snapshotRunning() == 0 {
			continue // nothing in flight: re-evaluate (skips may have opened work)
		}
		select {
		case c := <-completions:
			if c.err != nil {
				r.mu.Lock()
				r.emitLocked(Event{Kind: EvNode, Name: r.g.Name, Node: c.inst.node, NodeState: NodeFailed, Detail: c.err.Error()})
				r.mu.Unlock()
				runErr = c.err
			} else {
				r.apply(c)
			}
		case <-runCtx.Done():
			runErr = ctx.Err()
		}
		if runErr != nil {
			break
		}
	}
	cancel()
	wg.Wait()
	// Deliver anything queued on the failing path too (a node's failed
	// event queues under mu and only the flush below hands it out).
	r.flushEvents()
	if runErr == nil {
		runErr = r.fanFailure()
	}
	if runErr != nil {
		if opts.OnEvent != nil {
			opts.OnEvent(Event{Kind: EvRunFailed, Name: g.Name, Detail: runErr.Error()})
		}
		return RunResult{Nodes: r.snapshotResults()}, runErr
	}
	if opts.OnEvent != nil {
		opts.OnEvent(Event{Kind: EvRunSettled, Name: g.Name, Detail: reportText(r.snapshotResults(), r.reportID)})
	}

	out := RunResult{Nodes: r.snapshotResults()}
	if r.reportID != "" {
		if res, ok := out.Nodes[r.reportID]; ok {
			if text, ok := res.(string); ok {
				out.Report = text
			}
		}
	}
	return out, nil
}

// emitLocked queues one event for the live surface (mu held).
func (r *run) emitLocked(ev Event) {
	if r.opts.OnEvent == nil {
		return
	}
	r.pending = append(r.pending, ev)
}

// flushEvents delivers queued events outside the lock.
func (r *run) flushEvents() {
	r.mu.Lock()
	events := r.pending
	r.pending = nil
	cb := r.opts.OnEvent
	r.mu.Unlock()
	if cb == nil {
		return
	}
	for _, ev := range events {
		cb(ev)
	}
}

// execute runs one instance against the seams (journal first).
func (r *run) execute(ctx context.Context, inst instance) (any, error) {
	n := r.nodes[inst.node]
	switch n.Type {
	case NodeReport:
		return render(n.Text, r.snapshotResults(), nil), nil
	case NodeCommand:
		req := CommandRequest{Cmd: n.Command.Cmd, TimeoutMs: n.Command.TimeoutMs}
		for _, a := range n.Command.Args {
			req.Args = append(req.Args, render(a, nil, inst.item))
		}
		if r.opts.Journal != nil {
			if rec, ok := r.opts.Journal.LookupCommand(ctx, commandKey(req)); ok {
				return commandView(rec), nil
			}
		}
		if r.opts.Command == nil {
			return nil, fmt.Errorf("workflow: no command executor wired (node %q)", n.ID)
		}
		rec, err := r.opts.Command(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("workflow: command %q: %v", n.ID, err)
		}
		if r.opts.Journal != nil {
			_ = r.opts.Journal.RecordCommand(ctx, commandKey(req), rec)
		}
		return commandView(rec), nil
	default: // task
		prompt := render(n.Prompt, nil, inst.item)
		req := TaskRequest{
			Agent:   render(n.Agent.Name, nil, inst.item),
			Persona: n.Agent.Persona,
			Prompt:  prompt,
			Schema:  n.Schema,
			Key:     inst.key,
		}
		if r.opts.Journal != nil {
			if rec, ok := r.opts.Journal.LookupTask(ctx, taskKey(req)); ok {
				return rec.Value, nil
			}
		}
		if r.opts.Task == nil {
			return nil, fmt.Errorf("workflow: no task executor wired (node %q)", n.ID)
		}
		res, err := r.opts.Task(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("workflow: task %q: %v", n.ID, err)
		}
		if err := validateAnswer(n.Schema, res.Value); err != nil {
			return nil, fmt.Errorf("workflow: task %q: %v", n.ID, err)
		}
		if r.opts.Journal != nil {
			_ = r.opts.Journal.RecordTask(ctx, taskKey(req), res)
		}
		return res.Value, nil
	}
}

// commandView shapes a command result for predicates and templates.
func commandView(c CommandResult) map[string]any {
	return map[string]any{"exitCode": c.ExitCode, "stdout": c.Stdout, "stderr": c.Stderr}
}

// apply folds one completion into the run state and fires edges.
func (r *run) apply(c completion) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.inFlight, c.inst.key)
	r.running--

	if strings.Contains(c.inst.key, "#") { // one fan instance
		target := c.inst.node
		idx := fanIndex(c.inst.key)
		if r.fanItems[target] == nil {
			r.fanItems[target] = map[int]any{}
		}
		r.fanItems[target][idx] = c.res
		r.fanLeft[target]--
		if r.fanLeft[target] > 0 {
			return
		}
		agg := make([]any, 0, r.fanCount[target])
		for i := 0; i < r.fanCount[target]; i++ {
			agg = append(agg, r.fanItems[target][i])
		}
		r.finishLocked(target, agg)
		return
	}
	r.finishLocked(c.inst.node, c.res)
}

// finishLocked marks a node done with its result, fires its outgoing
// edges, and re-arms the loop when a bounded cond back-edge holds.
func (r *run) finishLocked(id string, res any) {
	r.results[id] = res
	r.state[id] = stateDone
	r.emitLocked(Event{Kind: EvNode, Name: r.g.Name, Node: id, NodeState: NodeSettled})

	// Back edges first: a fired loop re-arms the body (this node
	// included) and suppresses this round's forward delivery — forward
	// edges deliver on the FINAL completion only.
	for i, e := range r.g.Edges {
		if e.From != id || !r.backEdges[i] {
			continue
		}
		key := e.From + "->" + e.To
		if r.rounds[key] >= e.MaxRounds || e.When == nil || !Eval(*e.When, res) {
			continue
		}
		r.rounds[key]++
		r.rearmLoopBodyLocked(e)
		return
	}
	// Forward edges: seq and cond deliver; fan expands into instances.
	for _, e := range r.g.Edges {
		if e.From != id {
			continue
		}
		switch e.Type {
		case "", EdgeSeq:
			r.deliverLocked(e.To, id)
		case EdgeCond:
			if e.When != nil && Eval(*e.When, res) {
				r.deliverLocked(e.To, id)
			}
		case EdgeFan:
			items, ok := pathValue(res, e.Over).([]any)
			if !ok {
				r.fanFail = fmt.Errorf("workflow: fan %q->%q: over path %q is not a list", e.From, e.To, e.Over)
				return
			}
			r.nodeRound[e.To]++
			round := r.nodeRound[e.To]
			r.fanLeft[e.To] = len(items)
			r.fanCount[e.To] = len(items)
			r.fanItems[e.To] = map[int]any{}
			r.state[e.To] = statePending
			for i, item := range items {
				r.queueFan = append(r.queueFan, instance{
					node: e.To,
					key:  fmt.Sprintf("%s#%d@%d", e.To, i, round),
					item: item,
				})
			}
		}
	}
}

// deliverLocked records one edge delivery.
func (r *run) deliverLocked(to, from string) {
	if r.delivered[to] == nil {
		r.delivered[to] = map[string]bool{}
	}
	r.delivered[to][from] = true
}

// rearmLoopBodyLocked resets the loop's body for a new round: the back
// edge's target, every node that reaches this node without the back edge,
// and this node itself.
func (r *run) rearmLoopBodyLocked(back Edge) {
	idx := backIndex(r.g, back)
	body := map[string]bool{back.To: true, back.From: true}
	for _, n := range r.g.Nodes {
		if !body[n.ID] && reachesWithout(r.g, n.ID, back.From, idx) {
			body[n.ID] = true
		}
	}
	for id := range body {
		r.state[id] = statePending
		r.nodeRound[id]++
		r.roundResetLocked(id)
	}
}

// roundResetLocked clears a node's per-round bookkeeping.
func (r *run) roundResetLocked(id string) {
	delete(r.results, id)
	r.delivered[id] = map[string]bool{}
	delete(r.fanItems, id)
	r.fanCount[id] = 0
	kept := r.queueFan[:0]
	for _, inst := range r.queueFan {
		if inst.node != id {
			kept = append(kept, inst)
		}
	}
	r.queueFan = kept
}

// resolveSkipsLocked cascades skips: a node whose every incoming edge
// settled with no delivery is skipped.
func (r *run) resolveSkipsLocked() {
	for {
		changed := false
		for _, n := range r.g.Nodes {
			if r.state[n.ID] != statePending {
				continue
			}
			if r.effInDegree(n.ID) == 0 {
				continue // a source runs, never skips
			}
			anyDelivered, allSettled := false, true
			for i, e := range r.g.Edges {
				if e.To != n.ID || r.backEdges[i] {
					continue // a loop re-entry is not a dependency
				}
				switch r.state[e.From] {
				case stateDone:
					if e.Type == EdgeFan || r.delivered[n.ID][e.From] {
						anyDelivered = true
					}
				case stateSkipped:
					// nothing delivers from a skipped source
				default:
					allSettled = false
				}
			}
			if allSettled && !anyDelivered {
				r.state[n.ID] = stateSkipped
				r.emitLocked(Event{Kind: EvNode, Name: r.g.Name, Node: n.ID, NodeState: NodeSkipped})
				changed = true
			}
		}
		if !changed {
			return
		}
	}
}

// readyInstancesLocked returns runnable instances in a stable order:
// queued fan instances FIFO, then plain nodes by id.
func (r *run) readyInstancesLocked() []instance {
	var out []instance
	for _, inst := range r.queueFan {
		if r.inFlight[inst.key] {
			continue
		}
		out = append(out, inst)
	}
	var names []string
	for _, n := range r.g.Nodes {
		names = append(names, n.ID)
	}
	sort.Strings(names)
	for _, id := range names {
		if r.state[id] != statePending || r.fanLeft[id] > 0 {
			continue
		}
		// A node whose every non-loop incoming edge is settled-with-delivery
		// is runnable; a back edge is a re-entry signal, never a wait.
		anyDelivered, hasIncoming, waiting := false, false, false
		for i, e := range r.g.Edges {
			if e.To != id || r.backEdges[i] {
				continue
			}
			hasIncoming = true
			switch r.state[e.From] {
			case stateDone:
				if e.Type == EdgeFan || r.delivered[id][e.From] {
					anyDelivered = true
				}
			case stateSkipped:
			default:
				waiting = true
			}
		}
		if !waiting && (anyDelivered || !hasIncoming) {
			out = append(out, instance{node: id, key: fmt.Sprintf("%s@%d", id, r.nodeRound[id])})
		}
	}
	return out
}

// effInDegree counts a node's incoming edges excluding loop re-entries.
func (r *run) effInDegree(id string) int {
	n := 0
	for i, e := range r.g.Edges {
		if e.To == id && !r.backEdges[i] {
			n++
		}
	}
	return n
}

// fanFailure surfaces a deferred fan-expansion error.
func (r *run) fanFailure() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fanFail
}

func (r *run) snapshotRunning() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running
}

func (r *run) snapshotResults() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]any, len(r.results))
	for k, v := range r.results {
		out[k] = v
	}
	return out
}

// fanIndex parses the "#i" segment of a fan instance key.
func fanIndex(key string) int {
	var idx int
	if _, err := fmt.Sscanf(key[strings.Index(key, "#")+1:], "%d", &idx); err != nil {
		return 0
	}
	return idx
}

// isBackEdge reports whether a cond edge closes a loop (its target
// reaches its source without it).
func isBackEdge(g Graph, e Edge) bool {
	for i, e2 := range g.Edges {
		if e2.From == e.From && e2.To == e.To && e2.Type == EdgeCond {
			return reachesWithout(g, e.To, e.From, i)
		}
	}
	return false
}

// backIndex finds a back edge's index in the graph.
func backIndex(g Graph, e Edge) int {
	for i, e2 := range g.Edges {
		if e2.From == e.From && e2.To == e.To && e2.Type == EdgeCond {
			return i
		}
	}
	return -1
}

// initialEvent builds the run_started event with the card's node list.
func initialEvent(g Graph, runID string) Event {
	nodes := make([]NodeStatus, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		label := n.ID
		switch n.Type {
		case NodeTask:
			if n.Agent != nil && n.Agent.Name != "" {
				label = n.Agent.Name
			}
		case NodeCommand:
			if n.Command != nil && n.Command.Cmd != "" {
				label = n.Command.Cmd
			}
		case NodeReport:
			label = "report"
		}
		nodes = append(nodes, NodeStatus{ID: n.ID, Type: n.Type, Label: label})
	}
	return Event{Kind: EvRunStarted, Name: g.Name, RunID: runID, Nodes: nodes}
}

// reportText extracts the report text for the settled event.
func reportText(results map[string]any, reportID string) string {
	if reportID == "" {
		return ""
	}
	if res, ok := results[reportID]; ok {
		if text, ok := res.(string); ok {
			return text
		}
	}
	return ""
}
