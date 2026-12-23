package websearch

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeProvider answers a scripted way so router behaviour can be tested without
// a network. It lives in the test file because nothing in production uses it.
type fakeProvider struct {
	id      string
	avail   bool
	results []Result
	err     error
	calls   int
	lastQ   string
	lastLim int
}

func (f *fakeProvider) ID() string      { return f.id }
func (f *fakeProvider) Name() string    { return f.id }
func (f *fakeProvider) Available() bool { return f.avail }

func (f *fakeProvider) Search(_ context.Context, query string, limit int) ([]Result, error) {
	f.calls++
	f.lastQ = query
	f.lastLim = limit
	return f.results, f.err
}

func newFake(id string, results []Result, err error) *fakeProvider {
	return &fakeProvider{id: id, avail: true, results: results, err: err}
}

// fixedClock returns a settable clock and the function to advance it, so
// cooldown expiry is testable without sleeping.
func fixedClock() (func() time.Time, func(time.Duration)) {
	now := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	return func() time.Time { return now }, func(d time.Duration) { now = now.Add(d) }
}

// Given a router built with no providers, When Search runs, Then it
// returns ErrNoBackend.
func TestRouterNoBackend(t *testing.T) {
	r := NewRouter(RouterOptions{})
	if _, err := r.Search(t.Context(), "go", 0); !errors.Is(err, ErrNoBackend) {
		t.Fatalf("empty router = %v, want ErrNoBackend", err)
	}
}

// Given a chain mixing an unavailable and an available provider, When
// Search runs, Then only the available one is dialled and the chain it
// reports contains just that provider.
func TestRouterDropsUnavailableProviders(t *testing.T) {
	unavailable := &fakeProvider{id: "off", avail: false}
	ok := newFake("on", []Result{{Title: "T"}}, nil)
	r := NewRouter(RouterOptions{Providers: []Provider{unavailable, ok}, MinInterval: time.Millisecond})

	got, err := r.Search(t.Context(), "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || unavailable.calls != 0 {
		t.Fatalf("unavailable provider was used (calls=%d), results=%d", unavailable.calls, len(got))
	}
	if len(r.Providers()) != 1 {
		t.Fatalf("chain has %d providers, want 1", len(r.Providers()))
	}
}

// Given two available providers, When Search runs, Then the first
// answers, the second is never called, and query and limit forward
// unchanged.
func TestRouterUsesFirstAvailable(t *testing.T) {
	first := newFake("first", []Result{{Title: "A"}}, nil)
	second := newFake("second", []Result{{Title: "B"}}, nil)
	r := NewRouter(RouterOptions{Providers: []Provider{first, second}, MinInterval: time.Millisecond})

	got, err := r.Search(t.Context(), "go", 7)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Title != "A" || second.calls != 0 {
		t.Fatalf("got %+v, second calls %d", got, second.calls)
	}
	if first.lastQ != "go" || first.lastLim != 7 {
		t.Errorf("query/limit not forwarded: %q / %d", first.lastQ, first.lastLim)
	}
}

// Core degradation case. Given a first provider answering with a rate
// limit, When Search runs, Then the router fails over: the second
// provider's results come back and each provider was tried exactly once.
func TestRouterFailsOverOnRateLimit(t *testing.T) {
	first := newFake("first", nil, &RateLimitError{Provider: "first"})
	second := newFake("second", []Result{{Title: "B"}}, nil)
	r := NewRouter(RouterOptions{Providers: []Provider{first, second}, MinInterval: time.Millisecond})

	got, err := r.Search(t.Context(), "go", 0)
	if err != nil {
		t.Fatalf("failover failed: %v", err)
	}
	if len(got) != 1 || got[0].Title != "B" {
		t.Fatalf("results = %+v, want the second provider's", got)
	}
	if first.calls != 1 || second.calls != 1 {
		t.Errorf("calls = %d / %d, want 1 / 1", first.calls, second.calls)
	}
}

