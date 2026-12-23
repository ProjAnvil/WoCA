package relay

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"path/filepath"
	"strings"
	"testing"
)

// Given fresh keys, When group membership is set, read, and cleared, Then
// GroupOf and GroupMembers track it, KeyByUserID resolves the directory's
// routing id, and ungrouping removes the member — the CRUD surface keys
// and directories ride on.
func TestGroupStoreRoundTrip(t *testing.T) {
	ks := openTestKeyStore(t)
	ka, _, err := ks.CreateKey(t.Context(), "machine-a")
	if err != nil {
		t.Fatal(err)
	}
	kb, _, err := ks.CreateKey(t.Context(), "machine-b")
	if err != nil {
		t.Fatal(err)
	}
	if g, err := ks.GroupOf(t.Context(), ka.ID); err != nil || g != "" {
		t.Fatalf("fresh key group = %q err = %v", g, err)
	}
	if err := ks.SetGroup(t.Context(), ka.ID, "home"); err != nil {
		t.Fatal(err)
	}
	if err := ks.SetGroup(t.Context(), kb.ID, "home"); err != nil {
		t.Fatal(err)
	}
	if g, _ := ks.GroupOf(t.Context(), kb.ID); g != "home" {
		t.Fatalf("group of b = %q", g)
	}
	members, err := ks.GroupMembers(t.Context(), "home")
	if err != nil || len(members) != 2 {
		t.Fatalf("members = %v err = %v", members, err)
	}
	// KeyByUserID resolves the directory's routing id.
	got, err := ks.KeyByUserID(t.Context(), ka.UserID())
	if err != nil || got.ID != ka.ID {
		t.Fatalf("by user id = %+v err = %v", got, err)
	}
	// Ungroup removes.
	if err := ks.SetGroup(t.Context(), kb.ID, ""); err != nil {
		t.Fatal(err)
	}
	if members, _ = ks.GroupMembers(t.Context(), "home"); len(members) != 1 {
		t.Fatalf("after ungroup members = %v", members)
	}
}

// Given two keys grouped together and a logged-in member session, When the
// directory endpoint is fetched, Then it lists both agents with self true
// only on the caller and an online field present on each (offline here —
// no bridge polls exist; the shape is what this pins).
func TestPeerDirectoryEndpoint(t *testing.T) {
	tr := newTestRelay(t)
	kb, _, err := tr.ks.CreateKey(t.Context(), "machine-b")
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.ks.SetGroup(t.Context(), tr.key.ID, "home"); err != nil {
		t.Fatal(err)
	}
	if err := tr.ks.SetGroup(t.Context(), kb.ID, "home"); err != nil {
		t.Fatal(err)
	}

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	resp, err := client.Post(tr.srv.URL+"/api/auth/login", "application/json",
		strings.NewReader(`{"api_key":"`+tr.rawKey+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login: %d", resp.StatusCode)
	}

	resp, err = client.Get(tr.srv.URL + "/api/a2a/agents")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("directory: %d", resp.StatusCode)
	}
	var out struct {
		Agents []map[string]any `json:"agents"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if len(out.Agents) != 2 {
		t.Fatalf("agents = %v", out.Agents)
	}
	byName := map[string]map[string]any{}
	for _, a := range out.Agents {
		byName[a["name"].(string)] = a
	}
	if byName["home-mac"]["self"] != true || byName["machine-b"]["self"] != false {
		t.Fatalf("self flags = %v", out.Agents)
	}
	// Liveness tracks generation adoption; no bridge polls in this test,
	// so both members report offline — the directory shape, not the value,
	// is what this pins.
	if _, ok := byName["home-mac"]["online"]; !ok {
		t.Fatalf("liveness missing = %v", out.Agents)
	}
}

// Given an ungrouped key, When resolvePeer runs, Then only its own user id
// resolves and unknown or cross-group ids are refused; once both keys join
// the same group, Then the group peer resolves to its key id (the
// same-group rule).
func TestPeerRoutingTrustBoundary(t *testing.T) {
	ks, err := OpenKeyStore(filepath.Join(t.TempDir(), "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ks.Close() })
	kb, rawB, err := ks.CreateKey(t.Context(), "machine-b")
	if err != nil {
		t.Fatal(err)
	}
	rl := NewRelay(ks, testSPA(), false, testLogger())
	ctx := t.Context()

	// An ungrouped session cannot peer-route.
	sess := Session{KeyID: kb.ID}
	if _, err := rl.resolvePeer(ctx, sess, kb.UserID()); err != nil {
		t.Fatalf("self-targeting refused: %v", err)
	}
	if _, err := rl.resolvePeer(ctx, sess, "deadbeef"); err == nil {
		t.Fatal("unknown peer accepted")
	}
	ka, _, err := ks.CreateKey(t.Context(), "machine-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rl.resolvePeer(ctx, sess, ka.UserID()); err == nil {
		t.Fatal("cross-group routing allowed before grouping")
	}
	if err := ks.SetGroup(ctx, ka.ID, "home"); err != nil {
		t.Fatal(err)
	}
	if err := ks.SetGroup(ctx, kb.ID, "home"); err != nil {
		t.Fatal(err)
	}
	got, err := rl.resolvePeer(ctx, sess, ka.UserID())
	if err != nil || got != ka.ID {
		t.Fatalf("in-group routing = %d err = %v", got, err)
	}
	_ = rawB
}
