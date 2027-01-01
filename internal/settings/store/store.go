// Package store implements the wocadb-backed settings.Store: persistence
// for the settings values defined in the parent package, with API keys and
// DSNs encrypted at rest via AES-256-GCM. The engine core depends on the
// settings.Source interface only; this concrete store is linked by the woca
// binaries' assembly layer.

package store

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"reflect"
	"strconv"
	"time"

	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/internal/wocadb"
)

type Store struct {
	db      *wocadb.DB
	crypto  *wocadb.Crypto
	managed managedState
}

// SetManaged installs the enterprise managed-settings overlay: its values
// override database reads and are locked against writes.
// ManagedFields lists the keys locked by the managed overlay (nil when
// no overlay is installed).
func (s *Store) ManagedFields() []string {
	return s.managed.lockedFields()
}

func (s *Store) SetManaged(m settings.Settings) {
	s.SetManagedPinned(m, nil)
}

// SetManagedPinned installs the managed overlay with explicitly pinned bool
// keys: a Settings struct cannot express a managed false (its zero value is
// indistinguishable from "not managed"), but a config plane can pin one —
// apps-enabled=false is the operator's off switch. pinned maps Key*
// constants to their managed values; only the keys present are pinned, and
// only bools need the mechanism (every other managed field has a
// non-zero-value spelling). Callers with raw key/value pairs parse the
// values themselves (settings.Apply) and pass the bool subset here.
func (s *Store) SetManagedPinned(m settings.Settings, pinned map[string]bool) {
	if s == nil {
		return
	}
	s.managed.mu.Lock()
	defer s.managed.mu.Unlock()
	if len(pinned) > 0 {
		s.managed.pinnedBools = pinned
	} else {
		s.managed.pinnedBools = nil
	}
	if reflect.DeepEqual(m, settings.Settings{}) && len(pinned) == 0 {
		s.managed.overlay = nil
		return
	}
	s.managed.overlay = &m
}

// Open opens the database at target (see wocadb.Open) and prepares the
// secrets crypto key. It returns a nil Store when target is disabled.
func Open(target string) (*Store, error) {
	db, err := wocadb.Open(target)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, nil
	}
	crypto, err := wocadb.LoadOrCreateCrypto(wocadb.KeyPath())
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db, crypto: crypto}, nil
}

// Generation returns a cheap change fingerprint of the settings stores:
// the summed updated_at of every settings and secrets row, plus the managed
// overlay. The config plane is the sole writer, so business roles compare
// this value to detect config-plane writes and re-run their build hooks
// (internal/settingswatch); the overlay rides the fingerprint because a
// package that changes only plaintext managed values (no secrets rows)
// must still wake the rebuild.
// The empty string means "no database".
func (s *Store) Generation() string {
	if s == nil || s.db == nil {
		return ""
	}
	var gen string
	// Two single-row scans; failures yield the zero fingerprint (the
	// watcher then simply sees no change).
	_ = s.db.QueryRow(`SELECT COALESCE(SUM(updated_at), 0) FROM settings`).Scan(&gen)
	var sec string
	_ = s.db.QueryRow(`SELECT COALESCE(SUM(updated_at), 0) FROM secrets`).Scan(&sec)
	var ov string
	s.managed.mu.Lock()
	if s.managed.overlay != nil {
		if raw, err := json.Marshal(s.managed.overlay); err == nil {
			ov = fmt.Sprintf("%x", fnv64(raw))
		}
	}
	// The pinned bools ride the fingerprint too: a pack that only pins a
	// managed false (struct zero-value unchanged) must still wake rebuilds.
	if len(s.managed.pinnedBools) > 0 {
		if raw, err := json.Marshal(s.managed.pinnedBools); err == nil {
			ov += "/" + fmt.Sprintf("%x", fnv64(raw))
		}
	}
	s.managed.mu.Unlock()
	return gen + "/" + sec + "/" + ov
}

// fnv64 is a cheap stable digest for the overlay fingerprint (contents are
// not secret: the overlay struct carries no key material by construction).
func fnv64(b []byte) uint64 {
	h := fnv.New64a()
	_, _ = h.Write(b)
	return h.Sum64()
}

