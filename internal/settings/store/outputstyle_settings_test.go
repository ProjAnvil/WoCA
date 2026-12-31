package store

import (
	"testing"

	"github.com/projanvil/woca/engine/settings"
)

// output_style persistence: the row is written (or deleted) explicitly on
// every Save — "" IS a value (the default style), so an empty save must
// clear the row rather than skip it, or a stored style would survive a web
// patch that selects default. load.go's applyPairs branch reads the row
// back verbatim, and Normalize deliberately leaves unknown legacy values
// loadable (reads are tolerant; settings.Apply fails closed on writes).

// Given style values saved to the store, When they load back, Then a named
// style survives Save/Load, saving "" (the default style) deletes the row
// so the previously stored style does not survive, and a legacy unknown
// value stays loadable.
func TestOutputStyleSaveRoundTrip(t *testing.T) {
	st := openTest(t)
	if err := st.Save(settings.Settings{OutputStyle: "concise"}); err != nil {
		t.Fatal(err)
	}
	if got := st.Load().OutputStyle; got != "concise" {
		t.Fatalf("output_style = %q, want concise", got)
	}

	// Selecting default ("") through the settings API must clear the row.
	if err := st.Save(settings.Settings{OutputStyle: ""}); err != nil {
		t.Fatal(err)
	}
	if got := st.Load().OutputStyle; got != "" {
		t.Fatalf("output_style after clear = %q, want \"\"", got)
	}

	// A legacy unknown value (a style a newer woca removed) stays loadable.
	if err := st.put("settings", "key", "output_style", "retro"); err != nil {
		t.Fatal(err)
	}
	if got := st.Load().OutputStyle; got != "retro" {
		t.Fatalf("output_style legacy = %q, want retro", got)
	}
}
