package a2a

import (
	"context"
	"iter"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	enginea2a "github.com/projanvil/woca/engine/a2a"
	"github.com/projanvil/woca/internal/relay"
	"github.com/projanvil/woca/internal/relayclient"
	wirea2a "github.com/projanvil/woca/partners/net/a2a"
	"github.com/rs/zerolog"
)

// miniExec completes every delegation with a fixed reply.
type miniExec struct{}

func (miniExec) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		yield(enginea2a.TaskEvent{Task: enginea2a.Task{
			ID: "b1", ContextID: req.ContextID, State: enginea2a.TaskCompleted,
			StatusMessage: "from machine-b: " + req.Message,
		}}, nil)
	}
}

func (miniExec) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {}
}

// Given two machines' bridges on one personal relay in the same peer
// group, When the caller's Routing executor misses locally and consults
// the relay directory, Then it delegates through the relay's forwarding
// plane (login → park on the PEER's queue → tunnel → machine-b's A2A face
// → reply) and completes with machine-b's reply.
func TestRoutingThroughRealRelay(t *testing.T) {
	ks, err := relay.OpenKeyStore(filepath.Join(t.TempDir(), "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ks.Close() })
	ka, rawA, err := ks.CreateKey(t.Context(), "machine-a")
	if err != nil {
		t.Fatal(err)
	}
	kb, rawB, err := ks.CreateKey(t.Context(), "machine-b")
	if err != nil {
		t.Fatal(err)
	}
	if err := ks.SetGroup(t.Context(), ka.ID, "home"); err != nil {
		t.Fatal(err)
	}
	if err := ks.SetGroup(t.Context(), kb.ID, "home"); err != nil {
		t.Fatal(err)
	}
	rl := relay.NewRelay(ks, fstest.MapFS{"index.html": {Data: []byte("app")}}, false, zerolog.Nop())
	relaySrv := httptest.NewServer(rl.Handler())
	t.Cleanup(relaySrv.Close)

	// machine-b's serve face: the real JSON-RPC A2A endpoint (its card
	// advertises an unreachable local address — the caller overrides the
	// endpoint to the relay fronting).
	bFace, err := wirea2a.NewJSONRPCServer(enginea2a.AgentCard{
		Name:      "machine-b",
		URL:       "http://192.0.2.1:1/a2a",
		Streaming: true,
	}, miniExec{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	bridgeB := relayclient.New(relayclient.Config{
		URL: relaySrv.URL, Key: rawB, Handler: bFace,
		Workers: 1, HeartbeatInterval: 100 * time.Millisecond,
	}, zerolog.Nop())
	go bridgeB.Run(ctx)
	// machine-a's own bridge (its sessions live here; the test's local
	// executor plays them through a fake host).
	bridgeA := relayclient.New(relayclient.Config{
		URL: relaySrv.URL, Key: rawA, Handler: http.NotFoundHandler(),
		Workers: 1, HeartbeatInterval: 100 * time.Millisecond,
	}, zerolog.Nop())
	go bridgeA.Run(ctx)

	dir := NewRelayDirectory(relaySrv.URL, rawA, zerolog.Nop())
	// Directory liveness needs the bridges adopted: wait for both.
	deadline := time.Now().Add(5 * time.Second)
	for {
		peers, err := dir.Peers(ctx)
		if err == nil && len(peers) == 2 && allOnline(peers) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("directory never saw both bridges: %v err=%v", mustPeers(t, dir), err)
		}
		time.Sleep(50 * time.Millisecond)
	}

	host := newFakeHost("/srv/local")
	routing := NewRouting(NewInproc(host, zerolog.Nop()), dir, zerolog.Nop())
	events, err := drain(routing.Handle(ctx, &enginea2a.TaskRequest{
		Message:  "cross the relay",
		Caller:   "workspace:local",
		Metadata: map[string]string{"workspace": "machine-b"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %+v", events)
	}
	last := events[0].Task
	if last.State != enginea2a.TaskCompleted {
		t.Fatalf("state = %s", last.State)
	}
	if !strings.Contains(last.StatusMessage, "from machine-b: cross the relay") {
		t.Fatalf("reply = %q", last.StatusMessage)
	}
}

func allOnline(peers []Peer) bool {
	for _, p := range peers {
		if !p.Online {
			return false
		}
	}
	return true
}

func mustPeers(t *testing.T, dir *RelayDirectory) []Peer {
	t.Helper()
	peers, _ := dir.Peers(t.Context())
	return peers
}