// OpenFromDB builds a store over an already-opened wocadb (sharing the
// connection pool and crypto material with the caller's database).
func OpenFromDB(db *wocadb.DB) (*Store, error) {
	if db == nil {
		return nil, fmt.Errorf("settings: nil database")
	}
	crypto, err := wocadb.LoadOrCreateCrypto(wocadb.KeyPath())
	if err != nil {
		return nil, err
	}
	return &Store{db: db, crypto: crypto}, nil
}

// DB exposes the underlying database (used by checkpoint/memory backends).
func (s *Store) DB() *wocadb.DB {
	if s == nil {
		return nil
	}
	return s.db
}

// Close closes the underlying database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Path describes the database location for display.
func (s *Store) Path() string {
	if s == nil || s.db == nil {
		return "disabled"
	}
	return string(s.db.Dialect) + ":" + s.db.Path
}

// Save persists non-empty settings fields (empty fields are left unchanged so
// partial updates from the UI don't wipe prior values; use Clear to remove).
// HasKey reports whether a settings row exists for key (false on a
// disabled store). It distinguishes "explicitly off" from "never set" for
// keys whose zero value is meaningless, like langfuse_enabled.
func (s *Store) HasKey(key string) bool {
	if s == nil || s.db == nil {
		return false
	}
	var one int
	if err := s.db.QueryRow(`SELECT 1 FROM settings WHERE key = ?`, key).Scan(&one); err != nil {
		return false
	}
	return true
}

