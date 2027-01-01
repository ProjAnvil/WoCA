package workflow

import (
	"context"
	"fmt"
	"sync"
)

// TaskRequest is one task-node execution issued to the host seam.
type TaskRequest struct {
	// Agent is the conversation identity (same name across tasks = one
	// conversation); Persona is frozen at first use.
	Agent   string
	Persona string
	// Prompt is the fully rendered prompt ({{item}} already bound).
	Prompt string
	// Schema validates the answer; nil wants prose.
	Schema *Schema
	// Key identifies this task instance for journal replay (node#fan@round).
	Key string
}

// TaskResult carries the task's answer (validated when Schema was set).
type TaskResult struct {
	Value any
}

// TaskExecutor runs one task. A failed or invalid answer reports as an
// error and fails the run.
type TaskExecutor func(ctx context.Context, req TaskRequest) (TaskResult, error)

// CommandRequest is one command-node execution: fixed argv, never a shell.
type CommandRequest struct {
	Cmd       string
	Args      []string
	TimeoutMs int64
}

// CommandResult carries the command outcome; a nonzero exit code is a
// value the graph branches on, not an error.
type CommandResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// CommandExecutor runs one command. Only spawn failure and timeout
// reject.
type CommandExecutor func(ctx context.Context, req CommandRequest) (CommandResult, error)

// Journal persists settled task and command instances so a resumed or
// amended run replays them at zero cost. Keys carry the instance identity
// plus the rendered prompt (byte-identical work settles from the record).
type Journal interface {
	LookupTask(ctx context.Context, key string) (TaskResult, bool)
	RecordTask(ctx context.Context, key string, res TaskResult) error
	LookupCommand(ctx context.Context, key string) (CommandResult, bool)
	RecordCommand(ctx context.Context, key string, res CommandResult) error
}

// taskKey builds the journal key for one task instance.
func taskKey(req TaskRequest) string {
	return fmt.Sprintf("task|%s|%s", req.Key, req.Prompt)
}

// commandKey builds the journal key for one command instance.
func commandKey(req CommandRequest) string {
	return fmt.Sprintf("cmd|%s|%v", req.Cmd, req.Args)
}

// MemJournal is the in-memory Journal (tests and the default no-persist
// posture).
type MemJournal struct {
	mu       sync.Mutex
	tasks    map[string]TaskResult
	commands map[string]CommandResult
}

// NewMemJournal returns an empty in-memory journal.
func NewMemJournal() *MemJournal {
	return &MemJournal{tasks: map[string]TaskResult{}, commands: map[string]CommandResult{}}
}

// LookupTask returns a settled task by key.
func (j *MemJournal) LookupTask(_ context.Context, key string) (TaskResult, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	res, ok := j.tasks[key]
	return res, ok
}

// RecordTask settles a task.
func (j *MemJournal) RecordTask(_ context.Context, key string, res TaskResult) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.tasks[key] = res
	return nil
}

// LookupCommand returns a settled command by key.
func (j *MemJournal) LookupCommand(_ context.Context, key string) (CommandResult, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	res, ok := j.commands[key]
	return res, ok
}

// RecordCommand settles a command.
func (j *MemJournal) RecordCommand(_ context.Context, key string, res CommandResult) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.commands[key] = res
	return nil
}

// validateAnswer checks a task answer against its schema; the empty error
// means the answer passes.
func validateAnswer(s *Schema, answer any) error {
	if s == nil {
		return nil
	}
	m, ok := answer.(map[string]any)
	if !ok {
		return fmt.Errorf("task answer must be an object, got %T", answer)
	}
	for name, f := range s.Fields {
		v, present := m[name]
		if !present {
			return fmt.Errorf("task answer is missing field %q", name)
		}
		switch f.Type {
		case "string":
			if _, ok := v.(string); !ok {
				return fmt.Errorf("field %q must be a string, got %T", name, v)
			}
		case "number":
			if _, ok := numberOf(v); !ok {
				return fmt.Errorf("field %q must be a number, got %T", name, v)
			}
		case "boolean":
			if _, ok := v.(bool); !ok {
				return fmt.Errorf("field %q must be a boolean, got %T", name, v)
			}
		case "enum":
			sv, ok := v.(string)
			if !ok {
				return fmt.Errorf("field %q must be one of %v, got %T", name, f.Enum, v)
			}
			matched := false
			for _, e := range f.Enum {
				if sv == e {
					matched = true
					break
				}
			}
			if !matched {
				return fmt.Errorf("field %q must be one of %v, got %q", name, f.Enum, sv)
			}
		case "array":
			if _, ok := v.([]any); !ok {
				return fmt.Errorf("field %q must be an array, got %T", name, v)
			}
		}
	}
	return nil
}
