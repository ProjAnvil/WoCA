// gwclient.go is the bridge side of the entry-gateway channel (product
// design §2.3/§3.2): enrollment with a locally generated identity, opaque
// short-TTL access tokens with renewal, config pulls applied as the
// managed-settings overlay, and heartbeats. The pulled config is the
// cache: it lands in the settings database (encrypted secrets included)
// and keeps the bridge running when the gateway is unreachable — the
// status surfaces a STALE flag instead of clearing anything.

package bridge

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/settings"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
)

// Gateway cadences: poll/heartbeat interval, token renewal margin, and the
// STALE threshold (no successful pull for this long marks the config
// stale — the cache stays authoritative).
const (
	gwInterval    = 30 * time.Second
	gwRenewMargin = 30 * time.Minute
	gwStaleAfter  = 5 * time.Minute
)

// GatewayConfig pins the gateway endpoint and enrollment material.
type GatewayConfig struct {
	// URL is the edge access point base URL (the only control-plane
	// address the bridge ever holds, D5).
	URL string
	// EnrollmentToken is the one-time token from the control-plane console.
	EnrollmentToken string
	// StatePath persists the bridge identity + access token (0600) —
	// the file-based persistence (CLI flows); CloudAccess installs the
	// settings-database persistence instead (design §3.3).
	StatePath string
	// Persist overrides the file persistence when set.
	Persist StatePersist
	// Insecure skips TLS verification against the gateway — development
	// use only (self-signed gateways); the management page's
	// allow_insecure toggle declares the matching server posture.
	Insecure bool
	// PinSource supplies the pinned edge SPKI (TOFU, design §6.5): when
	// it returns a non-empty pin, a mismatching server certificate is a
	// hard failure.
	PinSource func() string
	// OnPin records the observed SPKI on the first verified handshake.
	OnPin func(pin string)
}

// StatePersist stores the bridge machine identity. The concrete shape is
// opaque on purpose: file-based (CLI) and settings-database (serve)
// persistences implement it.
type StatePersist interface {
	Load() (stateFile, error)
	Save(stateFile) error
}

// GatewayClient is the bridge's outbound channel to the control plane.
type GatewayClient struct {
	cfg GatewayConfig
	hc  *http.Client
	// logPtr holds the effective logger; WithLogger may swap it while the
	// Run loop is logging (construction happens before logging is wired).
	logPtr atomic.Pointer[zerolog.Logger]

	mu          sync.Mutex
	bridgeID    string
	access      string
	accessExp   int64
	privateKey  ed25519.PrivateKey
	lastPull    time.Time
	lastVersion string
	stale       bool

	// Apply installs a pulled config as the managed overlay.
	Apply func(settings map[string]string) error
	// Status snapshot for the status page.
	StatusFn func() json.RawMessage
	// OnEnrolled fires once after a successful enrollment (CloudAccess
	// consumes the one-time token key there).
	OnEnrolled func()
}

// PinnedTransport builds the shared edge transport: the dev posture may
// skip chain validation, but the TOFU pin — when one is on record — is
// enforced regardless (Insecure opts out of CA checks, not identity).
// Shared by the gateway channel and the tunnel so both hold the same
// trust in the edge.
func PinnedTransport(insecure bool, pinSource func() string, onPin func(string)) http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	tlsCfg := &tls.Config{InsecureSkipVerify: insecure} //nolint:gosec // explicit dev toggle
	if pinSource != nil {
		tlsCfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return nil
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].RawSubjectPublicKeyInfo)
			pin := hex.EncodeToString(sum[:])
			if pinned := pinSource(); pinned != "" {
				if pinned != pin {
					return fmt.Errorf("bridge: edge certificate pin mismatch (TOFU)")
				}
				return nil
			}
			if onPin != nil {
				onPin(pin)
			}
			return nil
		}
	}
	t.TLSClientConfig = tlsCfg
	return t
}

// NewGatewayClient builds the channel client.
func NewGatewayClient(cfg GatewayConfig, log zerolog.Logger) *GatewayClient {
	transport := http.DefaultTransport
	if cfg.Insecure || cfg.PinSource != nil {
		transport = PinnedTransport(cfg.Insecure, cfg.PinSource, cfg.OnPin)
	}
	g := &GatewayClient{cfg: cfg, hc: &http.Client{Timeout: 20 * time.Second, Transport: transport}}
	g.logPtr.Store(&log)
	return g
}

// WithLogger swaps the channel logger (the serve path installs its
// structured logger once available). Stored atomically: the Run loop and
// the serve wiring race otherwise.
func (g *GatewayClient) WithLogger(log zerolog.Logger) { g.logPtr.Store(&log) }