func (s *Store) Save(cfg settings.Settings) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("settings: store disabled")
	}
	if err := s.managed.checkWritable(cfg); err != nil {
		return err
	}
	type field struct{ key, val string }
	fields := []field{
		{"provider", cfg.Provider},
		{"model", cfg.Model},
		{"anthropic_base_url", cfg.AnthropicBaseURL},
		{"openai_base_url", cfg.OpenAIBaseURL},
		{"checkpoint_backend", cfg.CheckpointBackend},
		{"checkpoint_dir", cfg.CheckpointDir},
		{"memory_engine", cfg.MemoryEngine},
		{"ladym_db_path", cfg.LadyMDBPath},
		{"ladym_embedding", cfg.LadyMEmbedding},
		{"ladym_embedding_model", cfg.LadyMEmbeddingModel},
		{"ladym_embedding_base_url", cfg.LadyMEmbeddingBaseURL},
		{"ladym_llm", cfg.LadyMLLM},
	}
	// Claude selections are always written explicitly (an empty selection
	// persists as "[]") so unchecking everything sticks.
	fields = append(fields, field{"claude_skills", settings.FormatNameList(cfg.ClaudeSkills)})
	fields = append(fields, field{"claude_mcp", settings.FormatNameList(cfg.ClaudeMCP)})
	fields = append(fields, field{"builtin_plugins", settings.FormatNameList(cfg.BuiltinPlugins)})
	fields = append(fields, field{"builtin_skills", settings.FormatNameList(cfg.BuiltinSkills)})
	fields = append(fields, field{"disabled_plugins", settings.FormatNameList(cfg.DisabledPlugins)})
	// Message plane keys are always written explicitly (empty included) so
	// clearing the NATS URL persists, not just setting it.
	fields = append(fields,
		field{"msg_plane_mode", orDefaultStr(cfg.MsgPlaneMode, "pg")},
		field{"msg_plane_nats_url", cfg.MsgPlaneNATSURL},
		field{"msg_plane_subject", orDefaultStr(cfg.MsgPlaneSubject, settings.DefaultMsgPlaneSubject)},
		field{"model_whitelist", cfg.ModelWhitelist},
		field{"relay_url", cfg.RelayURL},
		field{"checkpoint_pg_host", cfg.CheckpointPGHost},
		field{"checkpoint_pg_port", orDefaultStr(cfg.CheckpointPGPort, "5432")},
		field{"checkpoint_pg_db", orDefaultStr(cfg.CheckpointPGDB, "woca")},
		field{"checkpoint_pg_user", cfg.CheckpointPGUser},
		// Search lists always serialize to at least "[]", so they survive
		// the empty-means-skip loop below and clearing one persists.
		field{"search_providers", settings.FormatNameList(cfg.SearchProviders)},
		field{"search_allowed_domains", settings.FormatNameList(cfg.SearchAllowedDomains)},
		field{"search_denied_domains", settings.FormatNameList(cfg.SearchDeniedDomains)},
	)
	// Search endpoints are plain strings, so the loop below would skip them
	// when empty and a removed endpoint would come back on the next load.
	// They are written (or deleted) explicitly instead. output_style is the
	// same shape: "" IS a value (the default style), so it must delete the
	// row — skipping it would let a stored style survive a web patch that
	// selects default.
	for _, f := range []field{
		{"search_searxng_endpoint", cfg.SearchSearXNGEndpoint},
		{"search_custom_endpoint", cfg.SearchCustomEndpoint},
		{"local_sandbox_image", cfg.LocalSandboxImage},
		{"output_style", cfg.OutputStyle},
	} {
		if f.val == "" {
			if err := s.Clear(f.key); err != nil {
				return err
			}
			continue
		}
		if err := s.put("settings", "key", f.key, f.val); err != nil {
			return err
		}
	}
	if cfg.MaxTokens != 0 {
		fields = append(fields, field{"max_tokens", strconv.Itoa(cfg.MaxTokens)})
	}
	if cfg.Temperature != 0 {
		fields = append(fields, field{"temperature", strconv.FormatFloat(cfg.Temperature, 'f', -1, 64)})
	}
	// thinking_budget is always written explicitly (0 = off included) so
	// turning thinking off persists, unlike empty-means-skip fields.
	fields = append(fields, field{"thinking_budget", strconv.Itoa(cfg.ThinkingBudget)})
	// debug_log is always written explicitly (false included) so turning the
	// observability log off persists, unlike empty-means-skip fields.
	fields = append(fields, field{"debug_log", strconv.FormatBool(cfg.DebugLog)})
	fields = append(fields, field{"ladym_autoretain", strconv.FormatBool(cfg.LadyMAutoRetain)})
	// Endpoint/username ride with the engine keys (the password is a
	// secret); always written explicitly so clearing them persists.
	fields = append(fields, field{"ladym_endpoint", cfg.LadyMEndpoint})
	fields = append(fields, field{"ladym_api_username", cfg.LadyMAPIUsername})
	fields = append(fields, field{"ladym_system2", strconv.FormatBool(cfg.LadyMSystem2)})
	// Langfuse plugin keys are always written explicitly (enabled=false
	// included) so turning the plugin off persists.
	fields = append(fields,
		field{"langfuse_enabled", strconv.FormatBool(cfg.LangfuseEnabled)},
		field{"langfuse_base_url", cfg.LangfuseBaseURL},
		field{"langfuse_public_key", cfg.LangfusePublicKey},
	)
	if cfg.LadyMTopK != 0 {
		fields = append(fields, field{"ladym_topk", strconv.Itoa(cfg.LadyMTopK)})
	}
	if cfg.LadyMSystem2Interval != 0 {
		fields = append(fields, field{"ladym_system2_interval", strconv.Itoa(cfg.LadyMSystem2Interval)})
	}
	// auto-wake is always written explicitly (false included) so turning the
	// wake driver off persists; auto-wake-limit skips when zero (the default
	// applies on load) while a negative value persists as unlimited.
	fields = append(fields, field{"auto_wake", strconv.FormatBool(cfg.AutoWake)})
	if cfg.AutoWakeLimit != 0 {
		fields = append(fields, field{"auto_wake_limit", strconv.Itoa(cfg.AutoWakeLimit)})
	}
	// scv-idle-index is always written explicitly (false included) so
	// turning the idle code-index driver off persists; the delay skips
	// when zero (the default applies on load) and the empty-string
	// overrides skip (empty means autodetect on load).
	fields = append(fields, field{"scv_idle_index", strconv.FormatBool(cfg.ScvIdleIndex)})
	if cfg.ScvIdleDelay != 0 {
		fields = append(fields, field{"scv_idle_delay", strconv.Itoa(cfg.ScvIdleDelay)})
	}
	if cfg.ScvBin != "" {
		fields = append(fields, field{"scv_bin", cfg.ScvBin})
	}
	if cfg.ScvHome != "" {
		fields = append(fields, field{"scv_home", cfg.ScvHome})
	}
	// The local sandbox flag is always written explicitly (false included)
	// so turning it off persists; the image rides the explicit Clear loop
	// below so removing a custom image reverts to the default.
	fields = append(fields, field{"local_sandbox_enabled", strconv.FormatBool(cfg.LocalSandboxEnabled)})
	// The subagent cap skips when zero so the default applies on load (the
	// agent registry falls back to its built-in default for 0 regardless).
	if cfg.SubagentsMaxConcurrent != 0 {
		fields = append(fields, field{"subagents_max_concurrent", strconv.Itoa(cfg.SubagentsMaxConcurrent)})
	}
	// apps-enabled is always written explicitly (false included) so turning
	// the interactive-app capability off persists; apps-max-bytes skips
	// when zero (the default applies on load).
	fields = append(fields, field{"apps_enabled", strconv.FormatBool(cfg.AppsEnabled)})
	if cfg.AppsMaxBytes != 0 {
		fields = append(fields, field{"apps_max_bytes", strconv.Itoa(cfg.AppsMaxBytes)})
	}
	// Workflow/concurrency keys: the enabled flag and the over-cap mode
	// are always written explicitly (a set default persists when chosen
	// again); the numeric limits skip when zero so defaults apply on load.
	fields = append(fields, field{"workflows_enabled", strconv.FormatBool(cfg.WorkflowsEnabled)})
	if cfg.SubagentsOverCap != "" {
		fields = append(fields, field{"subagents_over_cap", cfg.SubagentsOverCap})
	}
	if cfg.WorkflowsMaxAgents != 0 {
		fields = append(fields, field{"workflows_max_agents", strconv.Itoa(cfg.WorkflowsMaxAgents)})
	}
	if cfg.WorkflowsQueueDepth != 0 {
		fields = append(fields, field{"workflows_queue_depth", strconv.Itoa(cfg.WorkflowsQueueDepth)})
	}
	if cfg.ModelsMaxConcurrent != 0 {
		fields = append(fields, field{"models_max_concurrent", strconv.Itoa(cfg.ModelsMaxConcurrent)})
	}
	for _, f := range fields {
		if f.val == "" {
			continue
		}
		if err := s.put("settings", "key", f.key, f.val); err != nil {
			return err
		}
	}
	return nil
}