// Given a first provider failing with a plain HTTP 500, When Search
// runs, Then the error surfaces and the second provider is never tried —
// a hard error is the backend's fault, and hopping would hide
// misconfiguration.
func TestRouterDoesNotFailOverOnHardError(t *testing.T) {
	first := newFake("first", nil, errors.New("HTTP 500"))
	second := newFake("second", []Result{{Title: "B"}}, nil)
	r := NewRouter(RouterOptions{Providers: []Provider{first, second}, MinInterval: time.Millisecond})

	if _, err := r.Search(t.Context(), "go", 0); err == nil {
		t.Fatal("hard error = nil")
	}
	if second.calls != 0 {
		t.Error("second provider must not be tried after a non-failover error")
	}
}

// Given a provider that rate-limits on first call and a 30s cooldown,
// When searches run before and after the cooldown lapses, Then the
// throttled provider is skipped while cooling (no retry to deepen the
// throttle) and becomes eligible again once it expires.
func TestRouterCooldownSkipsThrottledProvider(t *testing.T) {
	now, advance := fixedClock()
	first := newFake("first", []Result{{Title: "A"}}, nil)
	first.err = &RateLimitError{Provider: "first"}
	second := newFake("second", []Result{{Title: "B"}}, nil)
	r := NewRouter(RouterOptions{
		Providers:   []Provider{first, second},
		MinInterval: time.Millisecond,
		Cooldown:    30 * time.Second,
		Now:         now,
	})

	if _, err := r.Search(t.Context(), "go", 0); err != nil {
		t.Fatal(err)
	}
	// Still inside the cooldown: the throttled provider must be skipped rather
	// than retried, which would deepen the throttle.
	if _, err := r.Search(t.Context(), "go", 0); err != nil {
		t.Fatal(err)
	}
	if first.calls != 1 {
		t.Errorf("throttled provider called %d times, want 1 (skipped while cooling)", first.calls)
	}

	// Once the cooldown lapses it becomes eligible again.
	advance(31 * time.Second)
	if _, err := r.Search(t.Context(), "go", 0); err != nil {
		t.Fatal(err)
	}
	if first.calls != 2 {
		t.Errorf("after cooldown expiry first.calls = %d, want 2", first.calls)
	}
}

// Given every provider rate-limited and cooling for an hour, When
// Search runs twice, Then both calls return ErrRateLimited — not
// ErrNoBackend, which would send the operator chasing the wrong
// problem — with no provider retried while cooling.
func TestRouterAllCoolingIsRateLimited(t *testing.T) {
	now, _ := fixedClock()
	first := newFake("first", nil, &RateLimitError{Provider: "first"})
	second := newFake("second", nil, &RateLimitError{Provider: "second"})
	r := NewRouter(RouterOptions{
		Providers:   []Provider{first, second},
		MinInterval: time.Millisecond,
		Cooldown:    time.Hour,
		Now:         now,
	})

	if _, err := r.Search(t.Context(), "go", 0); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("first pass = %v, want ErrRateLimited", err)
	}
	if _, err := r.Search(t.Context(), "go", 0); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("all-cooling = %v, want ErrRateLimited (not ErrNoBackend)", err)
	}
	if first.calls != 1 || second.calls != 1 {
		t.Errorf("calls = %d / %d, want 1 / 1 (no retries while cooling)", first.calls, second.calls)
	}
}

// Given a provider answering Retry-After of 24h, When the router
// cools it and time advances past maxCooldown, Then the provider is
// eligible again — a hostile Retry-After cannot park a backend
// indefinitely and steer all traffic to one.
func TestRouterCapsBackendCooldown(t *testing.T) {
	now, advance := fixedClock()
	first := newFake("first", []Result{{Title: "A"}}, nil)
	first.err = &RateLimitError{Provider: "first", RetryAfter: 24 * time.Hour}
	second := newFake("second", []Result{{Title: "B"}}, nil)
	r := NewRouter(RouterOptions{Providers: []Provider{first, second}, MinInterval: time.Millisecond, Now: now})

	if _, err := r.Search(t.Context(), "go", 0); err != nil {
		t.Fatal(err)
	}
	advance(maxCooldown + time.Second)
	if _, err := r.Search(t.Context(), "go", 0); err != nil {
		t.Fatal(err)
	}
	if first.calls != 2 {
		t.Errorf("after cap expiry first.calls = %d, want 2 (Retry-After was capped)", first.calls)
	}
}