// logger returns the effective logger (Nop until installed).
func (g *GatewayClient) logger() zerolog.Logger {
	if p := g.logPtr.Load(); p != nil {
		return *p
	}
	return zerolog.Nop()
}

// hasPrivateKey reports whether a machine identity exists (locked read).
func (g *GatewayClient) hasPrivateKey() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.privateKey != nil
}

// id snapshots the enrolled bridge id (locked read).
func (g *GatewayClient) id() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.bridgeID
}

// SetAccessTokenForTest arms the machine token for handler-stub tests
// (production tokens arrive via enrollment).
func (g *GatewayClient) SetAccessTokenForTest(token string) {
	g.mu.Lock()
	g.access = token
	g.mu.Unlock()
}

// stateFile is the persisted identity shape.
type stateFile struct {
	BridgeID     string `json:"bridge_id"`
	PrivateKey   []byte `json:"private_key"`
	AccessToken  string `json:"access_token,omitempty"`
	AccessExpiry int64  `json:"access_expires_at,omitempty"`
}

func (g *GatewayClient) markStale(err error) {
	lg := g.logger()
	g.mu.Lock()
	g.stale = true
	g.mu.Unlock()
	lg.Warn().Err(err).Msg("bridge: config marked STALE (cache stays authoritative)")
}

// GatewayStatus is the status-page view of the channel.
type GatewayStatus struct {
	Enrolled    bool   `json:"enrolled"`
	BridgeID    string `json:"bridge_id,omitempty"`
	LastVersion string `json:"last_version,omitempty"`
	LastPullISO string `json:"last_pull,omitempty"`
	Stale       bool   `json:"stale"`
}

// Status snapshots the channel state.
func (g *GatewayClient) Status() GatewayStatus {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := GatewayStatus{
		Enrolled:    g.access != "",
		BridgeID:    g.bridgeID,
		LastVersion: g.lastVersion,
		Stale:       g.stale,
	}
	if !g.lastPull.IsZero() {
		st.LastPullISO = g.lastPull.Format(time.RFC3339)
	}
	return st
}

func (g *GatewayClient) enrolled() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.access != ""
}

// resume reloads a persisted state (identity + live access token).
func (g *GatewayClient) resume() error {
	st, err := g.loadState()
	if err != nil || st.BridgeID == "" {
		return err
	}
	g.mu.Lock()
	g.bridgeID = st.BridgeID
	g.privateKey = st.PrivateKey
	if time.Now().UnixMilli() < st.AccessExpiry {
		g.access = st.AccessToken
		g.accessExp = st.AccessExpiry
	}
	g.mu.Unlock()
	return nil
}

// CurrentToken exposes the live access token (the tunnel rides the same
// machine identity).
func (g *GatewayClient) CurrentToken() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.access
}

func (g *GatewayClient) loadState() (stateFile, error) {
	if g.cfg.Persist != nil {
		return g.cfg.Persist.Load()
	}
	var st stateFile
	data, err := os.ReadFile(g.cfg.StatePath)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, fmt.Errorf("bridge: gateway state: %w", err)
	}
	if len(st.PrivateKey) > 0 {
		if len(st.PrivateKey) != ed25519.PrivateKeySize {
			return stateFile{}, fmt.Errorf("bridge: gateway state: bad key size")
		}
		st.PrivateKey = ed25519.PrivateKey(st.PrivateKey)
	}
	return st, nil
}

