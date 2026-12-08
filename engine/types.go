package engine

import (
	"github.com/projanvil/woca/internal/memory"
	"github.com/projanvil/woca/internal/settings"
)

// Host-implementable surface, re-exported as type aliases: the definitions
// live in the core packages, and the aliases make them referenceable from
// outside the module (the internal paths are not importable by hosts). A
// host implements these interfaces by matching the method signatures —
// every signature type is reachable through this package.

// MemoryEngine is the memory subsystem interface (see WithMemoryEngine).
// The embedded default is an in-memory engine; hosts supply their own
// persistence by implementing this.
type MemoryEngine = memory.Engine

// MemoryHit is one memory item on the read path (recall, search, list).
type MemoryHit = memory.Hit

// MemoryStats summarizes one workspace's memory.
type MemoryStats = memory.Stats

// SettingsSource is the settings read/write surface (see WithSettingsStore).
// The none posture is SettingsNone.
type SettingsSource = settings.Source

// SettingsValues is the effective configuration value set a source loads.
type SettingsValues = settings.Settings

// SettingsNone is the no-store posture: defaults, no secrets, nothing
// persisted.
type SettingsNone = settings.None
