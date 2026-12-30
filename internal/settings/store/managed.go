// managed.go is the managed-settings overlay: which fields the enterprise
// config plane owns, how the overlay applies on read, and the
// write-refusal check that keeps console edits inside unmanaged keys.
package store

import (
	"fmt"
	"slices"
	"sync"

	"github.com/projanvil/woca/engine/settings"
)

type managedState struct {
	mu      sync.Mutex
	overlay *settings.Settings
	// pinnedBools carries the config plane's explicit bool pins (Key*
	// constants): a managed false cannot ride the struct (its zero value is
	// indistinguishable from "not managed"), so SetManagedPinned delivers
	// the keys the operator actually pinned, both values.
	pinnedBools map[string]bool
}

// applyOverlay merges the overlay onto db-loaded settings (overlay wins).
func (m *managedState) applyOverlay(out *settings.Settings) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.overlay == nil {
		return
	}
	o := m.overlay
	if o.Provider != "" {
		out.Provider = o.Provider
	}
	if o.Model != "" {
		out.Model = o.Model
	}
	if o.MaxTokens != 0 {
		out.MaxTokens = o.MaxTokens
	}
	if o.Temperature != 0 {
		out.Temperature = o.Temperature
	}
	if o.AnthropicBaseURL != "" {
		out.AnthropicBaseURL = o.AnthropicBaseURL
	}
	if o.OpenAIBaseURL != "" {
		out.OpenAIBaseURL = o.OpenAIBaseURL
	}
	if o.CheckpointBackend != "" {
		out.CheckpointBackend = o.CheckpointBackend
	}
	if o.CheckpointDir != "" {
		out.CheckpointDir = o.CheckpointDir
	}
	if o.OutputStyle != "" {
		out.OutputStyle = o.OutputStyle
	}
	if o.MemoryEngine != "" {
		out.MemoryEngine = o.MemoryEngine
	}
	if o.ModelWhitelist != "" {
		out.ModelWhitelist = o.ModelWhitelist
	}
	if o.LadyMDBPath != "" {
		out.LadyMDBPath = o.LadyMDBPath
	}
	if o.LadyMEmbedding != "" {
		out.LadyMEmbedding = o.LadyMEmbedding
	}
	if o.LadyMEmbeddingModel != "" {
		out.LadyMEmbeddingModel = o.LadyMEmbeddingModel
	}
	if o.LadyMEmbeddingBaseURL != "" {
		out.LadyMEmbeddingBaseURL = o.LadyMEmbeddingBaseURL
	}
	if o.LadyMLLM != "" {
		out.LadyMLLM = o.LadyMLLM
	}
	if o.LadyMTopK != 0 {
		out.LadyMTopK = o.LadyMTopK
	}
	if o.LadyMSystem2Interval != 0 {
		out.LadyMSystem2Interval = o.LadyMSystem2Interval
	}
	// Subagent concurrency cap (D12): console-managed in enterprise — the
	// config pack delivers it; zero means "not managed".
	if o.SubagentsMaxConcurrent != 0 {
		out.SubagentsMaxConcurrent = o.SubagentsMaxConcurrent
	}
	// Private-cloud storage/memory wiring (product §3 storage domain): the
	// config plane delivers the per-subsystem postgres coordinates and the
	// remote ladyM endpoint so bridges checkpoint and remember against the
	// organization's infrastructure — never a local file the user picked.
	if o.CheckpointPGHost != "" {
		out.CheckpointPGHost = o.CheckpointPGHost
		out.CheckpointPGPort = o.CheckpointPGPort
		out.CheckpointPGDB = o.CheckpointPGDB
		out.CheckpointPGUser = o.CheckpointPGUser
	}
	if o.LadyMEndpoint != "" {
		out.LadyMEndpoint = o.LadyMEndpoint
	}
	if o.LadyMAPIUsername != "" {
		out.LadyMAPIUsername = o.LadyMAPIUsername
	}
	// BuiltinPlugins rides the overlay as the enterprise plugin set: an
	// empty/absent list means "not managed" (same zero-value constraint as
	// the bool fields above), so an org cannot force plugins OFF via the
	// overlay — only pin a minimum set. Passwords stay secrets (the
	// encrypted store), never overlay fields.
	if len(o.BuiltinPlugins) > 0 {
		out.BuiltinPlugins = o.BuiltinPlugins
	}
	// Bool fields (LadyMAutoRetain, LadyMSystem2 — like DebugLog) cannot be
	// overlay-managed: false == unset, so a managed "false" is indistinguishable
	// from an unmanaged field and therefore cannot be locked either.
	// Langfuse (the observability plugin, console-owned on bridges): same
	// only-true semantics as BuiltinPlugins — the console can enable and
	// configure it, not force it off on devices that configured it locally.
	if o.LangfuseEnabled {
		out.LangfuseEnabled = true
	}
	// Idle SCV code indexing: the bool pins only "on" (same zero-value
	// constraint as LangfuseEnabled); the delay and the paths overlay
	// when set.
	if o.ScvIdleIndex {
		out.ScvIdleIndex = true
	}
	// Pinned bools (apps-enabled is the first): the explicit pin applies
	// both values — the operator's off switch must survive the struct's
	// zero-value. Unpinned bools keep the only-true semantics above.
	if v, ok := m.pinnedBools[settings.KeyAppsEnabled]; ok {
		out.AppsEnabled = v
	}
	// The app size cap is a plain int overlay (zero never survives
	// Normalize, so the zero-value ambiguity does not arise).
	if o.AppsMaxBytes != 0 {
		out.AppsMaxBytes = o.AppsMaxBytes
	}
	if o.ScvIdleDelay != 0 {
		out.ScvIdleDelay = o.ScvIdleDelay
	}
	if o.ScvBin != "" {
		out.ScvBin = o.ScvBin
	}
	if o.ScvHome != "" {
		out.ScvHome = o.ScvHome
	}
	if o.LangfuseBaseURL != "" {
		out.LangfuseBaseURL = o.LangfuseBaseURL
	}
	if o.LangfusePublicKey != "" {
		out.LangfusePublicKey = o.LangfusePublicKey
	}
	// Web search: the provider list rides the overlay as the enterprise
	// default chain. Same zero-value constraint as BuiltinPlugins — an empty
	// list means "not managed", so an org can pin a set but not force an
	// empty one. The custom endpoint's bearer key is a secret and travels
	// through the managed-secrets channel instead.
	if len(o.SearchProviders) > 0 {
		out.SearchProviders = o.SearchProviders
	}
	if o.SearchSearXNGEndpoint != "" {
		out.SearchSearXNGEndpoint = o.SearchSearXNGEndpoint
	}
	if o.SearchCustomEndpoint != "" {
		out.SearchCustomEndpoint = o.SearchCustomEndpoint
	}
	if len(o.SearchAllowedDomains) > 0 {
		out.SearchAllowedDomains = o.SearchAllowedDomains
	}
	if len(o.SearchDeniedDomains) > 0 {
		out.SearchDeniedDomains = o.SearchDeniedDomains
	}
}