// Clear removes a settings key so its default applies again.
func (s *Store) Clear(key string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("settings: store disabled")
	}
	_, err := s.db.Exec(`DELETE FROM settings WHERE key = ?`, key)
	if err != nil && s.db.Dialect == wocadb.DialectPostgres {
		_, err = s.db.Exec(`DELETE FROM settings WHERE key = $1`, key)
	}
	return err
}

// parseNameList decodes a persisted JSON string array; a malformed value
// yields nil rather than an error (settings load is best-effort).
// are authored with ? and translated to $1… for PostgreSQL.
func (s *Store) q(query string) string {
	if s.db == nil || s.db.Dialect != wocadb.DialectPostgres {
		return query
	}
	var b []byte
	n := 0
	for i := range len(query) {
		if query[i] == '?' {
			n++
			b = fmt.Appendf(b, "$%d", n)
		} else {
			b = append(b, query[i])
		}
	}
	return string(b)
}

// UpdatedAt returns the last modification time of a settings key (zero when
// absent) — used by the UI to show freshness.
func (s *Store) UpdatedAt(key string) time.Time {
	if s == nil || s.db == nil {
		return time.Time{}
	}
	var ms int64
	if err := s.db.QueryRow(s.q(`SELECT updated_at FROM settings WHERE key = ?`), key).Scan(&ms); err != nil {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// PostgresDSN assembles a postgres DSN from per-subsystem connection
// parts, URL-escaping the credential components (the console collects
// fields; the DSN is assembled here, never stored whole). Empty port/db
// fall back to 5432/woca.