func (g *GatewayClient) saveState() error {
	g.mu.Lock()
	st := stateFile{
		BridgeID:     g.bridgeID,
		PrivateKey:   []byte(g.privateKey),
		AccessToken:  g.access,
		AccessExpiry: g.accessExp,
	}
	g.mu.Unlock()
	if st.BridgeID == "" {
		return nil
	}
	if g.cfg.Persist != nil {
		return g.cfg.Persist.Save(st)
	}
	if err := os.MkdirAll(filepath.Dir(g.cfg.StatePath), 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(st)
	// 0600: the access token is a bearer secret bound to this machine.
	return os.WriteFile(g.cfg.StatePath, data, 0o600)
}

// ErrLayerViolation marks a config-plane push that tried to write
// bridge-local infrastructure keys: the two configuration layers never
// mix (§3.3), so the whole package is rejected and audited rather than
// partially applied.
var ErrLayerViolation = errors.New("bridge: config plane pushed infrastructure keys (layer violation)")

// applyManaged converts a pulled key/value map into the managed overlay.
// Infrastructure keys (the bridge-local edge.* layer) reject the package
// up front; unknown-but-innocuous keys are stripped with a warning —
// single-field isolation, §3.2.
func applyManaged(st *settingsstore.Store, kv map[string]string) error {
	for k := range kv {
		if strings.HasPrefix(k, "edge.") {
			return fmt.Errorf("%w: %s", ErrLayerViolation, k)
		}
	}
	// Operator-delivered skills & MCP materialize as files under the
	// managed root (the lowest merge layer; the user's own config wins).
	// Removals propagate too: the delivered set is the full inventory, so
	// entries no longer present disappear on the next apply.
	if raw, ok := kv["managed-skills"]; ok {
		if err := materializeManagedSkills(raw); err != nil {
			return fmt.Errorf("bridge: managed skills: %w", err)
		}
		delete(kv, "managed-skills")
	}
	if raw, ok := kv["managed-mcp"]; ok {
		if err := materializeManagedMCP(raw); err != nil {
			return fmt.Errorf("bridge: managed mcp: %w", err)
		}
		delete(kv, "managed-mcp")
	}
	cfg := settings.Settings{}
	// The managed vocabulary: present-but-empty values are legitimate
	// (an unconfigured domain stays unconfigured) — membership, not
	// usage, decides what counts as unknown below.
	known := map[string]bool{}
	set := func(key string, apply func(v string)) {
		known[key] = true
		if v, ok := kv[key]; ok && strings.TrimSpace(v) != "" {
			apply(v)
		}
	}
	set("provider", func(v string) { cfg.Provider = v })
	set("model", func(v string) { cfg.Model = v })
	set("anthropic-base-url", func(v string) { cfg.AnthropicBaseURL = v })
	set("openai-base-url", func(v string) { cfg.OpenAIBaseURL = v })
	set("checkpoint-backend", func(v string) { cfg.CheckpointBackend = v })
	set("memory-engine", func(v string) { cfg.MemoryEngine = v })
	set("model-whitelist", func(v string) { cfg.ModelWhitelist = v })
	set("max-tokens", func(v string) { _, _ = fmt.Sscanf(v, "%d", &cfg.MaxTokens) })
	// Private-cloud storage/memory wiring (§3 storage domain): the split
	// postgres coordinates and the remote ladyM endpoint ride the overlay;
	// the passwords ride the encrypted secret store. Without them a
	// "backend: postgres / engine: remote" delivery leaves the bridge with
	// nowhere to connect and every run degrades to local state.
	set("checkpoint-pg-host", func(v string) { cfg.CheckpointPGHost = v })
	set("checkpoint-pg-port", func(v string) { cfg.CheckpointPGPort = v })
	set("checkpoint-pg-db", func(v string) { cfg.CheckpointPGDB = v })
	set("checkpoint-pg-user", func(v string) { cfg.CheckpointPGUser = v })
	set("ladym-endpoint", func(v string) { cfg.LadyMEndpoint = v })
	set("ladym-api-username", func(v string) { cfg.LadyMAPIUsername = v })
	// The enterprise plugin set: a JSON array pinning the enabled
	// built-ins (absent = user-managed; an org can pin a minimum set, not
	// force plugins off — see managedState.applyOverlay).
	set("builtin-plugins", func(v string) {
		var list []string
		if err := json.Unmarshal([]byte(v), &list); err == nil {
			cfg.BuiltinPlugins = list
		}
	})
	// The subagent concurrency cap (graph-native HITL D12): a plain int
	// under the settings key spelling; agent assembly reads it from the
	// overlaid settings store.
	set("subagents.max-concurrent", func(v string) {
		_, _ = fmt.Sscanf(v, "%d", &cfg.SubagentsMaxConcurrent)
	})
	// The Langfuse observability plugin (enterprise-owned: the console
	// enables it; the secret rides ManagedSecretKeys into the encrypted
	// store, never the overlay struct).
	set("langfuse-enabled", func(v string) {
		if b, err := settings.ParseBool(v); err == nil {
			cfg.LangfuseEnabled = b
		}
	})
	// Idle SCV code indexing: the console pins the driver on managed
	// machines (the bool overlays only "on", like the Langfuse switch).
	set("scv-idle-index", func(v string) {
		if b, err := settings.ParseBool(v); err == nil && b {
			cfg.ScvIdleIndex = true
		}
	})
	set("scv-idle-delay", func(v string) { _, _ = fmt.Sscanf(v, "%d", &cfg.ScvIdleDelay) })
	set("scv-bin", func(v string) { cfg.ScvBin = v })
	set("scv-home", func(v string) { cfg.ScvHome = v })
	set("langfuse-base-url", func(v string) { cfg.LangfuseBaseURL = v })
	set("langfuse-public-key", func(v string) { cfg.LangfusePublicKey = v })
	// Interactive apps: apps-enabled pins BOTH values (the operator's off
	// switch is the point of the key) — the raw pair rides the pinned-bool
	// mechanism because the overlay struct cannot express a managed false.
	// apps-max-bytes is a plain int overlay.
	pinned := map[string]bool{}
	set("apps-enabled", func(v string) {
		if b, err := settings.ParseBool(v); err == nil {
			cfg.AppsEnabled = b
			pinned[settings.KeyAppsEnabled] = b
		}
	})
	set("apps-max-bytes", func(v string) { _, _ = fmt.Sscanf(v, "%d", &cfg.AppsMaxBytes) })
	st.SetManagedPinned(cfg, pinned)
	// Provider API keys are secrets: they land in the encrypted store,
	// never in the overlay struct (R4 — they do not travel past the
	// bridge's server process).
	for key, secret := range settings.ManagedSecretKeys {
		known[key] = true
		if v := strings.TrimSpace(kv[key]); v != "" {
			if err := st.SetSecret(secret, v); err != nil {
				return fmt.Errorf("bridge: managed secret %s: %w", key, err)
			}
		}
	}
	var unknown []string
	for k := range kv {
		if !known[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("bridge: dropped non-managed keys: %v", unknown)
	}
	return nil
}

// managedRootPath mirrors agentbuild.ManagedRoot (that package stays
// vocabulary-free; this local copy keeps the seam).
func managedRootPath() string {
	if h := os.Getenv("WOCA_HOME"); h != "" {
		return filepath.Join(h, "managed")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".woca", "managed")
}

// materializeManagedSkills writes the delivered SKILL.md set (frontmatter
// name+description + body) and prunes delivered skills no longer present.
// Delivered set == full inventory: a skill the operator deleted vanishes
// here; a same-name user/workspace skill is untouched (different roots).
func materializeManagedSkills(raw string) error {
	var list []struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Body        string `json:"body"`
	}
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		// Bad delivery: keep the previous materialized set entirely
		// (§3.2 — a broken package never wipes local state).
		return nil
	}
	root := managedRootPath()
	if root == "" {
		return nil
	}
	dir := filepath.Join(root, "skills")
	if len(list) == 0 {
		return os.RemoveAll(dir)
	}
	want := map[string]bool{}
	for _, sk := range list {
		name := filepath.Base(sk.Name)
		if name == "" || name == "." || strings.ContainsAny(name, "/\\") {
			continue
		}
		skillDir := filepath.Join(dir, name)
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			return err
		}
		var b strings.Builder
		b.WriteString("---\nname: " + name + "\n")
		if sk.Description != "" {
			b.WriteString("description: " + strings.ReplaceAll(sk.Description, "\n", " ") + "\n")
		}
		b.WriteString("---\n\n")
		b.WriteString(sk.Body)
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(b.String()), 0o644); err != nil {
			return err
		}
		want[name] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if e.IsDir() && !want[e.Name()] {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
	return nil
}

