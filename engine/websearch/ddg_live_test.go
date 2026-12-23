package websearch

import (
	"os"
	"testing"
)

// Skipped unless WOCA_SEARCH_LIVE=1. Given the real DuckDuckGo endpoint,
// When both DDG providers search from THIS network (fixture tests cannot
// answer this: DDG blocks by IP reputation, so a residential pass proves
// nothing about CI), Then each returns non-empty results; a rate-limit
// error is a real finding, not a flake. Run before relying on the
// default chain:
//
//	WOCA_SEARCH_LIVE=1 go test ./internal/websearch/ -run TestDDGLive -v
func TestDDGLive(t *testing.T) {
	if os.Getenv("WOCA_SEARCH_LIVE") != "1" {
		t.Skip("set WOCA_SEARCH_LIVE=1 to query the real DuckDuckGo endpoint")
	}

	for _, p := range []Provider{NewDDGHTML(DDGOptions{}), NewDDGLite(DDGOptions{})} {
		t.Run(p.ID(), func(t *testing.T) {
			results, err := p.Search(t.Context(), "golang mcp server", 5)
			if err != nil {
				// A rate-limit error here is a real finding, not a flake:
				// it means this network cannot use this backend.
				t.Fatalf("%s: %v", p.ID(), err)
			}
			if len(results) == 0 {
				t.Fatalf("%s: 0 results; selectors may have drifted", p.ID())
			}
			for _, r := range results {
				t.Logf("%s | %s", r.Title, r.URL)
			}
		})
	}
}