// lockedFields lists the setting keys the overlay currently manages. The
// settings API surfaces them so the frontend can render read-only fields
// with their source (product design §3.1: source = "managed", locked).
func (m *managedState) lockedFields() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.overlay == nil {
		return nil
	}
	o := m.overlay
	var out []string
	add := func(key, v string) {
		if v != "" {
			out = append(out, key)
		}
	}
	// The canonical key spelling is the Key* constant vocabulary (the
	// settings.Apply CLI surface) — one spelling everywhere, never a mix.
	add(settings.KeyProvider, o.Provider)
	add(settings.KeyModel, o.Model)
	add(settings.KeyAnthropicBaseURL, o.AnthropicBaseURL)
	add(settings.KeyOpenAIBaseURL, o.OpenAIBaseURL)
	add(settings.KeyCheckpoint, o.CheckpointBackend)
	add(settings.KeyCheckpointDir, o.CheckpointDir)
	add(settings.KeyOutputStyle, o.OutputStyle)
	add(settings.KeyMemoryEngine, o.MemoryEngine)
	add(settings.KeyModelWhitelist, o.ModelWhitelist)
	add(settings.KeyCheckpointPGHost, o.CheckpointPGHost)
	add(settings.KeyLadyMEndpoint, o.LadyMEndpoint)
	add(settings.KeyLadyMAPIUsername, o.LadyMAPIUsername)
	if len(o.BuiltinPlugins) > 0 {
		out = append(out, settings.KeyBuiltinPlugins)
	}
	if o.LangfuseEnabled {
		out = append(out, settings.KeyLangfuseEnabled)
	}
	add(settings.KeyLangfuseBaseURL, o.LangfuseBaseURL)
	add(settings.KeyLangfusePublicKey, o.LangfusePublicKey)
	if len(o.SearchProviders) > 0 {
		out = append(out, settings.KeySearchProviders)
	}
	add(settings.KeySearchSearXNGEndpoint, o.SearchSearXNGEndpoint)
	add(settings.KeySearchCustomEndpoint, o.SearchCustomEndpoint)
	if len(o.SearchAllowedDomains) > 0 {
		out = append(out, settings.KeySearchAllowedDomains)
	}
	if len(o.SearchDeniedDomains) > 0 {
		out = append(out, settings.KeySearchDeniedDomains)
	}
	if o.MaxTokens != 0 {
		out = append(out, settings.KeyMaxTokens)
	}
	if o.Temperature != 0 {
		out = append(out, settings.KeyTemperature)
	}
	if o.SubagentsMaxConcurrent != 0 {
		out = append(out, settings.KeySubagentsMaxConcurrent)
	}
	if o.ScvIdleIndex {
		out = append(out, settings.KeyScvIdleIndex)
	}
	if o.ScvIdleDelay != 0 {
		out = append(out, settings.KeyScvIdleDelay)
	}
	add(settings.KeyScvBin, o.ScvBin)
	add(settings.KeyScvHome, o.ScvHome)
	// Pinned bools are locked at both values (see applyOverlay).
	if _, ok := m.pinnedBools[settings.KeyAppsEnabled]; ok {
		out = append(out, settings.KeyAppsEnabled)
	}
	if o.AppsMaxBytes != 0 {
		out = append(out, settings.KeyAppsMaxBytes)
	}
	return out
}

