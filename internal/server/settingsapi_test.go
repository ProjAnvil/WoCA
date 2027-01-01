package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/projanvil/woca/internal/workflow"
)

// Given the settings endpoints without a store and, with one, a malformed
// update body,
// When GET and PUT run against each,
// Then both endpoints answer 503 without a store, and the malformed body is
// a 400 with one.
func TestSettingsAPIDegradedPaths(t *testing.T) {
	ts := newTestServer(t, Config{})
	t.Cleanup(ts.Close)

	resp, err := http.Get(ts.URL + "/api/settings")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET without store: status %d, want 503", resp.StatusCode)
	}
	put, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/settings", strings.NewReader(`{}`))
	putResp, err := http.DefaultClient.Do(put)
	if err != nil {
		t.Fatal(err)
	}
	putResp.Body.Close()
	if putResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("PUT without store: status %d, want 503", putResp.StatusCode)
	}

	// With a store, malformed bodies are 400s.
	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ts2 := newTestServer(t, Config{Settings: st})
	t.Cleanup(ts2.Close)
	put2, _ := http.NewRequest(http.MethodPut, ts2.URL+"/api/settings", strings.NewReader(`{bad`))
	badResp, err := http.DefaultClient.Do(put2)
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("PUT bad JSON: status %d, want 400", badResp.StatusCode)
	}
}

// Given a RebuildModel hook that fails and a PUT carrying a float key,
// When temperature is patched end to end,
// Then the write persists 0.7 with the rebuild failure surfaced in
// apply_error rather than failing the request.
func TestSettingsFloatPatchAndRebuildModel(t *testing.T) {
	var modelErr = errors.New("model rebuild failed")
	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ts := newTestServer(t, Config{
		Settings:     st,
		RebuildModel: func() error { return modelErr },
	})

	// Temperature exercises the float patch path end to end.
	status, body := putSettings(t, ts, `{"temperature":0.7,"model":"glm-5.3"}`)
	if status != http.StatusOK {
		t.Fatalf("PUT status = %d, body %v", status, body)
	}
	applyErr, _ := body["apply_error"].(string)
	if !strings.Contains(applyErr, "model rebuild failed") {
		t.Fatalf("apply_error = %q, want the rebuild failure", applyErr)
	}
	if got := getSettings(t, ts)["temperature"]; got != float64(0.7) {
		t.Fatalf("temperature after PUT = %v, want 0.7", got)
	}
}

// Given one request touching both a model key and a memory key whose
// rebuilds both fail,
// When the PUT lands,
// Then both failures are reported in apply_error joined with "; ".
func TestSettingsRebuildErrorsConcatenate(t *testing.T) {
	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ts := newTestServer(t, Config{
		Settings:      st,
		RebuildModel:  func() error { return errors.New("m-err") },
		RebuildMemory: func() error { return errors.New("mem-err") },
	})

	// One request touching both a model key and a memory key: both rebuild
	// failures are reported, joined with "; ".
	status, body := putSettings(t, ts, `{"model":"glm-5.3","memory_engine":"none"}`)
	if status != http.StatusOK {
		t.Fatalf("PUT status = %d, body %v", status, body)
	}
	applyErr, _ := body["apply_error"].(string)
	if !strings.Contains(applyErr, "m-err") || !strings.Contains(applyErr, "; ") || !strings.Contains(applyErr, "mem-err") {
		t.Fatalf("apply_error = %q, want both failures joined", applyErr)
	}
}

// Given a settings database closed underneath the server,
// When a settings update is PUT,
// Then the save fails with 500 and the settings stay unchanged.
func TestSettingsSaveFailureAfterClose(t *testing.T) {
	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	ts := newTestServer(t, Config{Settings: st})
	t.Cleanup(ts.Close)

	// A closed database fails the save: 500, settings unchanged.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	put, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/settings", strings.NewReader(`{"model":"glm-5.3"}`))
	resp, err := http.DefaultClient.Do(put)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("PUT after close: status %d, want 500", resp.StatusCode)
	}
}

