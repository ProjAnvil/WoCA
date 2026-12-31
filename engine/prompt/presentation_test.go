package prompt

import (
	"strings"
	"testing"
)

// Given the assembled prompt, When the presentation sections are checked,
// Then User updates narrates progress between tool calls, sits after
// Using your tools in the fixed section order, and carries example
// one-liners of the cadence.
func TestUserUpdatesSection(t *testing.T) {
	isolatedHome(t)
	got := Build(t.TempDir(), "", "")
	for _, want := range []string{
		"# User updates",
		"1-2 sentences",
		"heads-down stretch",
		"say so explicitly",
		"never remove them",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("user updates section missing %q", want)
		}
	}
	if n := strings.Count(got, `"I've explored the repo`); n != 1 {
		t.Errorf("example updates missing (count=%d)", n)
	}
	if strings.Count(got, `"Found it: the retry loop`)+strings.Count(got, `"Heads-down for a while`) != 2 {
		t.Error("expected the discovery and heads-down example one-liners")
	}
	order(t, got, "# Using your tools", "# User updates", "# Tone and style")
}

// Given the replaced concision block, When the prompt is assembled, Then
// the closing-message section carries the final-answer discipline and the
// old "# Output efficiency" header is gone (replaced, not stacked).
func TestFinalAnswerDisciplineReplacesOutputEfficiency(t *testing.T) {
	isolatedHome(t)
	got := Build(t.TempDir(), "", "")
	if strings.Contains(got, "Output efficiency") {
		t.Fatal("old # Output efficiency block must be replaced, not kept")
	}
	for _, want := range []string{
		"# Presenting your work",
		"like an update from a concise teammate",
		"no more than 10 lines",
		"never re-paste the contents of files",
		"conversational turns stay conversational",
		"Try the simplest approach first",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("final-answer discipline missing %q", want)
		}
	}
	// The replaced block's one unique work-selection rule survived the
	// replacement: it moved to Doing tasks, once.
	if n := strings.Count(got, "Try the simplest approach first"); n != 1 {
		t.Errorf("simplest-approach rule appears %d times, want 1", n)
	}
	order(t, got, "# Tone and style", "# Presenting your work", "# Choosing the deliverable form")
}

// Given the deliverable-form rubric, When the prompt is assembled, Then
// it routes form by intent (verb-routing) across table, prose, a fenced
// mermaid diagram, plan mode, AskUserQuestion, AppWrite, and the
// task-gated TodoWrite line.
func TestDeliverableFormRubric(t *testing.T) {
	isolatedHome(t)
	got := Build(t.TempDir(), "", "")
	for _, want := range []string{
		"# Choosing the deliverable form",
		"Route on the verb, not the noun",
		"markdown table for fixed figures",
		"Use prose for explanations",
		"fenced mermaid diagram when the user needs to see structure or flow",
		"plan mode for complex multi-step implementation",
		"only when the answer changes what you do next",
		"when manipulating the result beats reading it",
		"not an app",
		"Use TodoWrite to keep a live list for multi-step work",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("deliverable-form rubric missing %q", want)
		}
	}
	// The rubric routes to the canonical sections instead of duplicating
	// them: the when-not rules for plan mode and the todo list each appear
	// exactly once, in their owning section.
	for _, once := range []string{
		"Do not use plan mode for simple research or explanation tasks.",
		"do not keep a list for simple or single-step requests",
	} {
		if n := strings.Count(got, once); n != 1 {
			t.Errorf("rule %q appears %d times, want exactly 1 (no parallel copies)", once, n)
		}
	}
	if strings.Contains(deliverableForm(false), "Use TodoWrite") {
		t.Error("TodoWrite line must be gated on task support (hasTasks=false)")
	}
	order(t, got, "# Presenting your work", "# Choosing the deliverable form", "# Context management")
}

// Given every registered style, When BuildWithStyle assembles the prompt,
// Then each build still contains the new presentation sections inside the
// shared base and the style text still appends after it (FindStyle and
// BuildWithStyle behavior unchanged).
func TestStylesStillAppendOverPresentationSections(t *testing.T) {
	isolatedHome(t)
	dir := t.TempDir()
	base := BuildWithStyle(dir, "", "m", "default")
	for _, s := range Styles {
		if _, ok := FindStyle(s.Name); !ok {
			t.Fatalf("FindStyle(%q) missing", s.Name)
		}
		styled := BuildWithStyle(dir, "", "m", s.Name)
		for _, want := range []string{"# User updates", "# Presenting your work", "# Choosing the deliverable form"} {
			if !strings.Contains(styled, want) {
				t.Errorf("style %q build missing %q", s.Name, want)
			}
		}
		if s.Text != "" && !strings.HasPrefix(styled, base) {
			t.Errorf("style %q must append after the shared base", s.Name)
		}
	}
	if _, ok := FindStyle("no-such-style"); ok {
		t.Error("unknown style must not resolve")
	}
}

// order asserts that each header appears in got, in the given sequence.
func order(t *testing.T, got string, headers ...string) {
	t.Helper()
	prev := -1
	for _, h := range headers {
		i := strings.Index(got, h)
		if i < 0 {
			t.Fatalf("header %q missing from prompt:\n%s", h, got)
		}
		if i < prev {
			t.Fatalf("header %q out of order (at %d, previous at %d)", h, i, prev)
		}
		prev = i
	}
}
