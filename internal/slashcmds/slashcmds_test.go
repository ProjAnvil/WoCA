package slashcmds_test

import (
	"testing"

	"github.com/projanvil/woca/internal/slashcmds"
)

// Given the builtin slash command table (the web autocomplete's single
// source since the terminal consoles were removed), When the table is
// read, Then it is name-sorted, unique, and every entry carries a real
// description.
func TestBuiltinTableShape(t *testing.T) {
	cmds := slashcmds.Builtin()
	if len(cmds) == 0 {
		t.Fatal("builtin table is empty")
	}
	seen := map[string]bool{}
	for i, c := range cmds {
		if c.Name == "" || c.Description == "" {
			t.Fatalf("entry %d incomplete: %+v", i, c)
		}
		if seen[c.Name] {
			t.Fatalf("duplicate command %q", c.Name)
		}
		seen[c.Name] = true
		if i > 0 && cmds[i-1].Name > c.Name {
			t.Fatalf("table not sorted: %q before %q", cmds[i-1].Name, c.Name)
		}
	}
}
