package store

import (
	"github.com/projanvil/woca/engine/settings"

	"slices"
	"strings"
	"testing"
)

// Given disabled-plugins — the name-list setting (the builtin-skills
// pattern) recording which installed plugins plugins.LoadFiltered skips at
// load, where empty (or absent) means all enabled — When it defaults,
// applies, saves, and loads, Then the default is nil, settings.Apply
// parses JSON name lists and rejects anything else, Save/Load round-trips
// with KeyValue re-formatting the JSON array, an explicitly cleared list
// persists (name lists save as at least "[]"), and the key is registered
// at every required site (spelling, KeyNames, KeyHelp, Describe).
func TestDisabledPluginsSetting(t *testing.T) {
	st := openTest(t)

	// settings.Default: nothing disabled.
	if got := st.Load().DisabledPlugins; got != nil {
		t.Fatalf("default DisabledPlugins = %v; want nil", got)
	}

	// settings.Apply parses a JSON name list and rejects anything else.
	cfg := st.Load()
	if err := settings.Apply(&cfg, settings.KeyDisabledPlugins, `["toolkit","acme"]`); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.DisabledPlugins, []string{"toolkit", "acme"}) {
		t.Fatalf("Apply = %v", cfg.DisabledPlugins)
	}
	if err := settings.Apply(&cfg, settings.KeyDisabledPlugins, "toolkit"); err == nil {
		t.Fatal("Apply should reject a non-JSON-array value")
	}

	// Save/Load round-trips; settings.KeyValue re-formats as a JSON array.
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if got := st.Load().DisabledPlugins; !slices.Equal(got, []string{"toolkit", "acme"}) {
		t.Fatalf("round trip = %v", got)
	}
	if v := settings.KeyValue(cfg, settings.KeyDisabledPlugins); v != `["toolkit","acme"]` {
		t.Fatalf("KeyValue = %q", v)
	}

	// Clearing the list persists (name lists save as at least "[]").
	if err := settings.Apply(&cfg, settings.KeyDisabledPlugins, `[]`); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if got := st.Load().DisabledPlugins; len(got) != 0 {
		t.Fatalf("cleared list = %v; want empty", got)
	}

	// Registered at every site a name-list key must be.
	if settings.KeyDisabledPlugins != "disabled-plugins" {
		t.Fatalf("key spelling = %q", settings.KeyDisabledPlugins)
	}
	if !slices.Contains(settings.KeyNames(), settings.KeyDisabledPlugins) {
		t.Fatal("KeyNames missing disabled-plugins")
	}
	if h := settings.KeyHelp(settings.KeyDisabledPlugins); h == "" || h == "unknown key" {
		t.Fatalf("KeyHelp = %q", h)
	}
	if !strings.Contains(settings.Describe(cfg, func(string) bool { return false }, "db"), "disabled-plugins:") {
		t.Fatal("Describe missing disabled-plugins")
	}
}
