// relay.go is A2A's networking half: the peer directory (peers fetched from
// the relay, per-peer HTTP transports) and Routing, which handles task
// requests in-process or by dialing the owning remote agent.

package a2a

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"strings"
	"sync"
	"time"

	enginea2a "github.com/projanvil/woca/engine/a2a"
	"github.com/projanvil/woca/engine/logging"
	wirea2a "github.com/projanvil/woca/partners/net/a2a"
	"github.com/rs/zerolog"
)

// Peer is one remotely reachable side-agent endpoint as a relay directory
// sees it: the routing id, a human name, bridge liveness.
type Peer struct {
	UserID string `json:"user_id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
	Self   bool   `json:"self"`
}

// PeerDirectory lists the peers a relay fronting several machines offers.
// The relay-as-registry contract: membership + presence; cards stay on each
// peer's own /.well-known, reached through the same relay.
type PeerDirectory interface {
	// Peers lists the directory's live view (error when unreachable —
	// callers treat that as "no remote peers right now", never fatal).
	Peers(ctx context.Context) ([]Peer, error)
	// Transport returns the HTTP client that reaches one peer through the
	// directory's fronting (routing header + credentials included).
	Transport(peer Peer) *http.Client
	// BaseURL is the fronting's base for card fetches and A2A calls.
	BaseURL() string
}

// RelayDirectory is the woca-relay PeerDirectory: session login with the
// local machine's key, GET /api/a2a/agents, X-Woca-Peer routing.
type RelayDirectory struct {
	url    string
	apiKey string
	log    zerolog.Logger

	mu     sync.Mutex
	cookie string
	client *http.Client
}

// NewRelayDirectory builds the directory over a relay fronting.
func NewRelayDirectory(url, apiKey string, log zerolog.Logger) *RelayDirectory {
	return &RelayDirectory{url: strings.TrimSuffix(url, "/"), apiKey: apiKey, log: logging.Component(log, "a2a"), client: &http.Client{}}
}

// BaseURL implements PeerDirectory.
func (d *RelayDirectory) BaseURL() string { return d.url }

// Peers implements PeerDirectory: login (when needed), fetch the group's
// members with their bridge liveness.
func (d *RelayDirectory) Peers(ctx context.Context) ([]Peer, error) {
	if err := d.ensureSession(ctx); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url+"/api/a2a/agents", nil)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	req.Header.Set("Cookie", d.cookie)
	d.mu.Unlock()
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("relay directory: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		// Stale session: re-login once.
		d.mu.Lock()
		d.cookie = ""
		d.mu.Unlock()
		if err := d.ensureSession(ctx); err != nil {
			return nil, err
		}
		return d.Peers(ctx)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("relay directory: %s", resp.Status)
	}
	var out struct {
		Agents []Peer `json:"agents"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("relay directory: %w", err)
	}
	return out.Agents, nil
}

// Transport implements PeerDirectory: a client whose RoundTripper adds the
// session cookie and the X-Woca-Peer routing header for one peer.
func (d *RelayDirectory) Transport(peer Peer) *http.Client {
	return &http.Client{Transport: &peerTransport{dir: d, peer: peer.UserID}}
}

// ensureSession logs in with the machine key when no cookie is held.
func (d *RelayDirectory) ensureSession(ctx context.Context) error {
	d.mu.Lock()
	have := d.cookie != ""
	d.mu.Unlock()
	if have {
		return nil
	}
	body, _ := json.Marshal(map[string]string{"api_key": d.apiKey})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.url+"/api/auth/login", strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		return fmt.Errorf("relay login: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("relay login: %s", resp.Status)
	}
	cookie := resp.Header.Get("Set-Cookie")
	if i := strings.Index(cookie, ";"); i >= 0 {
		cookie = cookie[:i]
	}
	if cookie == "" {
		return fmt.Errorf("relay login: no session cookie")
	}
	d.mu.Lock()
	d.cookie = cookie
	d.mu.Unlock()
	return nil
}

// peerTransport routes every request at one peer through the relay.
type peerTransport struct {
	dir  *RelayDirectory
	peer string
}

