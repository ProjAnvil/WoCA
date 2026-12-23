package servefront

import (
	"reflect"
	"testing"

	"github.com/rs/zerolog"

	"github.com/projanvil/woca/internal/assembly"
	"github.com/projanvil/woca/internal/server"
	webdist "github.com/projanvil/woca/web"
)

// Given the TUI /web config (the bare base) and the personal
// non-dispatch serveConfig form, When every field in
// assembly.SharedBaseConfigFields is compared (the canonical list next to
// BaseServerConfig, so new base fields are covered the moment they join),
// Then the two agree — func-typed fields need only be wired (non-nil) on
// both sides — pinning the two web construction paths together so the
// TUI's embedded web UI and `woca serve` cannot drift apart
// (arch-cleanup 2026-11-08 F2).
func TestServeConfigPersonalMatchesTUIBase(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	ap, st, err := assembly.BuildAgent(t.Context(), baseOpts(t, url), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ap.PluginMgr.Close()
		ap.Agent.Close()
	})

	// The TUI /web form: the shared base itself (cmd/woca only adds Static).
	tui := assembly.BaseServerConfig(ap, st)

	// The personal non-dispatch serve form, assembled the way the woca
	// binary's serve command does: the personal edition (embedded static,
	// local trust), no auth plane, no dispatch, default FS and session dir.
	got := serveConfig(ap, st, serveForm{
		ed:             Edition{Static: webdist.DistFS()},
		sessionDir:     ServeSessionDir(),
		fsSvc:          defaultFS("127.0.0.1:3484"),
		grafanaURL:     "",
		sandboxFlagged: false,
	})

	if !got.ActivityAPI {
		t.Fatal("personal serve form must keep ActivityAPI on (no dispatch)")
	}

	for _, name := range assembly.SharedBaseConfigFields() {
		f, ok := reflect.TypeOf(server.Config{}).FieldByName(name)
		if !ok {
			t.Fatalf("server.Config has no field %s", name)
		}
		a := reflect.ValueOf(tui).FieldByName(name)
		b := reflect.ValueOf(got).FieldByName(name)
		if f.Type.Kind() == reflect.Func {
			if a.IsNil() || b.IsNil() {
				t.Fatalf("shared func field %s must be wired on both forms (tui nil: %v, serve nil: %v)", name, a.IsNil(), b.IsNil())
			}
			continue
		}
		if !reflect.DeepEqual(a.Interface(), b.Interface()) {
			t.Fatalf("shared field %s drifted between the TUI and serve forms: tui=%v serve=%v", name, a, b)
		}
	}
}
