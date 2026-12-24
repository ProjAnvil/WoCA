// forward.go is the relay's forwarding half: park an authenticated client
// request on its bridge (or an X-Woca-Peer group member) and stream the
// parked answer back to the client.

package relay

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// MaxClientBody is the client→bridge request body cap (design §6.3: 4
// MB, 413 beyond; streaming uploads are YAGNI).
const MaxClientBody = 4 << 20

// bridgeOfflineRetryAfter is the Retry-After hint when no bridge
// generation is online (design §9 error matrix).
const bridgeOfflineRetryAfter = 5

// peerHeader routes a tunneled request to a specific group member (the
// A2A peer directory's user id). Empty = the session's own bridge.
const peerHeader = "X-Woca-Peer"

// forward relays one authenticated client request through the parking
// plane to the bridge and streams its answer back (design §6.2/§6.3).
// An X-Woca-Peer header retargets the request at another member of the
// session's peer group (the A2A directory shape): the parked request
// lands in THAT member's queue. Same-group only — a key never reaches
// outside its trust domain.
func (rl *Relay) forward(w http.ResponseWriter, r *http.Request, sess Session) {
	targetKeyID := sess.KeyID
	if peer := r.Header.Get(peerHeader); peer != "" {
		t, err := rl.resolvePeer(r.Context(), sess, peer)
		if err != nil {
			WriteError(w, http.StatusForbidden, CodeUnauthorized, err.Error())
			return
		}
		targetKeyID = t
	}
	if !rl.gens.Online(targetKeyID) {
		w.Header().Set("Retry-After", strconv.Itoa(bridgeOfflineRetryAfter))
		WriteError(w, http.StatusServiceUnavailable, CodeBridgeOffline, "bridge offline")
		return
	}
	body, err := readCappedBody(w, r)
	if err != nil {
		WriteError(w, http.StatusRequestEntityTooLarge, CodeUnauthorized, "request body too large")
		return
	}
	headers := r.Header.Clone()
	// The relay's own session credentials mean nothing to the bridge and
	// must never cross the tunnel (design §6.4). The routing header served
	// its purpose here and dies with it.
	headers.Del("Cookie")
	headers.Del("Authorization")
	headers.Del(peerHeader)
	resp, done, failed, err := rl.park.Park(r.Context(), targetKeyID, ParkedRequest{
		ID:       newRequestID(),
		Method:   r.Method,
		Path:     r.URL.Path,
		Query:    r.URL.RawQuery,
		ClientIP: rl.auth.ClientIP(r),
		Headers:  headers,
		Body:     body,
	})
	if errors.Is(err, ErrQueueFull) {
		WriteError(w, http.StatusServiceUnavailable, CodeBridgeOffline, "bridge busy")
		return
	}
	if errors.Is(err, ErrRevoked) {
		// Parked when the key was revoked: the FailAll drain released the
		// wait without a response — carry the revoked signal to the
		// client (design §5.3) instead of letting net/http auto-emit a
		// bare 200. No headers have been written yet on this path.
		WriteError(w, http.StatusGone, CodeRevoked, "key revoked")
		return
	}
	if err != nil {
		// Client disconnect — nothing left to write.
		return
	}
	defer done()

	out := w.Header()
	for k, vs := range resp.Headers {
		for _, v := range vs {
			out.Add(k, v)
		}
	}
	eventStream := strings.HasPrefix(out.Get("Content-Type"), "text/event-stream")
	if eventStream {
		// Keep intermediary proxies from buffering the stream (design §6.3).
		out.Set("X-Accel-Buffering", "no")
	}
	w.WriteHeader(resp.Status)
	defer func() { _ = resp.Body.Close() }()
	flusher, _ := w.(http.Flusher)
	// Client disconnect mid-stream: closing the body unblocks Read so the
	// loop exits promptly instead of pinning the bridge's respond.
	stopWatch := context.AfterFunc(r.Context(), func() { _ = resp.Body.Close() })
	defer stopWatch()
	_ = streamChunks(w, flusher, resp.Body)
	// Revocation mid-stream: inject the revocation event before closing
	// (design §5.2). The frame MUST use the SPA's own vocabulary —
	// `event: auth_revoked` with {"code":"revoked"} — which is exactly
	// what web/src/api/streaming.ts:151-159 switches on (constant
	// EventAuthRevoked, internal/server/ssevents.go:23); any other event
	// name and the revoked notice never fires. failCause is
	// deterministic; read-error flavor is not.
	select {
	case cause := <-failed:
		if eventStream && errors.Is(cause, ErrRevoked) {
			_, _ = fmt.Fprint(w, "event: auth_revoked\ndata: {\"code\":\"revoked\"}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
	default:
	}
}

// streamChunks copies body to w, flushing after every chunk — no
// aggregation, no buffering (design §6.3).
func streamChunks(w http.ResponseWriter, flusher http.Flusher, body io.Reader) error {
	buf := make([]byte, 32<<10)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// readCappedBody enforces MaxClientBody (413 beyond, design §6.3).
func readCappedBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	defer func() { _ = r.Body.Close() }()
	return io.ReadAll(http.MaxBytesReader(w, r.Body, MaxClientBody))
}

// newRequestID mints a parked-request id (128-bit CSPRNG, base64url).
// resolvePeer maps a directory user id to a parkable key id, enforcing
// the same-group trust boundary. Self-targeting is always allowed.
func (rl *Relay) resolvePeer(ctx context.Context, sess Session, userID string) (int64, error) {
	target, err := rl.keys.KeyByUserID(ctx, userID)
	if err != nil {
		return 0, fmt.Errorf("unknown peer %q", userID)
	}
	if target.ID == sess.KeyID {
		return target.ID, nil
	}
	ownGroup, err := rl.keys.GroupOf(ctx, sess.KeyID)
	if err != nil || ownGroup == "" {
		return 0, fmt.Errorf("peer routing requires a group")
	}
	targetGroup, err := rl.keys.GroupOf(ctx, target.ID)
	if err != nil || targetGroup != ownGroup {
		return 0, fmt.Errorf("peer %q is not in your group", userID)
	}
	return target.ID, nil
}

func newRequestID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err) // crypto/rand failure is unrecoverable
	}
	return base64.RawURLEncoding.EncodeToString(raw[:])
}
