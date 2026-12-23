package diffutil

import (
	"strings"
	"testing"
)

func script(t *testing.T, a, b string) []Op {
	t.Helper()
	return Diff(SplitLines(a), SplitLines(b))
}

// Given identical texts, When Diff and Unified run, Then only context ops
// come back and Unified renders an empty diff.
func TestDiffIdentical(t *testing.T) {
	ops := script(t, "a\nb\nc\n", "a\nb\nc\n")
	if len(ops) != 3 || ops[0].Kind != '=' {
		t.Fatalf("want 3 context ops, got %v", ops)
	}
	if s := Unified("f", []byte("a\nb\n"), []byte("a\nb\n"), 3); s != "" {
		t.Fatalf("identical input must render empty diff, got %q", s)
	}
}

// Given a modified middle line and one appended line, When Diff and
// Counts run, Then the ops render as context, -two/+TWO modify, append,
// and counts report 2 added / 1 removed.
func TestDiffInsertDeleteModify(t *testing.T) {
	// middle line modified + one appended
	ops := script(t, "one\ntwo\nthree\n", "one\nTWO\nthree\nfour\n")
	var got []string
	for _, op := range ops {
		got = append(got, string(op.Kind)+op.Line)
	}
	want := "=one,-two,+TWO,=three,+four"
	if strings.Join(got, ",") != want {
		t.Fatalf("ops = %v, want %s", got, want)
	}
	added, removed := Counts(ops)
	if added != 2 || removed != 1 {
		t.Fatalf("counts = %d/%d, want 2/1", added, removed)
	}
}

// Given an empty old side, When Diff runs, Then everything is added;
// given an empty new side, Then everything is removed.
func TestDiffEmptySides(t *testing.T) {
	// created file: everything added.
	ops := script(t, "", "x\ny\n")
	if len(ops) != 2 || ops[0].Kind != '+' || ops[1].Kind != '+' {
		t.Fatalf("created-file ops = %v", ops)
	}
	// deleted file: everything removed.
	ops = script(t, "x\ny\n", "")
	if len(ops) != 2 || ops[0].Kind != '-' || ops[1].Kind != '-' {
		t.Fatalf("deleted-file ops = %v", ops)
	}
}

// Given a single changed line surrounded by ten context lines on each
// side, When Unified renders with 3 context lines, Then the a/ b/ file
// headers appear, exactly one hunk header, the -old/+new change lines,
// and 3+3 context lines.
func TestUnifiedHunkHeadersAndContext(t *testing.T) {
	before := strings.Repeat("ctx\n", 10) + "old\n" + strings.Repeat("ctx\n", 10)
	after := strings.Repeat("ctx\n", 10) + "new\n" + strings.Repeat("ctx\n", 10)
	diff := Unified("dir/f.txt", []byte(before), []byte(after), 3)
	if !strings.Contains(diff, "--- a/dir/f.txt") || !strings.Contains(diff, "+++ b/dir/f.txt") {
		t.Fatalf("missing file headers: %q", diff)
	}
	// One hunk with 3+3 context lines around the single change.
	if got := strings.Count(diff, "@@"); got != 2 { // "@@" appears twice per header
		t.Fatalf("hunk headers = %d, want 1: %q", got/2, diff)
	}
	if !strings.Contains(diff, "-old") || !strings.Contains(diff, "+new") {
		t.Fatalf("missing change lines: %q", diff)
	}
	ctxLines := strings.Count(diff, " ctx")
	if ctxLines != 6 {
		t.Fatalf("context lines = %d, want 6: %q", ctxLines, diff)
	}
}

// Given two changes separated by twenty unchanged lines, When Unified
// renders, Then the distance splits them into two hunks.
func TestUnifiedSplitsDistantChanges(t *testing.T) {
	before := "a\n" + strings.Repeat("fill\n", 20) + "b\n"
	after := "A\n" + strings.Repeat("fill\n", 20) + "B\n"
	diff := Unified("f", []byte(before), []byte(after), 3)
	if n := strings.Count(diff, "@@ -"); n != 2 {
		t.Fatalf("hunks = %d, want 2: %q", n, diff)
	}
}

// Given two completely different 3000-line files exceeding maxDepth, When
// Diff runs, Then the replace-all fallback stays bounded and reports 3000
// added and 3000 removed.
func TestDiffLargeInputsFallback(t *testing.T) {
	// Two completely different 3000-line files exceed maxDepth: the
	// replace-all fallback keeps the result bounded and correct.
	a := make([]string, 3000)
	b := make([]string, 3000)
	for i := range a {
		a[i] = "x"
		b[i] = "y"
	}
	ops := Diff(a, b)
	added, removed := Counts(ops)
	if added != 3000 || removed != 3000 {
		t.Fatalf("fallback counts = %d/%d", added, removed)
	}
}
