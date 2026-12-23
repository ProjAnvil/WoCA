package pluginrt

import (
	"testing"

	"github.com/projanvil/woca/engine/runws"
)

// Given a context carrying the run's workspace (so plugin subprocesses like
// pdf.py resolve relative paths against it), pluginWorkdir returns that
// workspace; given a plain context, it falls back to the startup dir.
func TestPluginWorkdirFollowsRunWorkspace(t *testing.T) {
	fallback := "/srv/startup"
	ctx := runws.With(t.Context(), "/srv/session")
	if got := pluginWorkdir(ctx, fallback); got != "/srv/session" {
		t.Fatalf("pluginWorkdir(ws ctx) = %q, want /srv/session", got)
	}
	if got := pluginWorkdir(t.Context(), fallback); got != fallback {
		t.Fatalf("pluginWorkdir(plain ctx) = %q, want %q", got, fallback)
	}
}
