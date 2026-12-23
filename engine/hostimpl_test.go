package engine_test

import (
	"context"
	"testing"

	"github.com/projanvil/woca/engine"
)

// hostMemoryEngine implements engine.MemoryEngine using only exported,
// host-reachable types — the compile itself is the assertion: before the
// alias re-exports, the internal paths made these signatures impossible
// to write outside the module.
type hostMemoryEngine struct{}

func (hostMemoryEngine) Recall(context.Context, string, string, int) ([]engine.MemoryHit, error) {
	return nil, nil
}
func (hostMemoryEngine) SearchCode(context.Context, string, string, int) ([]engine.MemoryHit, error) {
	return nil, nil
}
func (hostMemoryEngine) Remember(context.Context, string, string, []string, string) (string, error) {
	return "host-1", nil
}
func (hostMemoryEngine) RecordEvent(context.Context, string, string, string, string, string) error {
	return nil
}
func (hostMemoryEngine) List(context.Context, string, string, int, int) ([]engine.MemoryHit, error) {
	return nil, nil
}
func (hostMemoryEngine) Forget(context.Context, string) error { return nil }
func (hostMemoryEngine) Stats(context.Context, string) (*engine.MemoryStats, error) {
	return &engine.MemoryStats{}, nil
}
func (hostMemoryEngine) IndexCode(context.Context, string, string, bool) (string, error) {
	return "", nil
}
func (hostMemoryEngine) Consolidate(context.Context, string, float64) (string, error) {
	return "", nil
}
func (hostMemoryEngine) Description() string { return "host engine" }
func (hostMemoryEngine) Close() error        { return nil }

// hostSettings implements engine.SettingsSource the same way.
type hostSettings struct{ engine.SettingsNone }

// TestHostImplementable: Given only exported engine types, When a host
// type implements MemoryEngine and another implements SettingsSource,
// Then both compile outside the module — the compile itself is the
// assertion (before the alias re-exports these signatures were
// impossible to write).
func TestHostImplementable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	var mem engine.MemoryEngine = hostMemoryEngine{}
	var src engine.SettingsSource = hostSettings{}
	_ = mem
	_ = src
}
