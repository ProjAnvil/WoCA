// gwenroll.go runs the gateway enrollment flows: Enroll (the bridge
// claims its machine identity with an enrollment token) and
// RequestEnrollment (the pending-approval path — publish a fingerprint,
// wait for the operator's console approval).

package bridge

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/projanvil/woca/internal/platform/machineid"
)

// Enroll registers this bridge with the gateway: a local Ed25519 identity
// is generated once (the private key never leaves the device) and the
// one-time enrollment token is exchanged for bridge id + access token.
func (g *GatewayClient) Enroll(ctx context.Context, enrollmentToken string) error {
	if !machineid.ValidEnrollment(enrollmentToken) {
		return fmt.Errorf("bridge: invalid enrollment token shape")
	}
	st, err := g.loadState()
	if err != nil {
		return err
	}
	priv := ed25519.PrivateKey(st.PrivateKey)
	if priv == nil {
		if priv, err = machineid.GenerateIdentity(); err != nil {
			return err
		}
	}
	pub, err := machineid.PublicKeyPEM(priv.Public().(ed25519.PublicKey))
	if err != nil {
		return err
	}
	// k3s-mode tokens carry the edge's SPKI pin (design §2.3): seed it
	// before the first dial so the enrollment handshake itself verifies
	// the edge — the one-time credential never travels to a lookalike.
	// A pin that contradicts the one already on record is a hard reject.
	base, tokenPin := machineid.SplitEnrollment(enrollmentToken)
	if tokenPin != "" {
		if g.cfg.PinSource != nil {
			if existing := g.cfg.PinSource(); existing != "" && existing != tokenPin {
				return fmt.Errorf("bridge: enrollment token pins a different edge certificate (refusing)")
			}
		}
		if g.cfg.OnPin != nil {
			g.cfg.OnPin(tokenPin)
		}
	}
	body, _ := json.Marshal(map[string]any{
		"enrollment_token": base,
		"public_key":       pub,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.cfg.URL+"/gw/enroll", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.hc.Do(req)
	if err != nil {
		return fmt.Errorf("bridge: enroll: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("bridge: enroll: gateway returned %d", resp.StatusCode)
	}
	var out struct {
		BridgeID     string `json:"bridge_id"`
		AccessToken  string `json:"access_token"`
		AccessExpiry int64  `json:"access_expires_at"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&out); err != nil {
		return err
	}
	g.mu.Lock()
	g.bridgeID = out.BridgeID
	g.access = out.AccessToken
	g.accessExp = out.AccessExpiry
	g.privateKey = priv
	g.mu.Unlock()
	if err := g.saveState(); err != nil {
		return err
	}
	// Spend the one-time token only once the identity is durably saved:
	// the server already consumed it, so losing it before persistence
	// would leave the bridge unenrollable without a fresh token.
	if g.OnEnrolled != nil {
		g.OnEnrolled()
	}
	return nil
}

// RequestEnrollment runs the worker-led flow (product design §2.3 alternative):
// register this machine's key, print the fingerprint for the
// administrator, then poll until the console approves — no token pasting.
func (g *GatewayClient) RequestEnrollment(ctx context.Context, onFingerprint func(fp string)) error {
	if !g.hasPrivateKey() {
		if err := g.resume(); err != nil || !g.hasPrivateKey() {
			priv, err := machineid.GenerateIdentity()
			if err != nil {
				return err
			}
			g.mu.Lock()
			g.privateKey = priv
			g.mu.Unlock()
			if err := g.saveState(); err != nil {
				return err
			}
		}
	}
	g.mu.Lock()
	priv := g.privateKey
	g.mu.Unlock()
	pub, err := machineid.PublicKeyPEM(priv.Public().(ed25519.PublicKey))
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{"public_key": pub})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.cfg.URL+"/gw/enroll-request", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.hc.Do(req)
	if err != nil {
		return fmt.Errorf("bridge: enrollment request: %w", err)
	}
	var out struct {
		Fingerprint string `json:"fingerprint"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&out)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted || out.Fingerprint == "" {
		return fmt.Errorf("bridge: enrollment request: gateway returned %d", resp.StatusCode)
	}
	if onFingerprint != nil {
		onFingerprint(out.Fingerprint)
	}
	// Poll for the console approval until ctx ends.
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		req2, err := http.NewRequestWithContext(ctx, http.MethodGet,
			g.cfg.URL+"/gw/enroll-status?fingerprint="+out.Fingerprint, nil)
		if err != nil {
			return err
		}
		resp2, err := g.hc.Do(req2)
		if err != nil {
			return err
		}
		if resp2.StatusCode == http.StatusOK {
			var approved struct {
				EnrollmentToken string `json:"enrollment_token"`
			}
			_ = json.NewDecoder(io.LimitReader(resp2.Body, 4<<10)).Decode(&approved)
			_ = resp2.Body.Close()
			return g.Enroll(ctx, approved.EnrollmentToken)
		}
		_ = resp2.Body.Close()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}
