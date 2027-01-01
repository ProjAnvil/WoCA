package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/platform/executor"
)

// Invoker is the agent-plane seam one task executes through: history in,
// settled transcript out, thread = conversation continuity. The serve
// composition binds it to *agent.Agent.Invoke; tests bind fakes.
type Invoker func(ctx context.Context, history []messages.Message, threadID string) ([]messages.Message, error)

// AgentTasks adapts workflow TaskRequests onto the agent plane. Every task
// carries its origin (the spawning run and tool call), so undo, the
// command ledger, and tenant propagation group the derived conversation's
// work under the spawning run; tasks on one agent name share one thread
// (checkpoint continuity — the conversation keeps its context), and a
// templated fan-out name gets one thread per item.
type AgentTasks struct {
	// Invoke runs one task conversation.
	Invoke Invoker
	// RunID identifies the spawning run (the shell-owner attribution).
	RunID string
	// CallID identifies the spawning tool call ("" falls back to RunID).
	CallID string
}

// Task runs one task request as an agent conversation turn.
func (t AgentTasks) Task(ctx context.Context, req TaskRequest) (TaskResult, error) {
	callID := t.CallID
	if callID == "" {
		callID = t.RunID
	}
	ctx = agent.WithCallOrigin(ctx, callID, t.RunID)

	hist := make([]messages.Message, 0, 2)
	if req.Persona != "" {
		// The persona heads the conversation as its system message, frozen
		// across every task on the thread.
		hist = append(hist, messages.System(req.Persona))
	}
	hist = append(hist, messages.Human(req.Prompt))

	final, err := t.Invoke(ctx, hist, threadFor(t.RunID, req.Agent))
	if err != nil {
		return TaskResult{}, err
	}
	text := lastAIText(final)
	if req.Schema == nil {
		return TaskResult{Value: text}, nil
	}
	v, err := decodeObjectAnswer(text)
	if err != nil {
		return TaskResult{}, fmt.Errorf("answer is not a JSON object: %v", err)
	}
	return TaskResult{Value: v}, nil
}

// threadFor derives the conversation thread for one workflow agent: the
// same run and agent name always map to the same thread.
func threadFor(runID, agentName string) string {
	return "wf-" + runID + "-" + agentName
}

// lastAIText returns the final assistant text of a settled transcript.
func lastAIText(final []messages.Message) string {
	for i := len(final) - 1; i >= 0; i-- {
		if final[i].Role == messages.RoleAI {
			return final[i].Content
		}
	}
	return ""
}

// decodeObjectAnswer parses a task answer as a JSON object, tolerating
// the fenced form models commonly emit.
func decodeObjectAnswer(text string) (map[string]any, error) {
	body := strings.TrimSpace(text)
	if strings.HasPrefix(body, "```") {
		if _, rest, ok := strings.Cut(body, "\n"); ok {
			body = strings.TrimSpace(rest)
		}
		body = strings.TrimSpace(strings.TrimSuffix(body, "```"))
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		return nil, err
	}
	return v, nil
}

// ExecCommands adapts workflow CommandRequests onto the process executor
// (the same backend the built-in Bash tool routes through): fixed argv,
// never a shell, exit codes as values.
func ExecCommands(exec executor.Executor, workdir string) CommandExecutor {
	return func(ctx context.Context, req CommandRequest) (CommandResult, error) {
		timeout := time.Duration(req.TimeoutMs) * time.Millisecond
		if timeout <= 0 {
			timeout = 120 * time.Second
		}
		runCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		res, err := exec.Exec(runCtx, executor.ExecRequest{
			Name: req.Cmd,
			Args: req.Args,
			Dir:  workdir,
		})
		if err != nil {
			if runCtx.Err() == context.DeadlineExceeded {
				return CommandResult{}, fmt.Errorf("command %q timed out after %s", req.Cmd, timeout)
			}
			return CommandResult{}, err
		}
		return CommandResult{
			ExitCode: res.ExitCode,
			Stdout:   string(res.Stdout),
			Stderr:   string(res.Stderr),
		}, nil
	}
}