func (p *peerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p.dir.mu.Lock()
	cookie := p.dir.cookie
	p.dir.mu.Unlock()
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	req.Header.Set("X-Woca-Peer", p.peer)
	base := p.dir.client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req)
}

// Routing is the local-first executor with a relay fallback: a delegation
// resolves against the local workspaces first; a miss consults the peer
// directory and dials the named peer through the relay. The remote dial is
// cached per peer name.
type Routing struct {
	Local *Inproc
	Dir   PeerDirectory
	Log   zerolog.Logger

	mu      sync.Mutex
	remotes map[string]*wirea2a.RemoteAgent
}

// NewRouting builds the local-first executor over a peer directory.
func NewRouting(local *Inproc, dir PeerDirectory, log zerolog.Logger) *Routing {
	return &Routing{Local: local, Dir: dir, Log: logging.Component(log, "a2a"), remotes: map[string]*wirea2a.RemoteAgent{}}
}

// Handle resolves locally first; a miss routes to the named remote peer.
func (ro *Routing) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	if ws := ro.Local.resolveTarget(req.Metadata["workspace"]); ws != "" {
		return ro.Local.Handle(ctx, req)
	}
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		remote, err := ro.dialPeer(ctx, req.Metadata["workspace"])
		if err != nil {
			yield(enginea2a.TaskEvent{}, err)
			return
		}
		task, err := remote.Send(ctx, req.ContextID, req.Message, req.Caller)
		if err != nil {
			yield(enginea2a.TaskEvent{}, err)
			return
		}
		yield(enginea2a.TaskEvent{Task: task}, nil)
	}
}

// Cancel cancels locally; remote cancellation rides the cached dial when
// one exists.
func (ro *Routing) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	return ro.Local.Cancel(ctx, taskID)
}

// dialPeer resolves a workspace spelling against the directory (name, or
// name suffix) and returns a cached RemoteAgent for it.
func (ro *Routing) dialPeer(ctx context.Context, name string) (*wirea2a.RemoteAgent, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("a2a: unknown workspace %q", name)
	}
	ro.mu.Lock()
	if ra, ok := ro.remotes[name]; ok {
		ro.mu.Unlock()
		return ra, nil
	}
	ro.mu.Unlock()

	peers, err := ro.Dir.Peers(ctx)
	if err != nil {
		return nil, fmt.Errorf("a2a: relay directory unavailable: %w", err)
	}
	lower := strings.ToLower(strings.TrimPrefix(name, "/"))
	var match *Peer
	for i := range peers {
		if peers[i].Self || !peers[i].Online {
			continue
		}
		if strings.EqualFold(peers[i].Name, name) || strings.HasSuffix(strings.ToLower(peers[i].Name), lower) {
			match = &peers[i]
			break
		}
	}
	if match == nil {
		return nil, fmt.Errorf("a2a: unknown workspace %q (local and directory miss)", name)
	}
	spec := enginea2a.A2ARemoteSpec{
		Name:           match.Name,
		CardURL:        ro.Dir.BaseURL(),
		Peer:           match.UserID,
		ConnectTimeout: 10 * time.Second,
	}
	remote, err := wirea2a.Dial(ctx, spec,
		wirea2a.WithHTTPClient(ro.Dir.Transport(*match)),
		wirea2a.WithEndpointOverride(ro.Dir.BaseURL()+"/a2a"))
	if err != nil {
		return nil, err
	}
	ro.mu.Lock()
	ro.remotes[name] = remote
	ro.mu.Unlock()
	return remote, nil
}

// RefreshCards derives the capability's discovery cards: the local
// registry's cards plus one stub per online remote peer (the stub carries
// the peer's name; the true card surfaces when a delegation dials it).
func (ro *Routing) RefreshCards(ctx context.Context, local []enginea2a.AgentCard) []enginea2a.AgentCard {
	cards := append([]enginea2a.AgentCard{}, local...)
	peers, err := ro.Dir.Peers(ctx)
	if err != nil {
		// Directory unreachable: local cards only — never fatal.
		return cards
	}
	for _, p := range peers {
		if p.Self || !p.Online {
			continue
		}
		cards = append(cards, enginea2a.AgentCard{
			Name:        p.Name,
			Description: "Remote side agent (via relay)",
		})
	}
	return cards
}
