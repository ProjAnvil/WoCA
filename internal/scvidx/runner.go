// Package scvidx runs the SCV analyzer over a workspace for the idle
// code-index driver: it locates the scv executable, runs one analysis
// (structure graph plus, with a model configured, the four documents),
// and parses the run's NDJSON event contract. The generated documents
// are injected into the memory engine by inject.go.
//
// LadyM v0.11.0 stopped parsing code; SCV owns code structure. This
// package is the bridge from "SCV analyzed the tree" to "woca remembers
// the codebase".

package scvidx

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/projanvil/woca/engine/platform/executor"
)

// APIKeyEnv is the environment variable the model key reaches the scv
// child through (--api-key-env; the key never travels in argv).
const APIKeyEnv = "WOCA_SCV_MODEL_KEY"

// RunTimeout bounds one analysis run.
const RunTimeout = 30 * time.Minute

// Run states reported by Run, mirroring the scv job lifecycle's terminal
// states (a degraded run still produced its artifacts).
const (
	StateDone    = "done"
	StateSkipped = "skipped"
	StateFailed  = "failed"
)

// RunInput describes one analysis.
type RunInput struct {
	// Workspace is the absolute source root to analyze (read-only for SCV).
	Workspace string
	// Project names the analysis directory under the SCV home
	// (<home>/analysis/<project>); empty derives a slug from the workspace.
	Project string
	// ScvHome is the SCV home SCV writes into (created when absent).
	ScvHome string
	// Bin is the resolved scv executable (from Locate).
	Bin string
	// Model credentials; an empty Model runs structure-only (no docs).
	Provider string
	BaseURL  string
	Model    string
	APIKey   string
	// Lang selects the document language (en | zh-cn); empty keeps SCV's
	// own default.
	Lang string
	// Timeout bounds the run; zero means RunTimeout.
	Timeout time.Duration
	// Exec runs the child; nil uses the local executor.
	Exec executor.Executor
}

// RunResult is the outcome of one analysis run.
type RunResult struct {
	// State is done (artifacts produced), skipped (HEAD unchanged —
	// nothing new to inject) or failed.
	State string
	// OutputDir is the analysis directory (structure.vg and the documents).
	OutputDir string
	// Docs lists the generated document paths (done runs only).
	Docs []string
	// Events counts the NDJSON events parsed off the run.
	Events int
	// Err carries the failure detail for failed runs.
	Err error
}

// Locate resolves the scv executable: an explicit override wins, then
// $SCV_HOME/bin/scv, then ~/.scv-native/bin/scv, then PATH.
func Locate(override string) (string, error) {
	if p := strings.TrimSpace(override); p != "" {
		if _, err := os.Stat(p); err != nil {
			return "", fmt.Errorf("scv: configured binary %q not found: %w", p, err)
		}
		return p, nil
	}
	if home := os.Getenv("SCV_HOME"); home != "" {
		p := filepath.Join(home, "bin", "scv")
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".scv-native", "bin", "scv")
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return exec.LookPath("scv")
}

// DefaultScvHome is the SCV home the idle driver manages when the
// setting is empty: under the woca home, never the user's own ~/.scv.
func DefaultScvHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("scv: resolve home: %w", err)
	}
	return filepath.Join(home, ".woca", "scv"), nil
}

// Slug derives an SCV project name from a workspace path: the directory
// base, lowercased, with anything that is not [a-z0-9-_.] folded to '-'.
func Slug(workspace string) string {
	base := strings.ToLower(filepath.Base(strings.TrimRight(workspace, "/")))
	var b strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" || out == "." {
		return "workspace"
	}
	return out
}

