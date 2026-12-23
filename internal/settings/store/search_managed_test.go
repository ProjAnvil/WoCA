package store

import (
	"github.com/projanvil/woca/engine/settings"

	"errors"
	"path/filepath"
	"testing"
)

// Given a user-chosen provider chain and a managed overlay delivering its
// own chain and endpoint, When Load runs, Then the managed chain wins; a
// Save with a different set or endpoint is rejected with
// ErrManagedLocked (a non-empty list pins the exact allowed set — a bool
// could not, because false is indistinguishable from "not managed"),
// while re-saving the managed value itself is fine.
func TestManagedPinsSearchChain(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// The user picked their own chain first.
	if err := st.Save(settings.Settings{SearchProviders: []string{"tavily"}}); err != nil {
		t.Fatal(err)
	}

	st.SetManaged(settings.Settings{
		SearchProviders:       []string{"searxng", "ddg-html"},
		SearchSearXNGEndpoint: "https://searx.internal.example.com",
	})

	got := st.Load()
	if len(got.SearchProviders) != 2 || got.SearchProviders[0] != "searxng" {
		t.Fatalf("SearchProviders = %v, want [searxng ddg-html]", got.SearchProviders)
	}
	if got.SearchSearXNGEndpoint != "https://searx.internal.example.com" {
		t.Fatalf("SearchSearXNGEndpoint = %q", got.SearchSearXNGEndpoint)
	}

	// Locked: a different set is rejected.
	if err := st.Save(settings.Settings{SearchProviders: []string{"tavily"}}); !errors.Is(err, settings.ErrManagedLocked) {
		t.Fatalf("changing a managed provider list should be locked, got %v", err)
	}
	if err := st.Save(settings.Settings{SearchSearXNGEndpoint: "https://other.example"}); !errors.Is(err, settings.ErrManagedLocked) {
		t.Fatalf("changing a managed endpoint should be locked, got %v", err)
	}

	// Re-saving the managed value is fine (it is what the UI sends back).
	if err := st.Save(settings.Settings{SearchProviders: got.SearchProviders}); err != nil {
		t.Fatalf("re-saving the managed value: %v", err)
	}
}

// Given a managed overlay setting providers and denied domains only, When
// ManagedFields is read (the frontend greys out exactly these), Then it
// lists exactly the keys the organization owns and not the untouched
// search keys.
func TestManagedSearchFieldsReportLocked(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	st.SetManaged(settings.Settings{
		SearchProviders:     []string{"searxng"},
		SearchDeniedDomains: []string{"spam.example"},
	})

	locked := map[string]bool{}
	for _, k := range st.ManagedFields() {
		locked[k] = true
	}
	for _, want := range []string{settings.KeySearchProviders, settings.KeySearchDeniedDomains} {
		if !locked[want] {
			t.Errorf("%s missing from ManagedFields: %v", want, st.ManagedFields())
		}
	}
	for _, unwanted := range []string{settings.KeySearchSearXNGEndpoint, settings.KeySearchCustomEndpoint, settings.KeySearchAllowedDomains} {
		if locked[unwanted] {
			t.Errorf("%s should not be locked (not in the overlay)", unwanted)
		}
	}
}

// Given a managed allow-list, When Load runs, Then the pinned list wins
// and a Save with a different list is rejected with ErrManagedLocked — an
// empty list cannot be delivered, so an unrestricted allow-list is not
// expressible; the test documents that constraint rather than papering
// over it.
func TestManagedSearchDomainLists(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	st.SetManaged(settings.Settings{SearchAllowedDomains: []string{"go.dev"}})
	got := st.Load()
	if len(got.SearchAllowedDomains) != 1 || got.SearchAllowedDomains[0] != "go.dev" {
		t.Fatalf("SearchAllowedDomains = %v", got.SearchAllowedDomains)
	}
	if err := st.Save(settings.Settings{SearchAllowedDomains: []string{"evil.example"}}); !errors.Is(err, settings.ErrManagedLocked) {
		t.Fatalf("changing a managed allow-list should be locked, got %v", err)
	}
}
