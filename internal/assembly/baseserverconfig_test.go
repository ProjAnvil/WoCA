package assembly

import (
	"github.com/projanvil/woca/engine/agentbuild"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/projanvil/woca/internal/server"
	"github.com/projanvil/woca/internal/webgui"
	webdist "github.com/projanvil/woca/web"
)

// buildTestApp builds a fully assembled App against a fake provider, the same
// fixture shape the build tests use.
func buildTestApp(t *testing.T) (*agentbuild.App, *settingsstore.Store) {
	t.Helper()
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	ap, st, err := BuildAgent(t.Context(), baseOpts(t, url), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ap.PluginMgr.Close()
		ap.Agent.Close()
	})
	return ap, st
}

// tuiWebConfig assembles the TUI /web config exactly as cmd/woca's newConsole
// does: the shared base plus the embedded frontend.
func tuiWebConfig(ap *agentbuild.App, st *settingsstore.Store) server.Config {
	cfg := BaseServerConfig(ap, st)
	cfg.Static = webdist.DistFS()
	return cfg
}

// Given a fully assembled app and the TUI /web config (the shared base plus
// the embedded frontend, exactly as cmd/woca's newConsole builds it), When
// the web GUI starts and an unknown session's activity snapshot is
// requested, Then it answers 200 with the empty snapshot — never the 501
// "not available in this deployment form" the hand-built config produced
// before the shared base (arch-cleanup 2026-11-08 F2 drift guard).
func TestTUIWebActivityAPI(t *testing.T) {
	ap, st := buildTestApp(t)
	cfg := tuiWebConfig(ap, st)
	if !cfg.ActivityAPI {
		t.Fatal("TUI web config must enable the activity API (personal single-process form)")
	}

	m := webgui.New(cfg)
	url, err := m.Start("127.0.0.1:0")
	if err != nil {
		t.Fatalf("start web gui: %v", err)
	}
	defer m.Stop()

	// An unknown session yields the empty snapshot (200) — the same posture
	// as the personal serve form. 501 means the drift is back.
	resp, err := http.Get(url + "/api/sessions/no-such-session/activity")
	if err != nil {
		t.Fatalf("GET activity: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET activity = %d, want 200 (501 means the TUI web form lost the activity API)", resp.StatusCode)
	}
}

// Given the base config built from a fully assembled app and the canonical
// SharedBaseConfigFields list, every non-zero field the base sets belongs to
// the shared set and every shared field (except the documented may-be-zero
// ones) is actually set — so a field cannot silently join or leave the base;
// Static must stay absent (per-form override).
func TestBaseServerConfigFieldCoverage(t *testing.T) {
	ap, st := buildTestApp(t)
	cfg := BaseServerConfig(ap, st)
	baseConfigFields := SharedBaseConfigFields()

	if cfg.Static != nil {
		t.Fatal("base config must not carry a frontend (Static stays a per-form override)")
	}
	rt := reflect.TypeOf(cfg)
	rv := reflect.ValueOf(cfg)
	var set []string
	for i := range rt.NumField() {
		if !rv.Field(i).IsZero() {
			name := rt.Field(i).Name
			set = append(set, name)
			if !slices.Contains(baseConfigFields, name) {
				t.Errorf("base config sets %s, which is outside the shared base set", name)
			}
		}
	}
	mayBeZero := map[string]bool{"MemoryEngine": true, "SessionDir": true}
	for _, name := range baseConfigFields {
		if mayBeZero[name] {
			continue
		}
		if !slices.Contains(set, name) {
			t.Errorf("shared base field %s is missing from BaseServerConfig", name)
		}
	}
}
