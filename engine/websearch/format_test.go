package websearch

import "testing"

// Given two results, When Format renders them, Then each becomes a
// numbered block of title, URL, and snippet in the exact pinned layout.
func TestFormat(t *testing.T) {
	got := Format([]Result{
		{Title: "First", URL: "https://a.example", Snippet: "one"},
		{Title: "Second", URL: "https://b.example", Snippet: "two"},
	})
	want := "1. First\n   https://a.example\n   one\n2. Second\n   https://b.example\n   two\n"
	if got != want {
		t.Fatalf("Format = %q, want %q", got, want)
	}
}

// Given a result without a snippet, When Format renders it, Then the
// snippet line is omitted rather than emitted blank.
func TestFormatSkipsEmptySnippet(t *testing.T) {
	got := Format([]Result{{Title: "T", URL: "https://a.example"}})
	want := "1. T\n   https://a.example\n"
	if got != want {
		t.Fatalf("Format = %q, want %q", got, want)
	}
}

// Given a result carrying a provider-populated body excerpt, When
// Format renders it, Then Content never reaches the output — fetching
// bodies is WebFetch's job, and it has a budget for it.
func TestFormatOmitsContent(t *testing.T) {
	got := Format([]Result{{Title: "T", URL: "https://a.example", Snippet: "s", Content: "long body"}})
	if want := "1. T\n   https://a.example\n   s\n"; got != want {
		t.Fatalf("Format = %q, want %q (content must not be rendered)", got, want)
	}
}

// Given no results, When Format runs, Then it returns an empty string.
func TestFormatEmpty(t *testing.T) {
	if got := Format(nil); got != "" {
		t.Fatalf("Format(nil) = %q, want empty", got)
	}
}
