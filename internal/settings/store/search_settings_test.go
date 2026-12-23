package store

import (
	"github.com/projanvil/woca/engine/settings"

	"strings"
	"testing"
)

// Given the search chain fully configured (providers, SearXNG and custom
// endpoints, allowed and denied domains) and saved, When Load runs, Then
// every field round-trips with the provider order preserved (it is the
// failover order).
func TestSearchSettingsRoundTrip(t *testing.T) {
	st := openTest(t)
	cfg := settings.Default()
	cfg.SearchProviders = []string{"searxng", "ddg-html"}
	cfg.SearchSearXNGEndpoint = "https://searx.internal.example.com"
	cfg.SearchCustomEndpoint = "https://search.internal/api"
	cfg.SearchAllowedDomains = []string{"go.dev"}
	cfg.SearchDeniedDomains = []string{"spam.example"}
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}

	got := st.Load()
	if len(got.SearchProviders) != 2 || got.SearchProviders[0] != "searxng" {
		t.Fatalf("SearchProviders = %v, want [searxng ddg-html] (order is the failover order)", got.SearchProviders)
	}
	if got.SearchSearXNGEndpoint != "https://searx.internal.example.com" {
		t.Errorf("SearchSearXNGEndpoint = %q", got.SearchSearXNGEndpoint)
	}
	if got.SearchCustomEndpoint != "https://search.internal/api" {
		t.Errorf("SearchCustomEndpoint = %q", got.SearchCustomEndpoint)
	}
	if len(got.SearchAllowedDomains) != 1 || got.SearchAllowedDomains[0] != "go.dev" {
		t.Errorf("SearchAllowedDomains = %v", got.SearchAllowedDomains)
	}
	if len(got.SearchDeniedDomains) != 1 || got.SearchDeniedDomains[0] != "spam.example" {
		t.Errorf("SearchDeniedDomains = %v", got.SearchDeniedDomains)
	}
}

// Given a saved search chain and a second Save with all search fields
// emptied, When Load runs afterwards, Then the cleared state persists —
// the Save loop skips empty values, so each removed field needs an
// explicit delete or it would come back on the next load.
func TestSearchSettingsClearingPersists(t *testing.T) {
	st := openTest(t)

	cfg := settings.Default()
	cfg.SearchProviders = []string{"searxng"}
	cfg.SearchSearXNGEndpoint = "https://searx.internal.example.com"
	cfg.SearchCustomEndpoint = "https://search.internal/api"
	cfg.SearchAllowedDomains = []string{"go.dev"}
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}

	cfg.SearchProviders = nil
	cfg.SearchSearXNGEndpoint = ""
	cfg.SearchCustomEndpoint = ""
	cfg.SearchAllowedDomains = nil
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}

	got := st.Load()
	if len(got.SearchProviders) != 0 {
		t.Errorf("SearchProviders = %v, want empty", got.SearchProviders)
	}
	if got.SearchSearXNGEndpoint != "" {
		t.Errorf("SearchSearXNGEndpoint = %q, want empty (not persisted)", got.SearchSearXNGEndpoint)
	}
	if got.SearchCustomEndpoint != "" {
		t.Errorf("SearchCustomEndpoint = %q, want empty (not persisted)", got.SearchCustomEndpoint)
	}
	if len(got.SearchAllowedDomains) != 0 {
		t.Errorf("SearchAllowedDomains = %v, want empty", got.SearchAllowedDomains)
	}
}

// Given a JSON provider list applied to settings, When settings.Apply
// parses it, Then both providers land in order (searxng, ddg-html).
func TestApplySearchProviders(t *testing.T) {
	var cfg settings.Settings
	if err := settings.Apply(&cfg, settings.KeySearchProviders, `["searxng","ddg-html"]`); err != nil {
		t.Fatal(err)
	}
	if len(cfg.SearchProviders) != 2 || cfg.SearchProviders[1] != "ddg-html" {
		t.Fatalf("SearchProviders = %v", cfg.SearchProviders)
	}
}

// Given an unknown provider id in the JSON list, When settings.Apply
// runs, Then it errors naming the bad id — a typo must not silently
// disable the whole chain (same rule the plugin API applies).
func TestApplySearchProvidersRejectsUnknown(t *testing.T) {
	var cfg settings.Settings
	err := settings.Apply(&cfg, settings.KeySearchProviders, `["brave"]`)
	if err == nil {
		t.Fatal("unknown provider accepted")
	}
	if !strings.Contains(err.Error(), "unknown web-search provider") {
		t.Errorf("error = %q, want it to name the bad id", err)
	}
}

// Given a JSON list repeating a provider, When settings.Apply runs, Then
// duplicates are rejected.
func TestApplySearchProvidersRejectsDuplicates(t *testing.T) {
	var cfg settings.Settings
	if err := settings.Apply(&cfg, settings.KeySearchProviders, `["ddg-html","ddg-html"]`); err == nil {
		t.Fatal("duplicate provider accepted")
	}
}

