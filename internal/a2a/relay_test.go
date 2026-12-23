package a2a

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	enginea2a "github.com/projanvil/woca/engine/a2a"
	"github.com/rs/zerolog"
)

// fakeDirectory fronts one "remote peer": a locally served JSON-RPC A2A
// face plus the PeerDirectory contract. The peer face observes the routing
// headers it receives.
type fakeDirectory struct {
	base string
	peer Peer
	srv  *httptest.Server
	seen sync.Map
}

func newFakeDirectory(t *testing.T, peerReply string) *fakeDirectory {
	t.Helper()
	d := &fakeDirectory{peer: Peer{UserID: "peer0001", Name: "remote-ws", Online: true}}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/agent-card.json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":                "remote-ws",
			"description":         "remote",
			"supportedInterfaces": []map[string]any{{"url": "http://192.0.2.1:1/a2a", "protocolBinding": "JSONRPC", "protocolVersion": "1.0"}},
			"defaultInputModes":   []string{"text/plain"},
			"defaultOutputModes":  []string{"text/plain"},
			"capabilities":        map[string]any{"streaming": false},
			"skills":              []map[string]any{{"id": "work", "name": "Work"}},
		})
	})
	a2aFace := func(w http.ResponseWriter, r *http.Request) {
		d.seen.Store("peer", r.Header.Get("X-Woca-Peer"))
		d.seen.Store("cookie", r.Header.Get("Cookie"))
		var req struct {
			ID     string         `json:"id"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var replyText string
		if p, ok := req.Params["message"].(map[string]any); ok {
			if parts, ok := p["parts"].([]any); ok && len(parts) > 0 {
				if part, ok := parts[0].(map[string]any); ok {
					if text, ok := part["text"].(string); ok {
						replyText = peerReply + ": " + text
					}
				}
			}
		}
		// The wire envelope: the result carries the task under "task".
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{
				"task": map[string]any{
					"taskId":    "t9",
					"contextId": "ctx9",
					"status": map[string]any{"state": "TASK_STATE_COMPLETED",
						"message": map[string]any{"messageId": "m1", "role": "agent",
							"parts": []map[string]any{{"kind": "text", "text": replyText}}}},
				},
			},
		})
	}
	mux.HandleFunc("/a2a", a2aFace)
	mux.HandleFunc("/a2a/", a2aFace)
	d.srv = httptest.NewServer(mux)
	t.Cleanup(d.srv.Close)
	d.base = d.srv.URL
	return d
}

func (d *fakeDirectory) Peers(_ context.Context) ([]Peer, error) {
	return []Peer{d.peer}, nil
}

func (d *fakeDirectory) Transport(peer Peer) *http.Client {
	return &http.Client{Transport: &fakePeerTransport{base: d.base, peer: peer.UserID}}
}

func (d *fakeDirectory) BaseURL() string { return d.base }

type fakePeerTransport struct {
	base string
	peer string
}

func (f *fakePeerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Header.Set("X-Woca-Peer", f.peer)
	req.Header.Set("Cookie", "session=fake")
	return http.DefaultTransport.RoundTrip(req)
}

// Given a directory fronting one online remote peer and a host that
// completes /srv/local, When Routing handles a request for a local
// workspace, Then the directory is never consulted; when the workspace
// only exists on the remote, Then the request dials the named peer through
// the directory with the routing header and cookie set and returns the
// peer's reply; when the workspace exists nowhere, Then it is an explicit
// miss naming the workspace.
func TestRoutingLocalFirstRemoteFallback(t *testing.T) {
	dir := newFakeDirectory(t, "remote says")
	host := newFakeHost("/srv/local")
	host.replies["sess-1"] = "local done"
	routing := NewRouting(NewInproc(host, zerolog.Nop()), dir, zerolog.Nop())

	// Local hit: the local workspace completes; the directory is untouched.
	events, err := drain(routing.Handle(context.Background(), &enginea2a.TaskRequest{
		Message:  "local job",
		Metadata: map[string]string{"workspace": "local"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if last := events[len(events)-1].Task; last.State != enginea2a.TaskCompleted || !strings.Contains(last.StatusMessage, "local done") {
		t.Fatalf("local path = %+v", last)
	}
	if _, ok := dir.seen.Load("peer"); ok {
		t.Fatal("local hit consulted the directory")
	}

	// Miss: routed to remote-ws through the directory.
	events, err = drain(routing.Handle(context.Background(), &enginea2a.TaskRequest{
		Message:  "remote job",
		Metadata: map[string]string{"workspace": "remote-ws"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1].Task
	if last.State != enginea2a.TaskCompleted || !strings.Contains(last.StatusMessage, "remote says: remote job") {
		t.Fatalf("remote path = %+v", last)
	}
	if v, _ := dir.seen.Load("peer"); v != "peer0001" {
		t.Fatalf("routing header = %v", v)
	}
	if v, _ := dir.seen.Load("cookie"); v == "" {
		t.Fatal("credentials missing on the peer face")
	}

	// Unknown everywhere: explicit miss.
	if _, err := drain(routing.Handle(context.Background(), &enginea2a.TaskRequest{
		Message:  "x",
		Metadata: map[string]string{"workspace": "nowhere"},
	})); err == nil || !strings.Contains(err.Error(), "nowhere") {
		t.Fatalf("unknown err = %v", err)
	}
}

// Given the local cards and a directory with one online remote, When
// RefreshCards runs, Then the result is the local cards plus one stub per
// online remote (directory failure degrades to local-only).
func TestRoutingRefreshCards(t *testing.T) {
	dir := newFakeDirectory(t, "x")
	ro := NewRouting(nil, dir, zerolog.Nop())
	cards := ro.RefreshCards(context.Background(), []enginea2a.AgentCard{{Name: "local"}})
	if len(cards) != 2 {
		t.Fatalf("cards = %+v", cards)
	}
	if cards[1].Name != "remote-ws" || cards[1].Description == "" {
		t.Fatalf("remote stub = %+v", cards[1])
	}
}
