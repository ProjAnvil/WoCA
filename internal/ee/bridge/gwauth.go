// gwauth.go is the gateway client's core-facing surface: core sessions
// (login/introspect/logout over the machine identity) and the model
// catalog fetch/verify the config plane serves downstream.

package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/projanvil/woca/internal/platform/authn"
)

// CoreSession is the identity the private core returns for a login or
// introspection (product design v1.8 §2.1/§2.7): the bridge holds no
// user credentials — this is a validation RESULT, never key material.
type CoreSession struct {
	Token     string `json:"token,omitempty"`
	KeyPrefix string `json:"key_prefix"`
	TenantID  string `json:"tenant_id"`
	UserID    string `json:"user_id"`
	Remark    string `json:"remark"`
	Role      string `json:"role"`
	ExpiresAt int64  `json:"expires_at"`
	// Revoked marks an introspection failure with the enumerated code
	// (the client contract the 401 body and SSE close event carry).
	Revoked bool `json:"revoked,omitempty"`
	// Code carries the core's enumerated failure code on a refused login.
	Code string `json:"code,omitempty"`
}

// AuthLogin forwards a user login to the private core over the machine
// channel (scenario three, §2.7): the core validates the woca_ key and
// issues the opaque session; the bridge never sees key material beyond
// this one forwarding hop. A transport failure is ErrCoreUnreachable —
// the caller fails closed for new logins.
var ErrCoreUnreachable = errors.New("bridge: private core unreachable")

// ErrCoreLoginRevoked marks a login refused with the enumerated revoked
// code (the client contract the 401 body carries, preserved across the
// forwarding hop).
var ErrCoreLoginRevoked = errors.New("bridge: core login refused: revoked")

func (g *GatewayClient) AuthLogin(ctx context.Context, apiKey string) (CoreSession, error) {
	var out CoreSession
	status, err := g.authPOST(ctx, "/gw/auth/login", map[string]string{"api_key": apiKey}, &out)
	if err != nil {
		if status == http.StatusUnauthorized {
			if out.Code == "revoked" {
				return CoreSession{}, ErrCoreLoginRevoked
			}
			return CoreSession{}, authn.ErrUnauthenticated
		}
		return CoreSession{}, err
	}
	if out.Token == "" {
		return CoreSession{}, fmt.Errorf("bridge: core login returned no session")
	}
	return out, nil
}

// AuthLogout revokes the session at the core (the authority — the
// bridge's local copy dies either way).
func (g *GatewayClient) AuthLogout(ctx context.Context, token string) error {
	var out map[string]any
	_, err := g.authPOST(ctx, "/gw/auth/logout", map[string]string{"token": token}, &out)
	return err
}

// AuthIntrospect validates a session token against the private core
// (RFC 7662-shaped). An inactive result is NOT an error: Revoked says
// which failure code applies; only transport failures return
// ErrCoreUnreachable (the caller's grace decision point).
func (g *GatewayClient) AuthIntrospect(ctx context.Context, token string) (CoreSession, error) {
	var resp struct {
		Active    bool        `json:"active"`
		Code      string      `json:"code"`
		Session   CoreSession `json:"-"`
		KeyPrefix string      `json:"key_prefix"`
		TenantID  string      `json:"tenant_id"`
		UserID    string      `json:"user_id"`
		Remark    string      `json:"remark"`
		Role      string      `json:"role"`
		ExpiresAt int64       `json:"expires_at"`
	}
	if _, err := g.authPOST(ctx, "/gw/auth/introspect", map[string]string{"token": token}, &resp); err != nil {
		return CoreSession{}, err
	}
	if !resp.Active {
		return CoreSession{Revoked: resp.Code == "revoked"}, nil
	}
	return CoreSession{
		KeyPrefix: resp.KeyPrefix, TenantID: resp.TenantID, UserID: resp.UserID,
		Remark: resp.Remark, Role: resp.Role, ExpiresAt: resp.ExpiresAt,
	}, nil
}

// authPOST posts JSON to a core-internal auth route with the machine
// token; non-2xx answers are protocol errors, transport errors are
// ErrCoreUnreachable.
func (g *GatewayClient) authPOST(ctx context.Context, path string, body any, out any) (int, error) {
	g.mu.Lock()
	token := g.access
	g.mu.Unlock()
	if token == "" {
		return 0, fmt.Errorf("bridge: gateway channel not enrolled")
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.cfg.URL+path, bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := g.hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%w: %s", ErrCoreUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		// Decode the failure body too: the enumerated code is the client
		// contract (revoked) and must survive the hop.
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(out)
		return resp.StatusCode, fmt.Errorf("bridge: core auth %s: status %d", path, resp.StatusCode)
	}
	return resp.StatusCode, json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(out)
}

// FetchedPreset is one catalog entry the config plane serves to bridges
// (§16 pull model: the list never carries credentials — the API key
// arrives only inside the verify authorization).
type FetchedPreset struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Provider    string  `json:"provider"`
	Model       string  `json:"model"`
	MaxTokens   int64   `json:"max_tokens"`
	Temperature float64 `json:"temperature"`
	BaseURL     string  `json:"base_url"`
	// APIKey is set only on a successful verify (the credential rides
	// the machine-authenticated channel; never a client surface).
	APIKey    string `json:"api_key,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

// FetchModels pulls the operator-authored model catalog from the config
// plane (the bridge's selection surface is exactly this list — empty
// means the deployment offers no models and the frontend must refuse to
// send).
func (g *GatewayClient) FetchModels(ctx context.Context) ([]FetchedPreset, error) {
	g.mu.Lock()
	token := g.access
	g.mu.Unlock()
	if token == "" {
		return nil, fmt.Errorf("bridge: gateway channel not enrolled")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.cfg.URL+"/gw/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := g.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrCoreUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("bridge: fetch models: status %d", resp.StatusCode)
	}
	var out []FetchedPreset
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// VerifyModel asks the config plane to authorize the preferred model
// (preset id, or the provider+model pair): a verified model returns the
// full preset including its API key; an unknown model is an error and
// the run must be refused (product ruling — the catalog authority
// decides).
func (g *GatewayClient) VerifyModel(ctx context.Context, id, provider, model string) (FetchedPreset, error) {
	var out FetchedPreset
	status, err := g.authPOST(ctx, "/gw/models/verify", map[string]string{"id": id, "provider": provider, "model": model}, &out)
	if err != nil {
		if status == http.StatusNotFound {
			return FetchedPreset{}, ErrUnknownModel
		}
		return FetchedPreset{}, err
	}
	return out, nil
}

// ErrUnknownModel marks a preferred model the catalog authority refused.
var ErrUnknownModel = errors.New("bridge: unknown model (not in the operator catalog)")
