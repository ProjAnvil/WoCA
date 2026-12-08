package settings

// Source is the engine-side view of the settings store: the read/write
// surface the composition root and the agent consume. The wocadb-backed
// implementation lives in internal/settings/store and is linked by the woca
// binaries' assembly layer; hosts embedding the engine implement this (or
// run without a store — the nil posture — which every consumer guards).
type Source interface {
	// Load returns the effective settings (database rows with the managed
	// overlay applied).
	Load() Settings
	// Save persists the settings (the runtime write-back paths — thinking
	// switches, claude-env imports — use it; implementations may no-op).
	Save(cfg Settings) error
	// GetSecret decrypts one named secret ("" when absent).
	GetSecret(name string) string
	// SetSecret encrypts and persists one named secret.
	SetSecret(name, value string) error
	// HasSecret reports whether a named secret is present.
	HasSecret(name string) bool
	// HasKey reports whether a settings key holds a value.
	HasKey(key string) bool
	// SetManaged installs the enterprise managed-settings overlay (locked
	// values overriding database reads).
	SetManaged(m Settings)
}

// None is the no-store Source: the nil posture (–-db none, an embedded
// engine without a store). Every read reports absence; Load returns the
// defaults. It is nil-free, so consumers call it without guards.
type None struct{}

func (None) Load() Settings                 { return Default() }
func (None) Save(Settings) error            { return nil }
func (None) GetSecret(string) string        { return "" }
func (None) SetSecret(string, string) error { return nil }
func (None) HasSecret(string) bool          { return false }
func (None) HasKey(string) bool             { return false }
func (None) SetManaged(Settings)            {}
