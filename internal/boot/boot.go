// Package boot renders the CLI's startup and shutdown choreography: the
// ASCII banner and one aligned line per component lifecycle event. The
// lines are plain stderr (monochrome, no ANSI escapes) — the same human
// channel as the "woca web:" line, so machine consumers of stdout stay
// untouched.

package boot

import (
	"fmt"
	"io"
	"sync"
	"time"
)

// Version is the version string the banner prints; the binary's main
// package assigns it at init (the engine-agnostic servefront layer has no
// version of its own).
var Version = "dev"

// banner is the woca wordmark in block letters (monochrome by design —
// woca's visual language is black/white/grey).
const banner = `██╗    ██╗ ██████╗ ██████╗ ███████╗
██║    ██║██╔═══██╗██╔══██╗██╔════╝
██║ █╗ ██║██║   ██║██║  ██║█████╗
██║███╗██║██║   ██║██║  ██║██╔══╝
╚███╔███╔╝╚██████╔╝██████╔╝███████╗
 ╚══╝╚══╝ ╚═════╝ ╚═════╝ ╚══════╝`

// Banner writes the wordmark and version line.
func Banner(w io.Writer) {
	fmt.Fprintf(w, "\n%s\n  woca %s — langgraph-style coding agent\n\n", banner, Version)
}

// stepWidth is the component-name column width every step line pads its
// name to, so the ready/stopped verdicts align down the screen.
const stepWidth = 24

func stepLine(marker, name, verdict, detail string) string {
	line := fmt.Sprintf(" %s %-*s %s", marker, stepWidth, name, verdict)
	if detail != "" {
		line += "  " + detail
	}
	return line
}

// entry records one started component for the shutdown report. stop is
// optional: nil marks a context-driven component (its goroutines end with
// the serve context), non-nil runs at shutdown before the line prints.
type entry struct {
	name string
	stop func()
}

// Reporter prints the boot sequence and, on Shutdown, the mirrored
// stop sequence in reverse start order.
type Reporter struct {
	w    io.Writer
	mu   sync.Mutex
	keys []entry
}

// New returns a Reporter writing to w.
func New(w io.Writer) *Reporter {
	return &Reporter{w: w}
}

// Start runs fn inline and prints one aligned line for it: "ready" with
// the returned detail and the wall-clock duration, or the failure marker
// with the error. The component is recorded for the shutdown report only
// on success.
func (r *Reporter) Start(name string, fn func() (string, error)) error {
	begin := time.Now()
	detail, err := fn()
	if err != nil {
		fmt.Fprintln(r.w, stepLine("✗", name, "failed", err.Error()))
		return err
	}
	fmt.Fprintln(r.w, stepLine("·", name, "ready", fmt.Sprintf("%s (%s)", detail, time.Since(begin).Round(time.Millisecond))))
	r.record(entry{name: name})
	return nil
}

// Note prints a fact line (a component that needs no run — the workspace
// path, an endpoint) in the same aligned shape. Notes never appear in the
// shutdown report.
func (r *Reporter) Note(name, detail string) {
	fmt.Fprintln(r.w, stepLine("·", name, "—", detail))
}

// Stopped registers a component that is already stopped at the time of
// the report (e.g. drained by the HTTP shutdown path before Shutdown
// runs) — it only gains its shutdown line, never a start line.
func (r *Reporter) Stopped(name string) {
	r.record(entry{name: name})
}

// StoppedWith is Stopped plus a stop action that runs (before the line
// prints) at shutdown — for components whose teardown is an explicit
// call rather than context cancellation.
func (r *Reporter) StoppedWith(name string, stop func()) {
	r.record(entry{name: name, stop: stop})
}

func (r *Reporter) record(e entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = append(r.keys, e)
}

// Shutdown prints the stop sequence for every recorded component, in
// reverse start order (the natural teardown order: what started last,
// stops first), running each entry's stop action when it has one. It is
// idempotent — the second call prints nothing.
func (r *Reporter) Shutdown() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.keys == nil {
		return
	}
	fmt.Fprintln(r.w, "\n · shutting down")
	for i := len(r.keys) - 1; i >= 0; i-- {
		e := r.keys[i]
		if e.stop != nil {
			e.stop()
		}
		fmt.Fprintln(r.w, stepLine("·", e.name, "stopped", ""))
	}
	r.keys = nil
	fmt.Fprint(r.w, " · woca exited cleanly\n\n")
}

// Pad is exported for tests asserting the aligned line shape.
func Pad(name string) string { return fmt.Sprintf("%-*s", stepWidth, name) }
