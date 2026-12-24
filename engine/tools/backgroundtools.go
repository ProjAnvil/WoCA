// backgroundtools.go exposes the background-shell tools to the model:
// BashOutput, BashInput and KillShell, with the output caps they share.
// The shell runtime lives in background.go/backgroundshell.go.
package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	coretools "github.com/projanvil/langchain-golang/core/tools"
)

// NotificationOutputCap bounds the output tail included in a completion
// notification so a chatty command cannot flood the context.
const NotificationOutputCap = 2000

// MaxBufferedOutputBytes caps the combined output one background shell
// buffers in memory (keep-tail, spec F3): once the cap is reached the buffer
// keeps the newest bytes and counts the dropped prefix, which reads surface
// as a loud "[N older bytes truncated]" marker — never silent loss.
const MaxBufferedOutputBytes = 1 << 20

// MaxFinishedRecordsPerSession caps how many finished records each session
// keeps per manager (spec F4) — the newest finished background shells here
// and the newest finished tasks in agent.TaskManager; running records are
// always kept, and the unscoped ("") bucket follows the same rule.
const MaxFinishedRecordsPerSession = 20

// MaxWaitMS is the largest BashOutput wait_ms (10 minutes); longer requests
// are clamped so a typo cannot pin a tool round for hours.
const MaxWaitMS = 600000

// bashOutputTool polls a background shell's output, optionally blocking
// until it finishes.
func bashOutputTool(bg *BackgroundShells) coretools.Tool {
	t := MustTool(coretools.FromFunc("BashOutput",
		"Get the current output and status of a background shell started with Bash run_in_background. Returns the buffered stdout/stderr (at most the newest 1 MiB is kept; when older output was dropped, the text starts with a \"[N older bytes truncated]\" marker naming the dropped byte count), whether it is still running, and its exit code once finished. Set wait_ms to block inside this call until the shell finishes or the wait elapses (max 600000ms), instead of polling repeatedly.",
		func(ctx context.Context, a struct {
			ShellID string `json:"shell_id"`
			WaitMS  int    `json:"wait_ms,omitempty"`
		}) (coretools.Result, error) {
			id := strings.TrimSpace(a.ShellID)
			session := sessionFromCtx(ctx)
			if a.WaitMS > 0 {
				wait := time.Duration(min(a.WaitMS, MaxWaitMS)) * time.Millisecond
				// Unknown and foreign ids return immediately from Wait;
				// OutputFor renders the error below.
				_, _ = bg.WaitFor(ctx, session, id, wait)
			}
			out, st, err := bg.OutputFor(session, id)
			if err != nil {
				// The listing carries only the shells this session can see,
				// and the message names no shell id at all — a foreign id
				// must stay indistinguishable from a nonexistent one.
				return coretools.Result{Content: fmt.Sprintf("Error: no background shell (started shells: %s)", formatShellIDs(bg.ListFor(session)))}, nil
			}
			var b strings.Builder
			state := "running"
			if !st.Running {
				state = fmt.Sprintf("done (exit code %d)", st.ExitCode)
			}
			fmt.Fprintf(&b, "shell %s: %s\ncommand: %s\n", st.ID, state, st.Command)
			if out == "" {
				b.WriteString("(no output yet)\n")
			} else {
				b.WriteString(out)
				if !strings.HasSuffix(out, "\n") {
					b.WriteString("\n")
				}
			}
			return coretools.Result{Content: b.String()}, nil
		}))
	return t
}

// killShellTool terminates a background shell.
func killShellTool(bg *BackgroundShells) coretools.Tool {
	t := MustTool(coretools.FromFunc("KillShell",
		"Terminate a background shell started with Bash run_in_background. Use when a background command is no longer needed or is misbehaving.",
		func(ctx context.Context, a struct {
			ShellID string `json:"shell_id"`
		}) (coretools.Result, error) {
			st, alreadyFinished, err := bg.KillFor(sessionFromCtx(ctx), strings.TrimSpace(a.ShellID), StopByModel)
			if err != nil {
				return coretools.Result{Content: "Error: " + err.Error()}, nil
			}
			if alreadyFinished {
				return coretools.Result{Content: fmt.Sprintf("shell %s already finished (exit code %d)", st.ID, st.ExitCode)}, nil
			}
			if st.Running {
				return coretools.Result{Content: fmt.Sprintf("kill signal sent to shell %s (%s)", st.ID, st.Command)}, nil
			}
			return coretools.Result{Content: fmt.Sprintf("shell %s already finished (exit code %d)", st.ID, st.ExitCode)}, nil
		}))
	return t
}

// bashInputTool writes to a background shell's standard input.
func bashInputTool(bg *BackgroundShells) coretools.Tool {
	t := MustTool(coretools.FromFunc("BashInput",
		"Write to the standard input of a background shell started with Bash run_in_background — answer prompts, feed data to filters. Set close_stdin=true to signal EOF once you are done writing; stdin consumers (cat, read loops) usually finish only then.",
		func(ctx context.Context, a struct {
			ShellID    string `json:"shell_id"`
			Input      string `json:"input,omitempty"`
			CloseStdin bool   `json:"close_stdin,omitempty"`
		}) (coretools.Result, error) {
			id := strings.TrimSpace(a.ShellID)
			if err := bg.WriteStdinFor(sessionFromCtx(ctx), id, a.Input, a.CloseStdin); err != nil {
				return coretools.Result{Content: "Error: " + err.Error()}, nil
			}
			action := fmt.Sprintf("wrote %d bytes to shell %s stdin", len(a.Input), id)
			if a.CloseStdin {
				action += " and closed it (EOF)"
			}
			return coretools.Result{Content: action}, nil
		}))
	return t
}

func formatShellIDs(list []BackgroundShellStatus) string {
	if len(list) == 0 {
		return "none"
	}
	ids := make([]string, 0, len(list))
	for _, st := range list {
		ids = append(ids, st.ID)
	}
	return strings.Join(ids, ", ")
}