// event mirrors one NDJSON line of `scv run` stdout (the frozen contract
// shared with the job's durable events.jsonl).
type event struct {
	ID     string         `json:"id"`
	Seq    int            `json:"seq"`
	TS     time.Time      `json:"ts"`
	Type   string         `json:"type"`
	Stage  string         `json:"stage"`
	Detail map[string]any `json:"detail,omitempty"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// Run executes one SCV analysis over the workspace. The child runs
// through Executor.Start (not Exec): SCV spawns its own subprocess tree,
// and only the started-process path terminates the whole process group
// on timeout — an Exec timeout would kill just the scv binary while its
// children hold the output pipes.
func Run(ctx context.Context, in RunInput) RunResult {
	ex := in.Exec
	if ex == nil {
		ex = executor.NewLocal()
	}
	timeout := in.Timeout
	if timeout <= 0 {
		timeout = RunTimeout
	}
	if err := os.MkdirAll(in.ScvHome, 0o755); err != nil {
		return RunResult{State: StateFailed, Err: fmt.Errorf("scv: create home: %w", err)}
	}
	project := in.Project
	if project == "" {
		project = Slug(in.Workspace)
	}

	args := []string{
		"run", in.Workspace,
		"--project", project,
		"--scv-home", in.ScvHome,
		"--skip-unchanged",
		"--quiet",
	}
	if in.Model != "" {
		args = append(args, "--provider", in.Provider, "--model", in.Model, "--api-key-env", APIKeyEnv)
		if in.BaseURL != "" {
			args = append(args, "--base-url", in.BaseURL)
		}
	}
	if in.Lang != "" {
		args = append(args, "--lang", in.Lang)
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	env := os.Environ()
	if in.APIKey != "" {
		env = append(env, APIKeyEnv+"="+in.APIKey)
	}
	var stdout, stderr bytes.Buffer
	proc, err := ex.Start(runCtx, executor.ExecRequest{
		Name: in.Bin, Args: args, Dir: in.Workspace, Env: env,
	}, executor.StartOptions{Stdout: &stdout, Stderr: &stderr})
	if err != nil {
		return RunResult{State: StateFailed, Err: fmt.Errorf("scv: start: %w", err)}
	}
	waitErr := proc.Wait()

	out := parseEvents(stdout.Bytes())
	out.OutputDir = outputDir(out.OutputDir, in.ScvHome, project)
	if waitErr != nil {
		out.State = StateFailed
		if out.Err == nil {
			var exitErr *executor.ExitError
			if errors.As(waitErr, &exitErr) {
				out.Err = fmt.Errorf("scv: exit %d: %s", exitErr.Code, strings.TrimSpace(stderr.String()))
			} else {
				out.Err = fmt.Errorf("scv: run: %w", waitErr)
			}
		}
		return out
	}
	if out.State == "" {
		out.State = StateDone
	}
	return out
}

// parseEvents decodes the NDJSON event stream, landing on the terminal
// job_result event for state, output dir, docs and failure detail.
func parseEvents(stdout []byte) RunResult {
	var out RunResult
	sc := bufio.NewScanner(strings.NewReader(string(stdout)))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var ev event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue // human diagnostics ride the same stream; skip them
		}
		out.Events++
		if ev.Type == "job_result" {
			switch s, _ := ev.Detail["state"].(string); s {
			case StateSkipped:
				out.State = StateSkipped
			default:
				out.State = StateDone
			}
			if d, ok := ev.Detail["output_dir"].(string); ok {
				out.OutputDir = d
			}
			if docs, ok := ev.Detail["docs"].([]any); ok {
				for _, d := range docs {
					if s, ok := d.(string); ok {
						out.Docs = append(out.Docs, s)
					}
				}
			}
			if ev.Error != nil {
				out.Err = errors.New(ev.Error.Code + ": " + ev.Error.Message)
			}
		}
	}
	return out
}

// outputDir falls back to the computed analysis path when the terminal
// event did not carry one (older scv builds, or a stream the parser
// could not land on).
func outputDir(fromEvent, scvHome, project string) string {
	if fromEvent != "" {
		return fromEvent
	}
	return filepath.Join(scvHome, "analysis", project)
}
