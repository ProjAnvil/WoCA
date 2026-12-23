package store

import (
	"github.com/projanvil/woca/engine/settings"

	"slices"
	"strings"
	"testing"
)

// auto-wake / auto-wake-limit drive the idle wake driver (the server wake
// loop and the REPL): auto-wake gates automatic runs on queued
// notifications, auto-wake-limit caps the wake chain (a user-initiated run
// resets it). Stored semantics: an absent or zero row loads as
// settings.DefaultAutoWakeLimit; a negative stored value loads as 0 = unlimited.

// Given settings.Default, When it is inspected, Then auto-wake is on and
// the limit defaults to 20 (DefaultAutoWakeLimit).
func TestAutoWakeDefaults(t *testing.T) {
	got := settings.Default()
	if !got.AutoWake {
		t.Fatal("auto-wake default should be true")
	}
	if got.AutoWakeLimit != 20 {
		t.Fatalf("auto-wake-limit default = %d, want 20", got.AutoWakeLimit)
	}
	if settings.DefaultAutoWakeLimit != 20 {
		t.Fatalf("DefaultAutoWakeLimit = %d, want 20", settings.DefaultAutoWakeLimit)
	}
}

// Given settings.KeyNames, When the auto-wake keys are checked, Then both
// are listed under the exact spellings "auto-wake" and "auto-wake-limit".
func TestAutoWakeKeyNames(t *testing.T) {
	names := settings.KeyNames()
	if !slices.Contains(names, settings.KeyAutoWake) || !slices.Contains(names, settings.KeyAutoWakeLimit) {
		t.Fatalf("KeyNames missing auto-wake keys: %v", names)
	}
	if settings.KeyAutoWake != "auto-wake" || settings.KeyAutoWakeLimit != "auto-wake-limit" {
		t.Fatalf("key spellings drifted: %q %q", settings.KeyAutoWake, settings.KeyAutoWakeLimit)
	}
}

// Given the auto-wake keys, When settings.Apply parses values, Then
// booleans accept true/false and reject "maybe", the limit accepts 5, 0,
// and -1 (the stored unlimited form) and rejects non-numbers; applied
// values stick and KeyValue renders them back.
func TestApplyAutoWakeKeys(t *testing.T) {
	cfg := settings.Default()
	cases := []struct {
		key, value string
		wantErr    bool
	}{
		{settings.KeyAutoWake, "true", false},
		{settings.KeyAutoWake, "false", false},
		{settings.KeyAutoWake, "maybe", true},
		{settings.KeyAutoWakeLimit, "5", false},
		{settings.KeyAutoWakeLimit, "0", false},
		{settings.KeyAutoWakeLimit, "-1", false}, // negative = the stored unlimited form
		{settings.KeyAutoWakeLimit, "few", true},
	}
	for _, c := range cases {
		err := settings.Apply(&cfg, c.key, c.value)
		if c.wantErr && err == nil {
			t.Fatalf("Apply(%s=%s) should fail", c.key, c.value)
		}
		if !c.wantErr && err != nil {
			t.Fatalf("Apply(%s=%s): %v", c.key, c.value, err)
		}
	}
	if cfg.AutoWake {
		t.Fatal("auto-wake=false must stick through settings.Apply")
	}
	if cfg.AutoWakeLimit != -1 {
		t.Fatalf("auto-wake-limit = %d, want -1 (last valid case)", cfg.AutoWakeLimit)
	}
	if v := settings.KeyValue(cfg, settings.KeyAutoWake); v != "false" {
		t.Fatalf("KeyValue(auto-wake) = %q", v)
	}
	if v := settings.KeyValue(cfg, settings.KeyAutoWakeLimit); v != "-1" {
		t.Fatalf("KeyValue(auto-wake-limit) = %q", v)
	}
}

// Given the stored auto-wake-limit semantics, When Normalize runs, Then
// a zero limit becomes the default 20, a negative limit becomes 0
// (unlimited), and a positive limit passes through unchanged.
func TestAutoWakeNormalize(t *testing.T) {
	norm, err := settings.Settings{}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if norm.AutoWakeLimit != settings.DefaultAutoWakeLimit {
		t.Fatalf("zero limit normalizes to %d, want default %d", norm.AutoWakeLimit, settings.DefaultAutoWakeLimit)
	}
	norm, err = settings.Settings{AutoWakeLimit: -3}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if norm.AutoWakeLimit != 0 {
		t.Fatalf("negative limit normalizes to %d, want 0 (unlimited)", norm.AutoWakeLimit)
	}
	norm, err = settings.Settings{AutoWakeLimit: 7}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if norm.AutoWakeLimit != 7 {
		t.Fatalf("positive limit must pass through, got %d", norm.AutoWakeLimit)
	}
}

// Given auto-wake values saved to the store, When they load back, Then
// auto-wake=false and limit 3 survive, a stored -1 loads as 0
// (unlimited), a cleared row falls back to the default, and
// settings.Describe renders both keys.
func TestAutoWakeSaveRoundTrip(t *testing.T) {
	st := openTest(t)
	cfg := settings.Settings{AutoWake: false, AutoWakeLimit: 3}
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
	got := st.Load()
	if got.AutoWake {
		t.Fatal("auto-wake=false must survive Save/Load")
	}
	if got.AutoWakeLimit != 3 {
		t.Fatalf("auto-wake-limit = %d, want 3", got.AutoWakeLimit)
	}

	// A stored negative value loads as 0 = unlimited.
	if err := st.Save(settings.Settings{AutoWake: true, AutoWakeLimit: -1}); err != nil {
		t.Fatal(err)
	}
	got = st.Load()
	if got.AutoWakeLimit != 0 {
		t.Fatalf("stored -1 loads as %d, want 0 (unlimited)", got.AutoWakeLimit)
	}
	if !got.AutoWake {
		t.Fatal("auto-wake=true must survive Save/Load")
	}

	// A cleared (absent) row falls back to the default.
	if err := st.Clear("auto_wake_limit"); err != nil {
		t.Fatal(err)
	}
	if got := st.Load(); got.AutoWakeLimit != settings.DefaultAutoWakeLimit {
		t.Fatalf("absent limit loads as %d, want default %d", got.AutoWakeLimit, settings.DefaultAutoWakeLimit)
	}

	// settings.Describe renders both keys.
	out := settings.Describe(settings.Default(), func(string) bool { return false }, "test.db")
	if !strings.Contains(out, "auto-wake: true") || !strings.Contains(out, "auto-wake-limit: 20") {
		t.Fatalf("Describe missing auto-wake lines:\n%s", out)
	}
}