// checkWritable rejects saves that would change a locked field.
func (m *managedState) checkWritable(cfg settings.Settings) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.overlay == nil {
		return nil
	}
	o := m.overlay
	checks := []struct {
		key     string
		managed string
		desired string
	}{
		{settings.KeyProvider, o.Provider, cfg.Provider},
		{settings.KeyModel, o.Model, cfg.Model},
		{settings.KeyAnthropicBaseURL, o.AnthropicBaseURL, cfg.AnthropicBaseURL},
		{settings.KeyOpenAIBaseURL, o.OpenAIBaseURL, cfg.OpenAIBaseURL},
		{settings.KeyCheckpoint, o.CheckpointBackend, cfg.CheckpointBackend},
		{settings.KeyCheckpointDir, o.CheckpointDir, cfg.CheckpointDir},
		{settings.KeyOutputStyle, o.OutputStyle, cfg.OutputStyle},
		{settings.KeyMemoryEngine, o.MemoryEngine, cfg.MemoryEngine},
		{settings.KeyModelWhitelist, o.ModelWhitelist, cfg.ModelWhitelist},
		{settings.KeyCheckpointPGHost, o.CheckpointPGHost, cfg.CheckpointPGHost},
		{settings.KeyLadyMEndpoint, o.LadyMEndpoint, cfg.LadyMEndpoint},
		{settings.KeyLadyMAPIUsername, o.LadyMAPIUsername, cfg.LadyMAPIUsername},
		{"ladym_db_path", o.LadyMDBPath, cfg.LadyMDBPath},
		{"ladym_embedding", o.LadyMEmbedding, cfg.LadyMEmbedding},
		{"ladym_embedding_model", o.LadyMEmbeddingModel, cfg.LadyMEmbeddingModel},
		{"ladym_embedding_base_url", o.LadyMEmbeddingBaseURL, cfg.LadyMEmbeddingBaseURL},
		{"ladym_llm", o.LadyMLLM, cfg.LadyMLLM},
		{settings.KeyLangfuseBaseURL, o.LangfuseBaseURL, cfg.LangfuseBaseURL},
		{settings.KeyLangfusePublicKey, o.LangfusePublicKey, cfg.LangfusePublicKey},
		{settings.KeySearchSearXNGEndpoint, o.SearchSearXNGEndpoint, cfg.SearchSearXNGEndpoint},
		{settings.KeySearchCustomEndpoint, o.SearchCustomEndpoint, cfg.SearchCustomEndpoint},
		{settings.KeyScvBin, o.ScvBin, cfg.ScvBin},
		{settings.KeyScvHome, o.ScvHome, cfg.ScvHome},
	}
	for _, c := range checks {
		if c.managed == "" {
			continue // not managed
		}
		if c.desired != "" && c.desired != c.managed {
			return fmt.Errorf("%w: %s is managed and locked (set to %s)", settings.ErrManagedLocked, c.key, c.managed)
		}
	}
	if o.MaxTokens != 0 && cfg.MaxTokens != 0 && cfg.MaxTokens != o.MaxTokens {
		return fmt.Errorf("%w: max_tokens (set to %d)", settings.ErrManagedLocked, o.MaxTokens)
	}
	if o.Temperature != 0 && cfg.Temperature != 0 && cfg.Temperature != o.Temperature {
		return fmt.Errorf("%w: temperature (set to %v)", settings.ErrManagedLocked, o.Temperature)
	}
	if o.LadyMTopK != 0 && cfg.LadyMTopK != 0 && cfg.LadyMTopK != o.LadyMTopK {
		return fmt.Errorf("%w: ladym_topk (set to %d)", settings.ErrManagedLocked, o.LadyMTopK)
	}
	if o.LadyMSystem2Interval != 0 && cfg.LadyMSystem2Interval != 0 && cfg.LadyMSystem2Interval != o.LadyMSystem2Interval {
		return fmt.Errorf("%w: ladym_system2_interval (set to %d)", settings.ErrManagedLocked, o.LadyMSystem2Interval)
	}
	if o.SubagentsMaxConcurrent != 0 && cfg.SubagentsMaxConcurrent != 0 && cfg.SubagentsMaxConcurrent != o.SubagentsMaxConcurrent {
		return fmt.Errorf("%w: subagents.max-concurrent (set to %d)", settings.ErrManagedLocked, o.SubagentsMaxConcurrent)
	}
	if len(o.BuiltinPlugins) > 0 && len(cfg.BuiltinPlugins) > 0 && !slices.Equal(o.BuiltinPlugins, cfg.BuiltinPlugins) {
		return fmt.Errorf("%w: builtin-plugins (set to %v)", settings.ErrManagedLocked, o.BuiltinPlugins)
	}
	if len(o.SearchProviders) > 0 && len(cfg.SearchProviders) > 0 && !slices.Equal(o.SearchProviders, cfg.SearchProviders) {
		return fmt.Errorf("%w: search-providers (set to %v)", settings.ErrManagedLocked, o.SearchProviders)
	}
	if len(o.SearchAllowedDomains) > 0 && len(cfg.SearchAllowedDomains) > 0 && !slices.Equal(o.SearchAllowedDomains, cfg.SearchAllowedDomains) {
		return fmt.Errorf("%w: search-allowed-domains (set to %v)", settings.ErrManagedLocked, o.SearchAllowedDomains)
	}
	if len(o.SearchDeniedDomains) > 0 && len(cfg.SearchDeniedDomains) > 0 && !slices.Equal(o.SearchDeniedDomains, cfg.SearchDeniedDomains) {
		return fmt.Errorf("%w: search-denied-domains (set to %v)", settings.ErrManagedLocked, o.SearchDeniedDomains)
	}
	// LangfuseEnabled is only-true (a managed false is unset): locking the
	// switch means an overlay-enabled plugin cannot be turned off locally.
	if o.LangfuseEnabled && !cfg.LangfuseEnabled {
		return fmt.Errorf("%w: langfuse-enabled (enabled by the console)", settings.ErrManagedLocked)
	}
	// The pinned bools lock at their pinned value, both ways: a pinned
	// apps-enabled=false cannot be turned on locally either.
	if v, ok := m.pinnedBools[settings.KeyAppsEnabled]; ok && cfg.AppsEnabled != v {
		return fmt.Errorf("%w: apps-enabled (pinned %v by the config plane)", settings.ErrManagedLocked, v)
	}
	if o.AppsMaxBytes != 0 && cfg.AppsMaxBytes != 0 && cfg.AppsMaxBytes != o.AppsMaxBytes {
		return fmt.Errorf("%w: apps-max-bytes (set to %d)", settings.ErrManagedLocked, o.AppsMaxBytes)
	}
	// LadyMAutoRetain and LadyMSystem2 (bools, like DebugLog) are not
	// lockable here: a managed false is indistinguishable from unset.
	return nil
}
