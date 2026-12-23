package assembly

import (
	"github.com/projanvil/woca/engine/websearch"
	"path/filepath"
	"testing"

	"github.com/projanvil/woca/engine/settings"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
)

// openSettingsStore backs the round-trip test with a temp sqlite database and
// the crypto key under a temp HOME (mirrors internal/settings' own test
// helper; this package needs it because ConfigFromSettings consumes a
// settingsstore.Store snapshot).
func openSettingsStore(t *testing.T) *settingsstore.Store {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	st, err := settingsstore.Open("sqlite:" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// Given a settings snapshot with providers, endpoints, allowed/denied
// domains, and a custom API key, ConfigFromSettings maps every field into
// the search config.
func TestConfigFromSettingsMapsSettings(t *testing.T) {
	s := settings.Settings{
		SearchProviders:       []string{"searxng", "ddg-html"},
		SearchSearXNGEndpoint: "https://searx.example.com",
		SearchCustomEndpoint:  "https://search.example/api",
		SearchAllowedDomains:  []string{"go.dev"},
		SearchDeniedDomains:   []string{"spam.example"},
	}
	cfg := websearch.ConfigFromSettings(s, "sk-live")

	if len(cfg.Order) != 2 || cfg.Order[0] != "searxng" {
		t.Errorf("Order = %v", cfg.Order)
	}
	if cfg.SearXNG != "https://searx.example.com" {
		t.Errorf("SearXNG = %q", cfg.SearXNG)
	}
	if cfg.Custom != "https://search.example/api" {
		t.Errorf("Custom = %q", cfg.Custom)
	}
	if cfg.CustomKey != "sk-live" {
		t.Errorf("CustomKey = %q", cfg.CustomKey)
	}
	if len(cfg.AllowedDomains) != 1 || cfg.AllowedDomains[0] != "go.dev" {
		t.Errorf("AllowedDomains = %v", cfg.AllowedDomains)
	}
	if len(cfg.DeniedDomains) != 1 || cfg.DeniedDomains[0] != "spam.example" {
		t.Errorf("DeniedDomains = %v", cfg.DeniedDomains)
	}
}

// Given no settings rows at all, ConfigFromSettings still produces a
// working default chain (the two DuckDuckGo endpoints).
func TestConfigFromSettingsEmptyGivesDefaultChain(t *testing.T) {
	// No settings rows at all must still produce a working default chain.
	cfg := websearch.ConfigFromSettings(settings.Settings{}, "")
	ids := make([]string, 0, len(cfg.Order))
	for _, p := range cfg.Build() {
		ids = append(ids, p.ID())
	}
	if len(ids) != 2 {
		t.Fatalf("default chain = %v, want the two DuckDuckGo endpoints", ids)
	}
}

// Given empty --search-api endpoint and key overrides,
// WithSearchAPIOverride leaves the configured order untouched.
func TestWithSearchAPIOverrideNoopWhenUnset(t *testing.T) {
	cfg := websearch.ConfigFromSettings(settings.Settings{SearchProviders: []string{"ddg-html"}}, "")
	out := websearch.WithSearchAPIOverride(cfg, "", "")
	if len(out.Order) != 1 || out.Order[0] != "ddg-html" {
		t.Fatalf("Order = %v, want it untouched", out.Order)
	}
}

// Given an explicit provider order that omits "custom", the --search-api
// override appends the custom provider (with endpoint and key) — otherwise
// the flag would be silently ignored.
func TestWithSearchAPIOverrideAppendsCustom(t *testing.T) {
	cfg := websearch.ConfigFromSettings(settings.Settings{
		SearchProviders:       []string{"searxng"},
		SearchSearXNGEndpoint: "https://searx.example.com",
	}, "")
	out := websearch.WithSearchAPIOverride(cfg, "https://api.example/s", "sk")

	if out.Custom != "https://api.example/s" || out.CustomKey != "sk" {
		t.Fatalf("Custom = %q / CustomKey = %q", out.Custom, out.CustomKey)
	}
	if len(out.Order) != 2 || out.Order[1] != websearch.ProviderCustom {
		t.Fatalf("Order = %v, want custom appended", out.Order)
	}
}

// Given a config whose order already lists custom, the --search-api
// override leaves it listed exactly once.
func TestWithSearchAPIOverrideIdempotent(t *testing.T) {
	cfg := websearch.ConfigFromSettings(settings.Settings{SearchProviders: []string{websearch.ProviderCustom}}, "")
	out := websearch.WithSearchAPIOverride(cfg, "https://api.example/s", "")
	if len(out.Order) != 1 {
		t.Fatalf("Order = %v, want custom listed once", out.Order)
	}
}

// Given the F6 inversion, the id strings settings validates on write and
// the ids websearch's providers report are the same set (both derive from
// the settings vocabulary — this pins the vocabulary against drift).
func TestSearchConfigVocabularyMatchesSettings(t *testing.T) {
	want := settings.KnownSearchProviderIDs()
	got := websearch.KnownProviderIDs()
	if len(got) != len(want) {
		t.Fatalf("websearch.KnownProviderIDs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("websearch.KnownProviderIDs[%d] = %q, want %q (vocabulary drift)", i, got[i], want[i])
		}
	}
}

// Given a provider selection saved through the settings store, the loaded
// config builds a chain containing only that provider and validates — what
// the settings page writes is what the search chain uses.
func TestSearchConfigRoundTripsThroughSettings(t *testing.T) {
	st := openSettingsStore(t)
	cfg := settings.Default()
	cfg.SearchProviders = []string{"tavily"}
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}

	got := websearch.ConfigFromSettings(st.Load(), "")
	if len(got.Order) != 1 || got.Order[0] != "tavily" {
		t.Fatalf("Order = %v, want [tavily]", got.Order)
	}
	built := got.Build()
	if len(built) != 1 || built[0].ID() != "tavily" {
		t.Fatalf("chain = %v, want only tavily", built)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("Validate = %v", err)
	}
}