// Given results across allowed, denied, and unrelated hosts, When
// Search runs under an allow-list, a deny-list, and a conflicting both,
// Then the allow-list keeps the domain and its subdomain, the deny-list
// drops only its domain, and denied wins over allowed (fails closed).
func TestRouterDomainFiltering(t *testing.T) {
	results := []Result{
		{Title: "keep", URL: "https://go.dev/doc"},
		{Title: "sub", URL: "https://pkg.go.dev/x"},
		{Title: "deny", URL: "https://spam.example.net/p"},
		{Title: "other", URL: "https://example.com/a"},
	}
	allow := NewRouter(RouterOptions{
		Providers:      []Provider{newFake("p", results, nil)},
		MinInterval:    time.Millisecond,
		AllowedDomains: []string{"go.dev"},
	})
	got, err := allow.Search(t.Context(), "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("allow-list kept %d results, want 2: %+v", len(got), got)
	}

	deny := NewRouter(RouterOptions{
		Providers:     []Provider{newFake("p", results, nil)},
		MinInterval:   time.Millisecond,
		DeniedDomains: []string{"spam.example.net"},
	})
	got, err = deny.Search(t.Context(), "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("deny-list kept %d results, want 3: %+v", len(got), got)
	}

	// Denied wins over allowed, so a policy conflict fails closed.
	both := NewRouter(RouterOptions{
		Providers:      []Provider{newFake("p", results, nil)},
		MinInterval:    time.Millisecond,
		AllowedDomains: []string{"go.dev", "spam.example.net"},
		DeniedDomains:  []string{"spam.example.net"},
	})
	got, err = both.Search(t.Context(), "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("conflicting policy kept %d results, want 2", len(got))
	}
}

// Given exact, subdomain, evil-suffix, dot-prefixed, case-varied, and
// empty domain lists, When domainMatches evaluates hosts, Then
// subdomains match but suffix impostors do not, matching is
// case-insensitive, and an empty list matches nothing.
func TestDomainMatchesSubdomains(t *testing.T) {
	cases := []struct {
		domains []string
		host    string
		want    bool
	}{
		{[]string{"go.dev"}, "go.dev", true},
		{[]string{"go.dev"}, "pkg.go.dev", true},
		{[]string{"go.dev"}, "go.dev.evil.com", false},
		{[]string{".go.dev"}, "pkg.go.dev", true},
		{[]string{"GO.DEV"}, "pkg.go.dev", true},
		{nil, "anything", false},
	}
	for _, c := range cases {
		if got := domainMatches(c.domains, c.host); got != c.want {
			t.Errorf("domainMatches(%v, %q) = %v, want %v", c.domains, c.host, got, c.want)
		}
	}
}

// Given a URL with scheme, uppercase host, port, and query — and a
// non-URL string — When hostOf extracts the host, Then it returns the
// lowercased host and an empty string for the invalid input.
func TestHostOf(t *testing.T) {
	if got := hostOf("https://Example.COM:8443/a?b=1"); got != "example.com" {
		t.Errorf("hostOf = %q, want example.com", got)
	}
	if got := hostOf("not a url"); got != "" {
		t.Errorf("hostOf(invalid) = %q, want empty", got)
	}
}

// Given a provider returning no results, When Search runs, Then the
// empty set comes back as a successful empty slice, never as an error.
func TestRouterZeroResultsIsSuccess(t *testing.T) {
	r := NewRouter(RouterOptions{
		Providers:   []Provider{newFake("p", nil, nil)},
		MinInterval: time.Millisecond,
	})
	got, err := r.Search(t.Context(), "zzzz", 0)
	if err != nil {
		t.Fatalf("zero results = %v, want nil error", err)
	}
	if len(got) != 0 {
		t.Fatalf("got %d results, want 0", len(got))
	}
}

