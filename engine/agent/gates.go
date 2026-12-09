// Go-level harness gates (spec 2026-12-09 §6.5): the Go twins of Stop
// and PreCompact hook commands, injected as funcs at assembly and run at
// the same emission points the shell hooks run — in-process, no command
// execution.

package agent

import "context"

// StopGateFunc is a Go stop validator: "" lets the run end; a non-empty
// reason blocks the stop and feeds the text back to the model for one
// more round (the same contract as a Stop hook's exit-2 feedback).
type StopGateFunc func(ctx context.Context) string

// CompactInjectFunc injects context at compaction time: its text is
// appended to the compacted history's system side, re-establishing
// constraints the summary would otherwise drop (the PreCompact twin).
type CompactInjectFunc func(ctx context.Context) string

// runStopGates runs the Go stop gates after the shell Stop hooks; the
// first non-empty reason wins (gates cannot un-block what a hook already
// blocked).
func (a *Agent) runStopGates(ctx context.Context) string {
	for _, gate := range a.stopGates {
		if reason := gate(ctx); reason != "" {
			return reason
		}
	}
	return ""
}

// compactInjection collects the compact-time injections (deterministic
// order: injection order).
func (a *Agent) compactInjection(ctx context.Context) string {
	out := ""
	for _, inj := range a.compactInjectors {
		out += inj(ctx) + "\n\n"
	}
	return out
}
