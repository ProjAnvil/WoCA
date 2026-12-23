// External test package: it may import console (which transitively imports
// the server, which imports slashcmds) without an import cycle.
package slashcmds_test

import (
	"testing"

	"github.com/projanvil/woca/internal/console"
	"github.com/projanvil/woca/internal/slashcmds"
)

// Given the TUI console's command table and slashcmds' builtin table (the
// console and the web autocomplete both delegate to this package), When
// the two lists are compared, Then they match entry for entry in name and
// description.
func TestConsoleParity(t *testing.T) {
	consoleCmds := console.Commands()
	builtin := slashcmds.Builtin()
	if len(consoleCmds) != len(builtin) {
		t.Fatalf("console has %d commands, slashcmds has %d", len(consoleCmds), len(builtin))
	}
	for i := range builtin {
		if consoleCmds[i].Name != builtin[i].Name || consoleCmds[i].Description != builtin[i].Description {
			t.Fatalf("command %d mismatch: console %+v vs slashcmds %+v", i, consoleCmds[i], builtin[i])
		}
	}
}

// Given the builtin command table, When it is walked, Then names are
// unique, sorted alphabetically, and every command carries a non-empty
// description.
func TestSortedAndUnique(t *testing.T) {
	seen := map[string]bool{}
	last := ""
	for _, c := range slashcmds.Builtin() {
		if seen[c.Name] {
			t.Fatalf("duplicate command %q", c.Name)
		}
		seen[c.Name] = true
		if last != "" && c.Name < last {
			t.Fatalf("commands not sorted: %q before %q", last, c.Name)
		}
		last = c.Name
		if c.Description == "" {
			t.Fatalf("command %q has empty description", c.Name)
		}
	}
}
