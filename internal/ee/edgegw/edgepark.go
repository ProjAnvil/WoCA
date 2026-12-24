// edgepark.go is the edge's long-poll parking lot: per-bridge queues of
// parked tunnel polls, pick-once semantics, and the respond/poll pair
// tunnels exchange requests through. The edge core lives in edgegw.go;
// the web-facing pages in edgepages.go.
package edgegw

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// bridgeQueue is one bridge's parking lot: requests waiting for a tunnel
// pickup plus the in-flight responds being streamed back.
type bridgeQueue struct {
	mu       sync.Mutex
	parking  chan *parked
	parked   map[string]*parked
	lastPoll time.Time
}

func (q *bridgeQueue) put(p *parked) {
	q.mu.Lock()
	q.parked[p.id] = p
	q.mu.Unlock()
}

func (q *bridgeQueue) take(id string) *parked {
	q.mu.Lock()
	defer q.mu.Unlock()
	p := q.parked[id]
	if p != nil {
		delete(q.parked, id)
	}
	return p
}

// parked is one client request parked until the bridge answers.
type parked struct {
	id        string
	w         http.ResponseWriter
	method    string
	path      string
	query     string
	client    string
	headers   map[string][]string
	body      []byte
	actor     *ActorAssertion
	picked    chan struct{} // closed on tunnel pickup
	firstByte chan struct{} // closed on the first relayed response byte
	done      chan struct{} // closed when the relay finished
	pickState atomic.Bool   // true once a poller took the request
	abandon   atomic.Bool
	started   time.Time
}

// picked reports whether a tunnel poller already received the request.
func (p *parked) wasPicked() bool { return p.pickState.Load() }

func (e *Edge) queue(bridgeID string) *bridgeQueue {
	e.mu.Lock()
	defer e.mu.Unlock()
	q := e.queues[bridgeID]
	if q == nil {
		// Unbuffered by design: a send completes only when a tunnel
		// poller actually receives — that rendezvous is the pickup
		// signal, so "parked" means "waiting for a bridge", never
		// "queued and assumed served".
		q = &bridgeQueue{parking: make(chan *parked), parked: map[string]*parked{}}
		e.queues[bridgeID] = q
	}
	return q
}

// waitDoneOrGrace bounds the handoff window: every respond path closes
// done (its defer), but a bridge that died mid-request never answers —
// the grace keeps the handler from hanging forever on that.
func waitDoneOrGrace(p *parked) {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-p.done:
	case <-timer.C:
	}
}

// pollPayload is one parked client request handed to a bridge poller.
type pollPayload struct {
	ID      string              `json:"id"`
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Query   string              `json:"query,omitempty"`
	Client  string              `json:"client,omitempty"`
	Headers map[string][]string `json:"headers,omitempty"`
	Body    string              `json:"body,omitempty"` // base64
	// Actor is the edge's validated identity assertion (absent for
	// anonymous tunneled traffic). Client requests cannot forge it: the
	// payload is built here, after the X-Woca-* strip.
	Actor *bridgeActor `json:"actor,omitempty"`
}

// handlePoll is the bridge's pickup: long-poll the next parked request.
func (e *Edge) handlePoll(w http.ResponseWriter, r *http.Request) {
	bridgeID := bridgeIDFromCtx(r.Context())
	wait := pollWaitDefault
	if d := parseWait(r.URL.Query().Get("wait")); d > 0 {
		wait = d
	}
	q := e.queue(bridgeID)
	q.mu.Lock()
	q.lastPoll = time.Now()
	q.mu.Unlock()

	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		select {
		case p := <-q.parking:
			if p.abandon.Load() {
				continue // client gone; take the next
			}
			body := ""
			if len(p.body) > 0 {
				body = base64.StdEncoding.EncodeToString(p.body)
			}
			writeJSON(w, http.StatusOK, pollPayload{
				ID:      p.id,
				Method:  p.method,
				Path:    p.path,
				Query:   p.query,
				Client:  p.client,
				Headers: p.headers,
				Body:    body,
				Actor:   actorFromBridge(p.actor),
			})
			return
		case <-deadline.C:
			w.WriteHeader(http.StatusNoContent)
			return
		case <-r.Context().Done():
			return
		}
	}
}

// handleRespond relays the bridge's streamed answer to the parked client:
// X-Woca-Status carries the status, X-Woca-Headers the header map
// (base64 JSON), and the request body is the raw response stream.
func (e *Edge) handleRespond(w http.ResponseWriter, r *http.Request) {
	bridgeID := bridgeIDFromCtx(r.Context())
	q := e.queue(bridgeID)
	p := q.take(r.PathValue("id"))
	if p == nil || p.abandon.Load() {
		writeJSON(w, http.StatusGone, map[string]string{"error": "unknown or abandoned request"})
		return
	}
	status := http.StatusOK
	if v := r.Header.Get("X-Woca-Status"); v != "" {
		if code, err := strconv.Atoi(v); err == nil && code >= 100 && code <= 999 {
			status = code
		}
	}
	header := http.Header{}
	if v := r.Header.Get("X-Woca-Headers"); v != "" {
		if raw, err := base64.StdEncoding.DecodeString(v); err == nil {
			_ = json.Unmarshal(raw, &header)
		}
	}
	// Defense in depth: the relayed headers are machine-authenticated
	// bridge output, but the edge still refuses to forward framing
	// headers (the relay frames the response itself).
	for k := range header {
		if isHopHeader(k) || strings.EqualFold(k, "Content-Length") {
			header.Del(k)
		}
	}
	defer close(p.done)
	first := sync.OnceFunc(func() { close(p.firstByte) })
	for k, vs := range header {
		for _, v := range vs {
			p.w.Header().Add(k, v)
		}
	}
	// The edge is the public entry behind which a buffering proxy may
	// sit, so SSE answers get the anti-buffering marker here — the same
	// contract the personal relay enforces (design §6.3,
	// internal/relay/forward.go).
	if strings.HasPrefix(p.w.Header().Get("Content-Type"), "text/event-stream") {
		p.w.Header().Set("X-Accel-Buffering", "no")
	}
	p.w.WriteHeader(status)
	first()
	rc := http.NewResponseController(p.w)
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Body.Read(buf)
		if n > 0 {
			if _, werr := p.w.Write(buf[:n]); werr != nil {
				p.abandon.Store(true)
				return
			}
			first()
			_ = rc.Flush()
		}
		if err != nil {
			return
		}
	}
}