// Given a throttled provider failing over to a good one, When a search
// completes and Stats is read, Then the throttled provider shows one
// rate-limited attempt and the good one shows one success, two results,
// and a non-zero LastSuccess.
func TestRouterStats(t *testing.T) {
	throttled := newFake("throttled", nil, &RateLimitError{Provider: "throttled"})
	good := newFake("good", []Result{{Title: "A"}, {Title: "B"}}, nil)
	r := NewRouter(RouterOptions{Providers: []Provider{throttled, good}, MinInterval: time.Millisecond})

	if _, err := r.Search(t.Context(), "go", 0); err != nil {
		t.Fatal(err)
	}
	stats := r.Stats()
	if stats["throttled"].RateLimited != 1 || stats["throttled"].Attempts != 1 {
		t.Errorf("throttled stats = %+v", stats["throttled"])
	}
	if stats["good"].Successes != 1 || stats["good"].Results != 2 {
		t.Errorf("good stats = %+v", stats["good"])
	}
	if stats["good"].LastSuccess.IsZero() {
		t.Error("LastSuccess should be recorded")
	}
}

// Given a provider failing with HTTP 500, When a search errors and
// Stats is read, Then the provider shows one failure, zero successes,
// and a recorded LastError message.
func TestRouterStatsRecordsFailures(t *testing.T) {
	broken := newFake("broken", nil, errors.New("HTTP 500"))
	r := NewRouter(RouterOptions{Providers: []Provider{broken}, MinInterval: time.Millisecond})
	if _, err := r.Search(t.Context(), "go", 0); err == nil {
		t.Fatal("expected error")
	}
	s := r.Stats()["broken"]
	if s.Failures != 1 || s.Successes != 0 || s.LastError == "" {
		t.Fatalf("failure stats = %+v", s)
	}
}

// Given a per-router OnEvent hook and a failover search, When the
// search completes, Then both rate_limited and success events were
// emitted to it.
func TestRouterEmitsEvents(t *testing.T) {
	var kinds []EventKind
	throttled := newFake("throttled", nil, &RateLimitError{Provider: "throttled"})
	good := newFake("good", []Result{{Title: "A"}}, nil)
	r := NewRouter(RouterOptions{
		Providers:   []Provider{throttled, good},
		MinInterval: time.Millisecond,
		OnEvent:     func(e Event) { kinds = append(kinds, e.Kind) },
	})
	if _, err := r.Search(t.Context(), "go", 0); err != nil {
		t.Fatal(err)
	}
	seen := map[EventKind]bool{}
	for _, k := range kinds {
		seen[k] = true
	}
	if !seen[EventRateLimited] || !seen[EventSuccess] {
		t.Fatalf("events = %v, want rate_limited and success", kinds)
	}
}

// Given a package-level sink installed before the router is built
// (routers are built in more than one place), When a search succeeds,
// Then the later-created router emits to the global hook.
func TestSetEventHookReachesLaterRouters(t *testing.T) {
	orig := eventHook
	t.Cleanup(func() { eventHook = orig })

	var kinds []EventKind
	SetEventHook(func(e Event) { kinds = append(kinds, e.Kind) })
	r := NewRouter(RouterOptions{
		Providers:   []Provider{newFake("p", []Result{{Title: "A"}}, nil)},
		MinInterval: time.Millisecond,
	})
	if _, err := r.Search(t.Context(), "go", 0); err != nil {
		t.Fatal(err)
	}
	if len(kinds) == 0 {
		t.Fatal("global hook received no events")
	}
}

// Issue #4 race regression. Given concurrent SetEventHook writers
// overlapping with routers emitting on the process-wide sink, When the
// churn runs under -race and a final hook is installed, Then no race is
// reported and the sink still delivers events.
func TestSetEventHookConcurrentWithEmit(t *testing.T) {
	orig := eventHook
	t.Cleanup(func() { eventHook = orig })

	r := NewRouter(RouterOptions{
		Providers:   []Provider{newFake("p", []Result{{Title: "A"}}, nil)},
		MinInterval: time.Millisecond,
	})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			SetEventHook(func(Event) {})
		}()
		go func() {
			defer wg.Done()
			_, _ = r.Search(t.Context(), "go", 0)
		}()
	}
	wg.Wait()

	// The sink stays usable after the churn.
	var got int
	SetEventHook(func(Event) { got++ })
	if _, err := r.Search(t.Context(), "go", 0); err != nil {
		t.Fatal(err)
	}
	if got == 0 {
		t.Fatal("global hook received no events after concurrent churn")
	}
}

