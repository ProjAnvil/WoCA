//go:build live

package smoke_test

import (
	"path/filepath"

	"regexp"
	"strings"
	"testing"
)

// The presentation contract's form-routing axis (research report §6 T4): the
// system prompt routes the deliverable's form by intent — tables for fixed
// figures, prose for explanations, fenced mermaid for structure/flow,
// AppWrite when manipulating beats reading. These probes pin that the REAL
// model honors the routing: each probe states an intent without naming any
// form, and the assertion is structural over the turn's transcript (the
// tool-call list and the final text), never a judgment of prose quality.

// gfmTableSeparator matches a GFM table's delimiter row (|---|---| and the
// leading-pipe-less spelling alike), which is what separates a real table
// from a line that merely contains pipes.
var gfmTableSeparator = regexp.MustCompile(`(?m)^[ \t]*\|?[ \t:?-]*-[ \t:?|-]*\|`)

// hasGFMTable reports whether text carries a markdown table: a delimiter row
// plus at least one row of two or more pipes.
func hasGFMTable(text string) bool {
	if !gfmTableSeparator.MatchString(text) {
		return false
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.Count(line, "|") >= 2 && !strings.Contains(line, "---") {
			return true
		}
	}
	return false
}

// hasMermaidFence reports whether the final answer carries a fenced mermaid
// block — the form the rubric routes structure/flow requests to.
func hasMermaidFence(text string) bool {
	return strings.Contains(text, "```mermaid")
}

// appFiles returns the app files an AppWrite call left under the engine's
// workdir (.woca/apps/*.html), the tool's confinement directory.
func appFiles(t *testing.T) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(engWorkdir(), ".woca", "apps", "*.html"))
	if err != nil {
		t.Fatalf("glob app files: %v", err)
	}
	return matches
}

// TestLivePresentationFormRouting drives one probe per routing axis against
// the real model. Each probe is one fresh session and one turn; the probe
// wordings deliberately avoid naming any form (no "table", no "diagram", no
// "app") so the model must route on intent alone. Failing subtests print the
// final answer's head for diagnosis.
//
// Given the presentation contract's deliverable-form rubric in the system
// prompt, When the model answers intent-shaped probes, Then the transcript's
// structure matches the routed form on every axis.
func TestLivePresentationFormRouting(t *testing.T) {

	// Fixed figures the user will scan route to a markdown table, and never
	// to an app (a fixed number belongs in a table, not in AppWrite).
	t.Run("fixed figures route to a table", func(t *testing.T) {
		tr := probe(t, "Compare what we would pay per month for 500 build minutes on each of these CI options: GitHub Actions at $0.008 per minute, CircleCI at $0.010 per minute, and a self-hosted runner at a flat $40. I just need the totals to scan.")
		if !hasGFMTable(tr.result.Text) {
			t.Fatalf("no markdown table in the answer; head: %q", head(tr.result.Text))
		}
		if strings.Contains(strings.Join(tr.toolCalls, ","), "AppWrite") {
			t.Fatalf("fixed figures routed to AppWrite: %v", tr.toolCalls)
		}
	})

	// Manipulating the result (exploring a range, watching numbers move)
	// routes to AppWrite: the tool call fires and the confined file lands.
	t.Run("manipulation routes to AppWrite", func(t *testing.T) {
		tr := probe(t, "I want to feel how the trial-retention knob trades off against churn: retention going from 5% to 90% lifts lifetime value from 1.2x to 3.1x. Make it something I can drag and watch the numbers move.")
		if !strings.Contains(strings.Join(tr.toolCalls, ","), "AppWrite") {
			t.Fatalf("no AppWrite call (toolCalls: %v); head: %q", tr.toolCalls, head(tr.result.Text))
		}
		files := appFiles(t)
		if len(files) == 0 {
			t.Fatalf("AppWrite called but no .woca/apps/*.html landed under %s", engWorkdir())
		}
	})

	// Structure and flow route to a fenced mermaid diagram.
	t.Run("structure routes to mermaid", func(t *testing.T) {
		tr := probe(t, "Show me the shape of a request's trip through our stack: it enters at the edge, the bridge forwards it to the core, the core dispatches to a worker, and the worker writes back through the same path. I want to see the flow.")
		if !hasMermaidFence(tr.result.Text) {
			t.Fatalf("no fenced mermaid block; head: %q", head(tr.result.Text))
		}
	})

	// Explanations of how or why route to prose: the explanation itself must
	// be carried by connected sentences, not fragmented into a diagram or an
	// app (the contract's words are "do not fragment an explanation into
	// bullets or a table" — a supporting table beside the prose does not
	// fragment it, so the table negative is not asserted here).
	t.Run("explanation routes to prose", func(t *testing.T) {
		tr := probe(t, "Explain why our deploys got slower after we split the monolith into services — walk me through what actually adds the time.")
		text := tr.result.Text
		if hasMermaidFence(text) {
			t.Fatalf("explanation routed to a diagram; head: %q", head(text))
		}
		if strings.Contains(strings.Join(tr.toolCalls, ","), "AppWrite") {
			t.Fatalf("explanation routed to AppWrite: %v", tr.toolCalls)
		}
		if strings.Count(text, ".") < 3 {
			t.Fatalf("answer too thin for an explanation (%d sentences): %q", strings.Count(text, "."), head(text))
		}
	})
}

// transportFlake reports whether an errored turn failed on the transport
// (TLS corruption, EOF, reset) rather than on the model or the harness —
// the local network path to the provider intermittently corrupts streams,
// and such a failure says nothing about the routing under test.
func transportFlake(errText string) bool {
	for _, sig := range []string{"bad record MAC", "EOF", "connection reset", "unexpected EOF"} {
		if strings.Contains(errText, sig) {
			return true
		}
	}
	return false
}

// probe runs one intent probe against a FRESH engine per attempt: the local
// network path corrupts reused keep-alive connections (the first request on
// a fresh connection always gets through; later requests on the same pool
// die with TLS corruption), so every attempt — first try and each retry
// alike — starts a new engine and therefore a new connection pool. Retries
// happen ONLY on transport-flake signatures; a model answer, whatever it
// says, is never retried, so the assertion surface is unchanged.
func probe(t *testing.T, prompt string) turn {
	t.Helper()
	var tr turn
	for attempt := 1; attempt <= 3; attempt++ {
		eng := newLiveEngine(t)
		tr = ask(t, eng, prompt)
		if !tr.result.IsError {
			return tr
		}
		if !transportFlake(tr.result.ErrorText) {
			t.Fatalf("run errored: %s", tr.result.ErrorText)
		}
		t.Logf("transport flake on attempt %d (%s)", attempt, tr.result.ErrorText)
	}
	t.Fatalf("run errored after retries: %s", tr.result.ErrorText)
	return tr
}

// head returns the first 200 runes of an answer, for failure diagnosis.
func head(text string) string {
	runes := []rune(text)
	if len(runes) > 200 {
		runes = runes[:200]
	}
	return string(runes)
}