// materializeManagedMCP writes the delivered MCP specs as the managed
// root's mcp.json (claudeenv.LoadMCPConfig shape: {"mcpServers":{...}} is
// the import format; the layered merger consumes name=spec strings, so
// the config-plane grammar stores plain specs and this writes the
// simplest carrier the loader understands).
func materializeManagedMCP(raw string) error {
	var specs []string
	if err := json.Unmarshal([]byte(raw), &specs); err != nil {
		return nil // §3.2: keep the previous set on a bad delivery
	}
	root := managedRootPath()
	if root == "" {
		return nil
	}
	if len(specs) == 0 {
		_ = os.Remove(filepath.Join(root, "mcp.json"))
		return nil
	}
	doc := map[string]any{"mcpServers": map[string]any{}}
	servers := doc["mcpServers"].(map[string]any)
	for _, spec := range specs {
		name, rest, ok := strings.Cut(spec, "=")
		if !ok {
			continue
		}
		rest = strings.TrimSpace(rest)
		if strings.HasPrefix(rest, "http://") || strings.HasPrefix(rest, "https://") {
			servers[name] = map[string]any{"type": "http", "url": rest}
		} else {
			// A command spec: run via sh -c (the merger's grammar).
			servers[name] = map[string]any{"type": "stdio", "command": "sh", "args": []string{"-c", rest}}
		}
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	out, _ := json.MarshalIndent(doc, "", "  ")
	return os.WriteFile(filepath.Join(root, "mcp.json"), out, 0o644)
}

// AccessToken returns the current machine token ("" before enrollment or
// after revocation). The serve wiring feeds it to the observability
// exporter — the /gw/obs push authenticates with the same enrolled
// identity as every other machine-channel call.
func (g *GatewayClient) AccessToken() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.access
}