// Given a global hook that panics if used and a router with its own
// OnEvent, When a search runs, Then only the per-router sink receives
// events — a caller can scope telemetry without disturbing the
// process-wide one.
func TestRouterOnEventOverridesGlobalHook(t *testing.T) {
	orig := eventHook
	t.Cleanup(func() { eventHook = orig })
	SetEventHook(func(Event) { panic("global hook must not be used when OnEvent is set") })

	var got int
	r := NewRouter(RouterOptions{
		Providers:   []Provider{newFake("p", []Result{{Title: "A"}}, nil)},
		MinInterval: time.Millisecond,
		OnEvent:     func(Event) { got++ },
	})
	if _, err := r.Search(t.Context(), "go", 0); err != nil {
		t.Fatal(err)
	}
	if got == 0 {
		t.Fatal("per-router hook received no events")
	}
}

// Given a domain allow-list that filters out every result, When Search
// runs, Then it still succeeds and emits a filtered_all event.
func TestRouterFilteredAllEvent(t *testing.T) {
	var got []Event
	r := NewRouter(RouterOptions{
		Providers:      []Provider{newFake("p", []Result{{Title: "A", URL: "https://x.com"}}, nil)},
		MinInterval:    time.Millisecond,
		AllowedDomains: []string{"go.dev"},
		OnEvent:        func(e Event) { got = append(got, e) },
	})
	if _, err := r.Search(t.Context(), "go", 0); err != nil {
		t.Fatal(err)
	}
	var saw bool
	for _, e := range got {
		if e.Kind == EventFilteredAll {
			saw = true
		}
	}
	if !saw {
		t.Fatalf("expected a filtered_all event, got %+v", got)
	}
}

// Given a 150ms per-router interval and two providers, When three
// searches run (rotating across backends), Then the whole batch takes at
// least two intervals — the limiter is per-router, not per-provider, so
// switching backends cannot be used to burst.
func TestRouterThrottlesAcrossProviders(t *testing.T) {
	r := NewRouter(RouterOptions{
		Providers:   []Provider{newFake("a", []Result{{Title: "A"}}, nil), newFake("b", []Result{{Title: "B"}}, nil)},
		MinInterval: 150 * time.Millisecond,
	})
	start := time.Now()
	for range 3 {
		if _, err := r.Search(t.Context(), "go", 0); err != nil {
			t.Fatal(err)
		}
	}
	// First call is free (bucket starts full); the next two each wait one
	// interval, so 3 calls must take at least 2 intervals.
	if elapsed := time.Since(start); elapsed < 300*time.Millisecond {
		t.Fatalf("3 searches took %v, want >= 300ms of throttling", elapsed)
	}
}

// Given an hourly throttle interval and a canceled context, When Search
// runs, Then the limiter (first to observe cancellation) errors instead
// of waiting.
func TestRouterContextCancellation(t *testing.T) {
	r := NewRouter(RouterOptions{Providers: []Provider{newFake("p", nil, nil)}, MinInterval: time.Hour})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// The limiter is the first thing to observe cancellation.
	if _, err := r.Search(ctx, "go", 0); err == nil {
		t.Fatal("cancelled context = nil error")
	}
}

// Given eight concurrent searches on one router, When they all finish,
// Then each succeeds and the provider recorded exactly 8 calls —
// throttling and state are concurrency-safe.
func TestRouterConcurrentSearch(t *testing.T) {
	p := newFake("p", []Result{{Title: "A"}}, nil)
	r := NewRouter(RouterOptions{Providers: []Provider{p}, MinInterval: time.Millisecond})
	done := make(chan error, 8)
	for range 8 {
		go func() {
			_, err := r.Search(t.Context(), "go", 0)
			done <- err
		}()
	}
	for range 8 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if p.calls != 8 {
		t.Fatalf("calls = %d, want 8", p.calls)
	}
}
