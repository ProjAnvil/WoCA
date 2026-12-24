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
	"slices"
	"strconv"
	"sync"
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
	if s == nil {
		return
	}
	s.managed.mu.Lock()
	defer s.managed.mu.Unlock()
	if reflect.DeepEqual(m, settings.Settings{}) {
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

// Load reads all settings keys; missing keys fall back to settings.Default.
func (s *Store) Load() settings.Settings {
	out := settings.Default()
	if s == nil || s.db == nil {
		return out
	}
	rows, err := s.db.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	pairs := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err == nil {
			pairs[k] = v
		}
	}
	applyPairs(&out, pairs)
	if n, err := out.Normalize(); err == nil {
		out = n
	}
	s.managed.applyOverlay(&out)
	return out
}

func applyPairs(out *settings.Settings, pairs map[string]string) {
	if v, ok := pairs["provider"]; ok {
		out.Provider = v
	}
	if v, ok := pairs["model"]; ok {
		out.Model = v
	}
	if v, ok := pairs["max_tokens"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.MaxTokens = n
		}
	}
	if v, ok := pairs["temperature"]; ok {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			out.Temperature = f
		}
	}
	if v, ok := pairs["thinking_budget"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.ThinkingBudget = n
		}
	}
	if v, ok := pairs["anthropic_base_url"]; ok {
		out.AnthropicBaseURL = v
	}
	if v, ok := pairs["openai_base_url"]; ok {
		out.OpenAIBaseURL = v
	}
	if v, ok := pairs["claude_skills"]; ok {
		out.ClaudeSkills = parseNameList(v)
	}
	if v, ok := pairs["claude_mcp"]; ok {
		out.ClaudeMCP = parseNameList(v)
	}
	if v, ok := pairs["builtin_plugins"]; ok {
		out.BuiltinPlugins = parseNameList(v)
	}
	if v, ok := pairs["builtin_skills"]; ok {
		out.BuiltinSkills = parseNameList(v)
	}
	if v, ok := pairs["disabled_plugins"]; ok {
		out.DisabledPlugins = parseNameList(v)
	}
	if v, ok := pairs["checkpoint_backend"]; ok {
		out.CheckpointBackend = v
	}
	if v, ok := pairs["checkpoint_dir"]; ok {
		out.CheckpointDir = v
	}
	if v, ok := pairs["output_style"]; ok {
		out.OutputStyle = v
	}
	if v, ok := pairs["debug_log"]; ok {
		out.DebugLog, _ = settings.ParseBool(v)
	}
	if v, ok := pairs["msg_plane_mode"]; ok {
		out.MsgPlaneMode = v
	}
	if v, ok := pairs["msg_plane_nats_url"]; ok {
		out.MsgPlaneNATSURL = v
	}
	if v, ok := pairs["msg_plane_subject"]; ok {
		out.MsgPlaneSubject = v
	}
	if v, ok := pairs["model_whitelist"]; ok {
		out.ModelWhitelist = v
	}
	if v, ok := pairs["langfuse_enabled"]; ok {
		if b, err := settings.ParseBool(v); err == nil {
			out.LangfuseEnabled = b
		}
	}
	if v, ok := pairs["langfuse_base_url"]; ok {
		out.LangfuseBaseURL = v
	}
	if v, ok := pairs["langfuse_public_key"]; ok {
		out.LangfusePublicKey = v
	}
	if v, ok := pairs["relay_url"]; ok {
		out.RelayURL = v
	}
	if v, ok := pairs["checkpoint_pg_host"]; ok {
		out.CheckpointPGHost = v
	}
	if v, ok := pairs["checkpoint_pg_port"]; ok {
		out.CheckpointPGPort = v
	}
	if v, ok := pairs["checkpoint_pg_db"]; ok {
		out.CheckpointPGDB = v
	}
	if v, ok := pairs["checkpoint_pg_user"]; ok {
		out.CheckpointPGUser = v
	}
	if v, ok := pairs["memory_engine"]; ok {
		out.MemoryEngine = v
	}
	if v, ok := pairs["ladym_db_path"]; ok {
		out.LadyMDBPath = v
	}
	if v, ok := pairs["ladym_embedding"]; ok {
		out.LadyMEmbedding = v
	}
	if v, ok := pairs["ladym_embedding_model"]; ok {
		out.LadyMEmbeddingModel = v
	}
	if v, ok := pairs["ladym_embedding_base_url"]; ok {
		out.LadyMEmbeddingBaseURL = v
	}
	if v, ok := pairs["ladym_llm"]; ok {
		out.LadyMLLM = v
	}
	if v, ok := pairs["ladym_autoretain"]; ok {
		out.LadyMAutoRetain, _ = settings.ParseBool(v)
	}
	if v, ok := pairs["ladym_topk"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.LadyMTopK = n
		}
	}
	if v, ok := pairs["ladym_system2"]; ok {
		out.LadyMSystem2, _ = settings.ParseBool(v)
	}
	if v, ok := pairs["ladym_system2_interval"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.LadyMSystem2Interval = n
		}
	}
	if v, ok := pairs["ladym_endpoint"]; ok {
		out.LadyMEndpoint = v
	}
	if v, ok := pairs["ladym_api_username"]; ok {
		out.LadyMAPIUsername = v
	}
	if v, ok := pairs["search_providers"]; ok {
		out.SearchProviders = parseNameList(v)
	}
	if v, ok := pairs["search_searxng_endpoint"]; ok {
		out.SearchSearXNGEndpoint = v
	}
	if v, ok := pairs["search_custom_endpoint"]; ok {
		out.SearchCustomEndpoint = v
	}
	if v, ok := pairs["search_allowed_domains"]; ok {
		out.SearchAllowedDomains = parseNameList(v)
	}
	if v, ok := pairs["search_denied_domains"]; ok {
		out.SearchDeniedDomains = parseNameList(v)
	}
	if v, ok := pairs["auto_wake"]; ok {
		out.AutoWake, _ = settings.ParseBool(v)
	}
	if v, ok := pairs["auto_wake_limit"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.AutoWakeLimit = n
		}
	}
	if v, ok := pairs["subagents_max_concurrent"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.SubagentsMaxConcurrent = n
		}
	}
	if v, ok := pairs["scv_idle_index"]; ok {
		out.ScvIdleIndex, _ = settings.ParseBool(v)
	}
	if v, ok := pairs["scv_idle_delay"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			out.ScvIdleDelay = n
		}
	}
	if v, ok := pairs["scv_bin"]; ok {
		out.ScvBin = v
	}
	if v, ok := pairs["scv_home"]; ok {
		out.ScvHome = v
	}
	if v, ok := pairs["local_sandbox_enabled"]; ok {
		out.LocalSandboxEnabled, _ = settings.ParseBool(v)
	}
	if v, ok := pairs["local_sandbox_image"]; ok {
		out.LocalSandboxImage = v
	}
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
		{"output_style", cfg.OutputStyle},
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
	// They are written (or deleted) explicitly instead.
	for _, f := range []field{
		{"search_searxng_endpoint", cfg.SearchSearXNGEndpoint},
		{"search_custom_endpoint", cfg.SearchCustomEndpoint},
		{"local_sandbox_image", cfg.LocalSandboxImage},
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

// put upserts a row using the driver's placeholder style.
func (s *Store) put(table, keyCol, key, value string) error {
	var err error
	switch s.db.Dialect {
	case wocadb.DialectPostgres:
		_, err = s.db.Exec(
			fmt.Sprintf(`INSERT INTO %s (%s, value, updated_at) VALUES ($1, $2, $3)
				ON CONFLICT (%s) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`, table, keyCol, keyCol),
			key, value, wocadb.Now())
	default:
		_, err = s.db.Exec(
			fmt.Sprintf(`INSERT INTO %s (%s, value, updated_at) VALUES (?, ?, ?)
				ON CONFLICT(%s) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, table, keyCol, keyCol),
			key, value, wocadb.Now())
	}
	return err
}

// SetSecret encrypts value and stores it under name. An empty value removes
// the secret.
func (s *Store) SetSecret(name, value string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("settings: store disabled")
	}
	if value == "" {
		_, err := s.db.Exec(s.q(`DELETE FROM secrets WHERE name = ?`), name)
		return err
	}
	ct, err := s.crypto.Encrypt(value)
	if err != nil {
		return err
	}
	switch s.db.Dialect {
	case wocadb.DialectPostgres:
		_, err = s.db.Exec(`INSERT INTO secrets (name, ciphertext, updated_at) VALUES ($1, $2, $3)
			ON CONFLICT (name) DO UPDATE SET ciphertext = EXCLUDED.ciphertext, updated_at = EXCLUDED.updated_at`,
			name, ct, wocadb.Now())
	default:
		_, err = s.db.Exec(`INSERT INTO secrets (name, ciphertext, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(name) DO UPDATE SET ciphertext = excluded.ciphertext, updated_at = excluded.updated_at`,
			name, ct, wocadb.Now())
	}
	return err
}

// GetSecret decrypts and returns the secret under name ("" when absent).
func (s *Store) GetSecret(name string) string {
	if s == nil || s.db == nil {
		return ""
	}
	var ct []byte
	err := s.db.QueryRow(s.q(`SELECT ciphertext FROM secrets WHERE name = ?`), name).Scan(&ct)
	if err != nil {
		return ""
	}
	v, err := s.crypto.Decrypt(ct)
	if err != nil {
		return ""
	}
	return v
}

// HasSecret reports whether a secret is stored under name.
func (s *Store) HasSecret(name string) bool {
	if s == nil || s.db == nil {
		return false
	}
	var one int
	return s.db.QueryRow(s.q(`SELECT 1 FROM secrets WHERE name = ?`), name).Scan(&one) == nil
}

// SecretNames lists stored secret names (values are never exposed).
func (s *Store) SecretNames() []string {
	if s == nil || s.db == nil {
		return nil
	}
	rows, err := s.db.Query(`SELECT name FROM secrets ORDER BY name`)
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err == nil {
			out = append(out, n)
		}
	}
	return out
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

func orDefaultStr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// PostgresDSN assembles a postgres DSN from per-subsystem connection
// parts, URL-escaping the credential components (the console collects
// fields; the DSN is assembled here, never stored whole). Empty port/db
// fall back to 5432/woca.

func parseNameList(v string) []string {
	if v == "" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(v), &out); err != nil {
		return nil
	}
	return out
}

type managedState struct {
	mu      sync.Mutex
	overlay *settings.Settings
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
	// LadyMAutoRetain and LadyMSystem2 (bools, like DebugLog) are not
	// lockable here: a managed false is indistinguishable from unset.
	return nil
}
