package store

import (
	"github.com/projanvil/woca/engine/settings"

	"slices"
	"strings"
	"testing"
)

// subagents.max-concurrent caps the concurrently active foreground subagent
// children per session (graph-native HITL D12): int in [1,64], default 8
// when unset, delivered to EE bridges through the managed overlay (the
// config-pack key "subagents.max-concurrent").

// Given subagents.max-concurrent unset, When Default and Normalize run,
// Then the default 8 is filled in (including repairing a stored zero).
func TestSubagentsMaxConcurrentDefaults(t *testing.T) {
	if settings.DefaultSubagentsMaxConcurrent != 8 {
		t.Fatalf("DefaultSubagentsMaxConcurrent = %d, want 8", settings.DefaultSubagentsMaxConcurrent)
	}
	got := settings.Default()
	if got.SubagentsMaxConcurrent != 8 {
		t.Fatalf("default = %d, want 8", got.SubagentsMaxConcurrent)
	}
	// Normalize fills the default when unset and repairs a stored zero.
	norm, err := settings.Settings{}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if norm.SubagentsMaxConcurrent != settings.DefaultSubagentsMaxConcurrent {
		t.Fatalf("zero normalizes to %d, want default %d", norm.SubagentsMaxConcurrent, settings.DefaultSubagentsMaxConcurrent)
	}
}

// Given the subagents.max-concurrent key, When registration sites are
// checked, Then the spelling matches, KeyNames lists it, KeyHelp returns
// a real string, and Describe renders the default cap line.
func TestSubagentsMaxConcurrentRegistered(t *testing.T) {
	if settings.KeySubagentsMaxConcurrent != "subagents.max-concurrent" {
		t.Fatalf("key spelling = %q", settings.KeySubagentsMaxConcurrent)
	}
	if !slices.Contains(settings.KeyNames(), settings.KeySubagentsMaxConcurrent) {
		t.Fatal("KeyNames missing subagents.max-concurrent")
	}
	if h := settings.KeyHelp(settings.KeySubagentsMaxConcurrent); h == "" || h == "unknown key" {
		t.Fatalf("KeyHelp = %q", h)
	}
	out := settings.Describe(settings.Default(), func(string) bool { return false }, "db")
	if !strings.Contains(out, "subagents.max-concurrent: 8") {
		t.Fatalf("Describe missing the cap line:\n%s", out)
	}
}

// Given the subagents.max-concurrent key, When settings.Apply parses
// values, Then 3 is accepted and applied while 0, -1, "abc", 65, and the
// empty string are rejected; KeyValue renders the stored value.
func TestApplySubagentsMaxConcurrent(t *testing.T) {
	cfg := settings.Default()
	if err := settings.Apply(&cfg, settings.KeySubagentsMaxConcurrent, "3"); err != nil {
		t.Fatal(err)
	}
	if cfg.SubagentsMaxConcurrent != 3 {
		t.Fatalf("Apply = %d, want 3", cfg.SubagentsMaxConcurrent)
	}
	for _, bad := range []string{"0", "-1", "abc", "65", ""} {
		if err := settings.Apply(&cfg, settings.KeySubagentsMaxConcurrent, bad); err == nil {
			t.Fatalf("Apply(%q) should reject", bad)
		}
	}
	if v := settings.KeyValue(cfg, settings.KeySubagentsMaxConcurrent); v != "3" {
		t.Fatalf("KeyValue = %q", v)
	}
}

// Given a cap of 3 saved to the store, When Load runs, Then 3 round-trips;
// when the row is cleared, Then the absent value loads as the default.
func TestSubagentsMaxConcurrentRoundTrip(t *testing.T) {
	st := openTest(t)
	cfg := st.Load()
	if err := settings.Apply(&cfg, settings.KeySubagentsMaxConcurrent, "3"); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if got := st.Load().SubagentsMaxConcurrent; got != 3 {
		t.Fatalf("round trip = %d, want 3", got)
	}
	// A cleared (absent) row falls back to the default.
	if err := st.Clear("subagents_max_concurrent"); err != nil {
		t.Fatal(err)
	}
	if got := st.Load().SubagentsMaxConcurrent; got != settings.DefaultSubagentsMaxConcurrent {
		t.Fatalf("absent row loads as %d, want default %d", got, settings.DefaultSubagentsMaxConcurrent)
	}
}

// Given a managed overlay pinning the cap to 2, When Load runs, Then the
// managed value wins and ManagedFields includes the key; when Save
// conflicts, Then it is rejected, while re-saving the managed value
// itself passes.
func TestSubagentsMaxConcurrentManagedOverlay(t *testing.T) {
	st := openTest(t)
	st.SetManaged(settings.Settings{SubagentsMaxConcurrent: 2})
	if got := st.Load().SubagentsMaxConcurrent; got != 2 {
		t.Fatalf("overlay load = %d, want 2", got)
	}
	if fields := st.ManagedFields(); !slices.Contains(fields, settings.KeySubagentsMaxConcurrent) {
		t.Fatalf("managed fields missing the cap: %v", fields)
	}
	// A conflicting write is locked; the managed value itself passes.
	if err := st.Save(settings.Settings{SubagentsMaxConcurrent: 5}); err == nil {
		t.Fatal("conflicting cap write accepted")
	}
	if err := st.Save(settings.Settings{SubagentsMaxConcurrent: 2}); err != nil {
		t.Fatalf("same-value write rejected: %v", err)
	}
}