// Given a settings store, When output_style is patched end to end, Then a
// valid name persists and reports restart_required (the style is baked
// into the system prompt at agent assembly — RebuildModel does not rebuild
// it), the GET payload echoes the concrete name ("default" when unset),
// and an unknown name is a 400 that leaves the store unchanged.
func TestSettingsOutputStylePatch(t *testing.T) {
	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ts := newTestServer(t, Config{Settings: st})

	// Unset loads and GETs as the concrete default, and the payload serves
	// the accepted vocabulary so the web radio list cannot drift from the
	// engine registry.
	if got := getSettings(t, ts)["output_style"]; got != "default" {
		t.Fatalf("output_style before PUT = %v, want default", got)
	}
	if got := getSettings(t, ts)["output_styles"]; !reflect.DeepEqual(got, []any{"default", "concise", "explanatory", "learning"}) {
		t.Fatalf("output_styles = %v, want the settings.KnownOutputStyles() vocabulary", got)
	}

	status, body := putSettings(t, ts, `{"output_style":"concise"}`)
	if status != http.StatusOK {
		t.Fatalf("PUT status = %d, body %v", status, body)
	}
	if !body["restart_required"].(bool) {
		t.Fatal("output_style patch must report restart_required")
	}
	if got := getSettings(t, ts)["output_style"]; got != "concise" {
		t.Fatalf("output_style after PUT = %v, want concise", got)
	}

	// Unknown names are rejected by settings.Apply's enum.
	status, _ = putSettings(t, ts, `{"output_style":"bogus"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("PUT bogus output_style status = %d, want 400", status)
	}
	if got := getSettings(t, ts)["output_style"]; got != "concise" {
		t.Fatalf("output_style after rejected PUT = %v, want concise", got)
	}

	// Selecting default clears the stored row ("" is a value, not a skip).
	status, body = putSettings(t, ts, `{"output_style":"default"}`)
	if status != http.StatusOK {
		t.Fatalf("PUT default status = %d, body %v", status, body)
	}
	if got := getSettings(t, ts)["output_style"]; got != "default" {
		t.Fatalf("output_style after default PUT = %v, want default", got)
	}
}

// Given the workflow-plane settings keys, When they are patched and read
// back, Then the queue keys apply live while the restart-class trio
// reports restart_required, and a bad over-cap value is refused.
func TestSettingsWorkflowKeysPatch(t *testing.T) {
	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ts := newTestServer(t, Config{Settings: st})

	if got := getSettings(t, ts)["workflows_enabled"]; got != true {
		t.Fatalf("workflows_enabled default = %v, want true", got)
	}
	if got := getSettings(t, ts)["subagents_over_cap"]; got != "reject" {
		t.Fatalf("subagents_over_cap default = %v, want reject", got)
	}

	status, body := putSettings(t, ts, `{"workflows_queue_depth":64,"workflows_max_agents":12}`)
	if status != http.StatusOK {
		t.Fatalf("PUT queue keys status = %d, body %v", status, body)
	}
	if body["restart_required"].(bool) {
		t.Fatal("queue keys are live; no restart should be required")
	}
	if got := getSettings(t, ts)["workflows_queue_depth"]; got != float64(64) {
		t.Fatalf("workflows_queue_depth after PUT = %v", got)
	}

	status, body = putSettings(t, ts, `{"models_max_concurrent":8,"subagents_over_cap":"queue","workflows_enabled":false}`)
	if status != http.StatusOK {
		t.Fatalf("PUT restart-class status = %d, body %v", status, body)
	}
	if !body["restart_required"].(bool) {
		t.Fatal("over-cap, models gate, and the toolset toggle are restart-class")
	}
	if got := getSettings(t, ts)["subagents_over_cap"]; got != "queue" {
		t.Fatalf("subagents_over_cap after PUT = %v", got)
	}

	status, _ = putSettings(t, ts, `{"subagents_over_cap":"wait"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("PUT bogus over-cap status = %d, want 400", status)
	}
	if got := getSettings(t, ts)["subagents_over_cap"]; got != "queue" {
		t.Fatalf("subagents_over_cap after rejected PUT = %v, want queue", got)
	}
}

// Given a session with a folded workflow snapshot, When the card polls
// the workflow endpoint, Then the snapshot serves as JSON and an unknown
// session is a 404.
func TestWorkflowStatusEndpoint(t *testing.T) {
	ts := newTestServer(t, Config{})
	t.Cleanup(ts.Close)
	workflow.ActiveStatuses().Fold("wfapi-1", workflow.Event{
		Kind: workflow.EvRunStarted, RunID: "wf-1", Name: "card",
		Nodes: []workflow.NodeStatus{{ID: "a", Type: workflow.NodeTask, Label: "w"}},
	})

	resp, err := http.Get(ts.URL + "/api/sessions/wfapi-1/workflow")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET status = %d, want 200", resp.StatusCode)
	}
	var snap workflow.Snapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatal(err)
	}
	if snap.Name != "card" || snap.State != "running" || len(snap.Nodes) != 1 {
		t.Fatalf("snapshot = %+v", snap)
	}

	miss, _ := http.Get(ts.URL + "/api/sessions/wfapi-none/workflow")
	miss.Body.Close()
	if miss.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown session status = %d, want 404", miss.StatusCode)
	}
}