// Given https/http URLs and empty (clearing) as endpoint values, When
// settings.Apply runs, Then they are accepted; when the scheme is not
// http(s), the scheme is missing, or the URL is bare "https://", Then
// each is rejected.
func TestApplySearchEndpointValidation(t *testing.T) {
	cases := []struct {
		value string
		ok    bool
	}{
		{"https://searx.example.com", true},
		{"http://searx.internal:8080", true},
		{"", true}, // clearing
		{"ftp://searx.example.com", false},
		{"searx.example.com", false},
		{"https://", false},
	}
	for _, c := range cases {
		var cfg settings.Settings
		err := settings.Apply(&cfg, settings.KeySearchSearXNGEndpoint, c.value)
		if c.ok && err != nil {
			t.Errorf("settings.Apply(%q) = %v, want nil", c.value, err)
		}
		if !c.ok && err == nil {
			t.Errorf("settings.Apply(%q) = nil, want error", c.value)
		}
	}
}

// Given the search-custom-key setting, When settings.Apply tries to set
// it, Then it is rejected (it is a secret) and settings.SecretFor
// resolves it to the secret store.
func TestApplySearchCustomKeyIsSecret(t *testing.T) {
	var cfg settings.Settings
	if err := settings.Apply(&cfg, settings.KeySearchCustomKey, "sk-test"); err == nil {
		t.Fatal("the custom search key must be rejected by settings.Apply (it is a secret)")
	}
	if _, ok := settings.SecretFor(settings.KeySearchCustomKey); !ok {
		t.Error("SecretFor(search-custom-key) should resolve")
	}
}

// Given the custom-search-key secret set in the store, When GetSecret and
// HasSecret run, Then the plaintext round-trips and the secret is
// reported present.
func TestSearchCustomKeyRoundTrip(t *testing.T) {
	st := openTest(t)
	if err := st.SetSecret(settings.SecretSearchCustomKey, "sk-live"); err != nil {
		t.Fatal(err)
	}
	if got := st.GetSecret(settings.SecretSearchCustomKey); got != "sk-live" {
		t.Fatalf("GetSecret = %q, want sk-live", got)
	}
	if !st.HasSecret(settings.SecretSearchCustomKey) {
		t.Error("HasSecret should be true")
	}
}

// Given search settings with a provider chain and endpoint, When
// Normalize runs, Then the search fields survive — otherwise a
// settings.settings edit elsewhere would silently reset the chain.
func TestSearchSettingsSurviveNormalize(t *testing.T) {
	cfg := settings.Default()
	cfg.SearchProviders = []string{"tavily"}
	cfg.SearchSearXNGEndpoint = "https://searx.example.com"
	out, err := cfg.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if len(out.SearchProviders) != 1 || out.SearchProviders[0] != "tavily" {
		t.Errorf("SearchProviders after Normalize = %v", out.SearchProviders)
	}
	if out.SearchSearXNGEndpoint != "https://searx.example.com" {
		t.Errorf("SearchSearXNGEndpoint after Normalize = %q", out.SearchSearXNGEndpoint)
	}
}

// Given a Settings with every search field populated, When KeyValue reads
// each search key (the CLI/TUI path), Then no value is empty.
func TestKeyValueSearchKeys(t *testing.T) {
	cfg := settings.Settings{
		SearchProviders:       []string{"ddg-html"},
		SearchSearXNGEndpoint: "https://searx.example",
		SearchCustomEndpoint:  "https://api.example",
		SearchAllowedDomains:  []string{"go.dev"},
		SearchDeniedDomains:   []string{"spam.example"},
	}
	for _, k := range []string{
		settings.KeySearchProviders, settings.KeySearchSearXNGEndpoint,
		settings.KeySearchCustomEndpoint, settings.KeySearchAllowedDomains, settings.KeySearchDeniedDomains,
	} {
		if v := settings.KeyValue(cfg, k); v == "" {
			t.Errorf("KeyValue(%s) is empty", k)
		}
	}
}

// Given every search key, When KeyHelp runs, Then each returns a real
// help string (not empty or "unknown key"), satisfying the
// KeyNames/KeyHelp consistency rule.
func TestSearchKeysHaveHelp(t *testing.T) {
	for _, k := range []string{
		settings.KeySearchProviders, settings.KeySearchSearXNGEndpoint,
		settings.KeySearchCustomEndpoint, settings.KeySearchCustomKey,
		settings.KeySearchAllowedDomains, settings.KeySearchDeniedDomains,
	} {
		if h := settings.KeyHelp(k); h == "" || h == "unknown key" {
			t.Errorf("KeyHelp(%s) = %q", k, h)
		}
	}
}

// Given settings.KeyNames, When the search keys are looked up in it, Then
// every one (including the secret key) is listed.
func TestSearchKeysAreListed(t *testing.T) {
	listed := map[string]bool{}
	for _, k := range settings.KeyNames() {
		listed[k] = true
	}
	for _, k := range []string{
		settings.KeySearchProviders, settings.KeySearchSearXNGEndpoint,
		settings.KeySearchCustomEndpoint, settings.KeySearchCustomKey,
		settings.KeySearchAllowedDomains, settings.KeySearchDeniedDomains,
	} {
		if !listed[k] {
			t.Errorf("%s missing from settings.KeyNames()", k)
		}
	}
}

// Given the provider id vocabulary (websearch derives its ids from these
// constants, so an accidental edit silently changes what counts as a
// valid SearchProviders entry), When KnownSearchProviderIDs runs, Then
// the list is exactly ddg-html, ddg-lite, searxng, tavily, generic.
func TestKnownSearchProviderIDsPinned(t *testing.T) {
	want := []string{"ddg-html", "ddg-lite", "searxng", "tavily", "generic"}
	got := settings.KnownSearchProviderIDs()
	if len(got) != len(want) {
		t.Fatalf("KnownSearchProviderIDs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("KnownSearchProviderIDs[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}
