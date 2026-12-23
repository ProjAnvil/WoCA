package searchapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Given an endpoint with a {q} placeholder, When a query with spaces and
// specials is searched, Then it substitutes into the path URL-escaped.
func TestSearchPlaceholderQueryEncoding(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
	}))
	defer srv.Close()

	c := New(Config{Endpoint: srv.URL + "/search?q={q}"})
	if _, err := c.Search(t.Context(), "hello world & more"); err != nil {
		t.Fatalf("Search: %v", err)
	}
	want := "/search?q=" + url.QueryEscape("hello world & more")
	if gotPath != want {
		t.Fatalf("path = %q, want %q", gotPath, want)
	}
}

// Given a bare endpoint URL without a placeholder, When Search runs,
// Then the query is appended as a q= parameter.
func TestSearchAppendsQueryParam(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
	}))
	defer srv.Close()

	c := New(Config{Endpoint: srv.URL})
	if _, err := c.Search(t.Context(), "golang"); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if gotPath != "/?q=golang" {
		t.Fatalf("path = %q, want %q", gotPath, "/?q=golang")
	}
}

// Given a client configured with an API key, When Search runs,
// Then the request carries a Bearer Authorization header.
func TestSearchAuthorizationHeader(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
	}))
	defer srv.Close()

	c := New(Config{Endpoint: srv.URL, APIKey: "secret-key"})
	if _, err := c.Search(t.Context(), "q"); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if gotAuth != "Bearer secret-key" {
		t.Fatalf("Authorization = %q, want %q", gotAuth, "Bearer secret-key")
	}
}

// Given a client with no API key, When Search runs,
// Then no Authorization header is sent.
func TestSearchNoAuthorizationHeaderWithoutKey(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
	}))
	defer srv.Close()

	c := New(Config{Endpoint: srv.URL})
	if _, err := c.Search(t.Context(), "q"); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if gotAuth != "" {
		t.Fatalf("Authorization = %q, want empty", gotAuth)
	}
}

// Given a server returning results whose second uses "description"
// instead of "snippet", When Search parses them, Then both decode into
// Results with the description filling the snippet.
func TestSearchParsesResults(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{"title": "One", "url": "https://one.example", "snippet": "first"},
				{"title": "Two", "url": "https://two.example", "description": "second"},
			},
		})
	}))
	defer srv.Close()

	c := New(Config{Endpoint: srv.URL})
	results, err := c.Search(t.Context(), "q")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	want := []Result{
		{Title: "One", URL: "https://one.example", Snippet: "first"},
		{Title: "Two", URL: "https://two.example", Snippet: "second"},
	}
	if len(results) != len(want) {
		t.Fatalf("got %d results, want %d", len(results), len(want))
	}
	for i := range want {
		if results[i] != want[i] {
			t.Fatalf("results[%d] = %+v, want %+v", i, results[i], want[i])
		}
	}
}

// Given a server returning results under "items", When Search parses
// them, Then the alias is accepted like "results".
func TestSearchAcceptsItemsAlias(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"items": []map[string]any{
				{"title": "Only", "url": "https://only.example", "snippet": "snippet"},
			},
		})
	}))
	defer srv.Close()

	c := New(Config{Endpoint: srv.URL})
	results, err := c.Search(t.Context(), "q")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("got %d results, want 1", len(results))
	}
	if results[0].Title != "Only" {
		t.Fatalf("results[0].Title = %q, want %q", results[0].Title, "Only")
	}
}

// Given a server returning five results and MaxResults 2, When Search
// runs, Then only two results come back.
func TestSearchTruncatesToMaxResults(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		results := make([]map[string]any, 0, 5)
		for range 5 {
			results = append(results, map[string]any{
				"title": "T", "url": "https://x.example", "snippet": "s",
			})
		}
		json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	defer srv.Close()

	c := New(Config{Endpoint: srv.URL, MaxResults: 2})
	results, err := c.Search(t.Context(), "q")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2", len(results))
	}
}

// Given a server responding 500, When Search runs,
// Then an error mentioning HTTP 500 is returned.
func TestSearchNon200ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := New(Config{Endpoint: srv.URL})
	if _, err := c.Search(t.Context(), "q"); err == nil {
		t.Fatal("expected error, got nil")
	} else if !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("error = %q, want it to contain %q", err.Error(), "HTTP 500")
	}
}

// Given two results, When Format renders them,
// Then they are numbered with URL and snippet indented lines.
func TestFormat(t *testing.T) {
	results := []Result{
		{Title: "First", URL: "https://a.example", Snippet: "one"},
		{Title: "Second", URL: "https://b.example", Snippet: "two"},
	}
	got := Format(results)
	want := "1. First\n   https://a.example\n   one\n2. Second\n   https://b.example\n   two\n"
	if got != want {
		t.Fatalf("Format = %q, want %q", got, want)
	}
}

// Given nil results, When Format renders them,
// Then the output is empty.
func TestFormatEmpty(t *testing.T) {
	if got := Format(nil); got != "" {
		t.Fatalf("Format(nil) = %q, want empty", got)
	}
}

// Given a non-200 status, an undecodable body, a dead transport, and a
// bad endpoint URL, When Search runs against each, Then every failure
// surfaces as an error.
func TestSearchErrorPaths(t *testing.T) {
	ctx := t.Context()

	// Non-200 status.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	c := New(Config{Endpoint: srv.URL + "/q={q}"})
	if _, err := c.Search(ctx, "x"); err == nil {
		t.Fatal("expected status error")
	}
	srv.Close()

	// Undecodable body.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "not json")
	}))
	defer srv2.Close()
	c2 := New(Config{Endpoint: srv2.URL + "/q={q}"})
	if _, err := c2.Search(ctx, "x"); err == nil {
		t.Fatal("expected decode error")
	}

	// Transport failure and a bad URL.
	c3 := New(Config{Endpoint: "http://127.0.0.1:1/{q}"})
	if _, err := c3.Search(ctx, "x"); err == nil {
		t.Fatal("expected transport error")
	}
	c4 := New(Config{Endpoint: "http://[::1]:named/{q}"})
	if _, err := c4.Search(ctx, "x"); err == nil {
		t.Fatal("expected url error")
	}
}

// Given an authorized client and a placeholder endpoint, When a query
// with spaces is searched, Then the request carries the Bearer key and
// the results decode.
func TestSearchAuthorizedSuccess(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		fmt.Fprint(w, `{"results":[{"title":"t","url":"u","snippet":"s","description":"d"}]}`)
	}))
	defer srv.Close()
	c := New(Config{Endpoint: srv.URL + "/s?q={q}", APIKey: "sk-test"})
	res, err := c.Search(t.Context(), "hello world")
	if err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer sk-test" {
		t.Fatalf("auth = %q", auth)
	}
	if len(res) != 1 || res[0].Title != "t" {
		t.Fatalf("results = %+v", res)
	}
}
