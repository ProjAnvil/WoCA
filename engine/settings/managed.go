package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// ErrManagedLocked rejects a save that would change an overlay-locked
// field; the settings API maps it to 403 by identity, never by message.
var ErrManagedLocked = errors.New("settings: managed and locked")

// Managed settings (an enterprise tier): a settings file that overrides
// user/database values AND locks every field it sets against further changes
// (/settings and Save reject writes to locked fields). Sourced from
// --managed-settings / WOCA_MANAGED_SETTINGS.

// managedFile is the on-disk shape: the persisted Settings fields.
type managedFile struct {
	Settings
	// Locked optionally lists extra keys to lock without setting them.
	Locked []string `json:"locked,omitempty"`
}

// LoadManaged reads a managed-settings file.
func LoadManaged(path string) (Settings, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Settings{}, fmt.Errorf("settings: managed file: %w", err)
	}
	var mf managedFile
	if err := json.Unmarshal(data, &mf); err != nil {
		return Settings{}, fmt.Errorf("settings: parse managed file %s: %w", path, err)
	}
	return mf.Settings, nil
}

// managedState overlays a Store: values that override DB reads and lock
// writes.
