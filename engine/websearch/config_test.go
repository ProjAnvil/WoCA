package websearch

import (
	"strings"
	"testing"
)

func ids(providers []Provider) []string {
	out := make([]string, 0, len(providers))
	for _, p := range providers {
		out = append(out, p.ID())
	}
	return out
}

// Given a zero Config, When Build runs, Then the chain is exactly the
// two DuckDuckGo backends — zero-config works without silently adding a
// third party the user did not opt into.
func TestDefaultChainIsDuckDuckGoOnly(t *testing.T) {
	// Zero-config must work, and must not silently add a third party the user
	// did not opt into.
	got := ids(Config{}.Build())
	want := []string{ddgHTMLID, ddgLiteID}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("default chain = %v, want %v", got, want)
	}
}

// Given an Order listing every provider with endpoints configured,
// When Build runs, Then the chain follows the listed order exactly —
// listing an id is both enable and position (one control).
func TestConfiguredBackendsJoinTheChain(t *testing.T) {
	c := Config{
		Order:   []string{ddgHTMLID, ddgLiteID, searxngID, tavilyID, genericID},
		SearXNG: "https://searx.example.com",
		Custom:  "https://search.example/api",
	}
	got := ids(c.Build())
	want := []string{ddgHTMLID, ddgLiteID, searxngID, tavilyID, genericID}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("chain = %v, want %v", got, want)
	}
}

// Given an Order putting searxng ahead of ddg-html, When Build runs,
// Then the chain comes back in that explicit order, not a built-in one.
func TestExplicitOrderIsRespected(t *testing.T) {
	c := Config{
		Order:   []string{"searxng", "ddg-html"},
		SearXNG: "https://searx.example.com",
	}
	got := ids(c.Build())
	want := []string{searxngID, ddgHTMLID}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("chain = %v, want %v", got, want)
	}
}

// Given no Order entries for tavily/searxng/custom, When Build runs,
// Then none of them appear in the chain — Tavily is keyless but still a
// third party, so enabling it is a decision, not a default.
func TestOptInProvidersStayOutUnlessListed(t *testing.T) {
	got := ids(Config{SearXNG: "", Custom: ""}.Build())
	for _, id := range got {
		if id == tavilyID || id == searxngID || id == genericID {
			t.Fatalf("chain %v contains a provider that was not enabled", got)
		}
	}
}

// Given an Order listing searxng and custom without their endpoints,
// When Build runs, Then both are dropped rather than producing providers
// that cannot work, leaving ddg-html.
func TestListedButUnconfiguredIsDropped(t *testing.T) {
	c := Config{Order: []string{searxngID, genericID, ddgHTMLID}}
	got := ids(c.Build())
	want := []string{ddgHTMLID}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("chain = %v, want %v", got, want)
	}
}

// Given an Order containing an unknown id and one containing only known
// ids, When Validate runs, Then the unknown id errors by name and the
// known set passes.
func TestValidateRejectsUnknownProvider(t *testing.T) {
	c := Config{Order: []string{"ddg-html", "brave"}}
	if err := c.Validate(); err == nil {
		t.Fatal("Validate(unknown) = nil, want error")
	} else if !strings.Contains(err.Error(), "brave") {
		t.Fatalf("Validate error = %v, want it to name the offending id", err)
	}
	if err := (Config{Order: []string{"searxng", tavilyID, genericID}}).Validate(); err != nil {
		t.Fatalf("Validate(known) = %v, want nil", err)
	}
}

// Given the settings layer validates against KnownProviderIDs, When the
// list is inspected, Then it includes the custom (generic) id so a
// user's own endpoint is not rejected.
func TestKnownProviderIDsIncludeCustom(t *testing.T) {
	// The settings layer validates against this list, so the custom extension
	// point has to be in it or a user's own endpoint would be rejected.
	var found bool
	for _, id := range KnownProviderIDs() {
		if id == genericID {
			found = true
		}
	}
	if !found {
		t.Fatalf("KnownProviderIDs = %v, want it to include %q", KnownProviderIDs(), genericID)
	}
}

// Given a Config with allowed and denied domains, When RouterOptions
// converts it, Then both domain lists carry through unchanged.
func TestRouterOptionsCarriesFiltersThrough(t *testing.T) {
	opts := Config{
		AllowedDomains: []string{"go.dev"},
		DeniedDomains:  []string{"spam.example"},
	}.RouterOptions()
	if len(opts.AllowedDomains) != 1 || opts.AllowedDomains[0] != "go.dev" {
		t.Errorf("AllowedDomains = %v", opts.AllowedDomains)
	}
	if len(opts.DeniedDomains) != 1 || opts.DeniedDomains[0] != "spam.example" {
		t.Errorf("DeniedDomains = %v", opts.DeniedDomains)
	}
}

// No ambient state. Given WOCA_SEARCH_* environment variables set, When
// a zero Config builds, Then the chain stays the DuckDuckGo default —
// the settings layer is the only source of truth, env must not leak in.
func TestNoEnvironmentVariables(t *testing.T) {
	t.Setenv("WOCA_SEARCH_PROVIDERS", "searxng")
	t.Setenv("WOCA_SEARCH_SEARXNG", "https://from-env.example")
	t.Setenv("WOCA_SEARCH_TAVILY", "1")
	t.Setenv("WOCA_SEARCH_ALLOWED_DOMAINS", "env.example")
	t.Setenv("WOCA_SEARCH_DENIED_DOMAINS", "env.example")

	got := ids(Config{}.Build())
	want := []string{ddgHTMLID, ddgLiteID}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("env leaked into the chain: got %v, want %v", got, want)
	}
}
