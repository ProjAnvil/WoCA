package settings

import "testing"

// Given the no-store None Source, When every read, write, and managed
// setter runs, Then reads report absence, Load returns the defaults,
// secret writes persist nothing, Save is a no-op, and SetManaged never
// leaks an overlay — the nil-free posture the engine core normalizes to.
func TestNonePosture(t *testing.T) {
	var src Source = None{}

	if _, ok := src.(None); !ok {
		t.Fatalf("None does not satisfy Source")
	}
	def := Default()
	if got := src.Load(); got.Provider != def.Provider || got.Model != def.Model || got.MemoryEngine != def.MemoryEngine {
		t.Fatalf("None.Load = %+v, want the defaults %+v", got, def)
	}
	if got := src.GetSecret(SecretAnthropicAPIKey); got != "" {
		t.Fatalf("None.GetSecret = %q, want empty", got)
	}
	if err := src.SetSecret(SecretAnthropicAPIKey, "v"); err != nil {
		t.Fatalf("None.SetSecret = %v, want nil", err)
	}
	if got := src.GetSecret(SecretAnthropicAPIKey); got != "" {
		t.Fatalf("None.SetSecret persisted %q", got)
	}
	if src.HasSecret(SecretAnthropicAPIKey) {
		t.Fatal("None.HasSecret = true, want false")
	}
	if src.HasKey(KeyModel) {
		t.Fatal("None.HasKey = true, want false")
	}
	if err := src.Save(Default()); err != nil {
		t.Fatalf("None.Save = %v, want nil", err)
	}
	// SetManaged must not panic and must not surface an overlay.
	src.SetManaged(Settings{Provider: "openai"})
	if got := src.Load().Provider; got != Default().Provider {
		t.Fatalf("None.SetManaged leaked provider %q", got)
	}
}
