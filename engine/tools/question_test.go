package tools

import (
	"strings"
	"testing"
)

// Given the AskUserQuestion tool,
// When it is invoked with one question and then with none,
// Then the valid call defers to the harness and the empty call errors.
func TestAskUserQuestionTool(t *testing.T) {
	tool := AskUserQuestionTool()
	res, err := tool.Invoke(t.Context(), map[string]any{
		"questions": []map[string]any{{"question": "Which library?"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "handled by the harness") {
		t.Fatalf("AskUserQuestion = %q", res.Content)
	}
	if _, err := tool.Invoke(t.Context(), map[string]any{"questions": []map[string]any{}}); err == nil ||
		!strings.Contains(err.Error(), "at least one question") {
		t.Fatalf("empty questions error = %v", err)
	}
}

// Given the EnterPlanMode and ExitPlanMode tools,
// When each is invoked,
// Then both report they are handled by the harness.
func TestPlanModeTools(t *testing.T) {
	enter := EnterPlanModeTool()
	res, err := enter.Invoke(t.Context(), map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "EnterPlanMode is handled by the harness") {
		t.Fatalf("EnterPlanMode = %q", res.Content)
	}
	exit := ExitPlanModeTool()
	res, err = exit.Invoke(t.Context(), map[string]any{"plan": "do it"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "ExitPlanMode is handled by the harness") {
		t.Fatalf("ExitPlanMode = %q", res.Content)
	}
}

// Given a multiselect question with option descriptions and a plain
// single-select one,
// When FormatQuestion renders each,
// Then headers, numbering, descriptions, the multiselect hint, and the
// 1-based index all appear as specified.
func TestFormatQuestion(t *testing.T) {
	q := Question{
		Question: "Deploy where?",
		Header:   "Deploy",
		Options: []QuestionOption{
			{Label: "staging"},
			{Label: "prod", Description: "the real thing"},
		},
		MultiSelect: true,
	}
	got := FormatQuestion(0, q)
	for _, want := range []string{
		"Deploy\n",
		"1. Deploy where?\n",
		"   1) staging\n",
		"   2) prod — the real thing\n",
		"(select multiple, comma-separated)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("FormatQuestion missing %q in:\n%s", want, got)
		}
	}

	plain := FormatQuestion(2, Question{Question: "Continue?", Options: []QuestionOption{{Label: "yes"}}})
	if plain != "3. Continue?\n   1) yes\n" {
		t.Errorf("plain question = %q", plain)
	}
	if !strings.Contains(plain, "3. Continue?") {
		t.Errorf("plain question missing index:\n%s", plain)
	}
}
