package relayclient

import (
	"path/filepath"
	"testing"

	"github.com/projanvil/woca/engine/settings"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
)

func openTestSettings(t *testing.T) *settingsstore.Store {
	t.Helper()
	st, err := settingsstore.Open(filepath.Join(t.TempDir(), "woca.db"))
	if err != nil {
		t.Fatal(err)
	}
	if st == nil {
		t.Fatal("settings store disabled")
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// Given a settings store, When relay config is saved, resolved, and
// cleared, Then the URL persists as a plain settings row, the key only in
// the encrypted secrets table, resolution returns both, and clearing
// removes both.
func TestSaveResolveClear(t *testing.T) {
	st := openTestSettings(t)
	if err := SaveConfig(st, "https://relay.example.com", "wcr_secret"); err != nil {
		t.Fatal(err)
	}
	url, key := ResolveConfig(st)
	if url != "https://relay.example.com" || key != "wcr_secret" {
		t.Fatalf("resolved %q / %q", url, key)
	}
	// The URL is a plain settings row; the key is encrypted-only
	// (settings secrets, design §7.1 — never plaintext on disk).
	if got := settings.KeyValue(st.Load(), settings.KeyRelayURL); got != "https://relay.example.com" {
		t.Fatalf("relay url row: %q", got)
	}
	if !st.HasSecret(settings.SecretRelayKey) {
		t.Fatal("relay key missing from the secrets table")
	}
	if err := ClearConfig(st); err != nil {
		t.Fatal(err)
	}
	url, key = ResolveConfig(st)
	if url != "" || key != "" {
		t.Fatalf("after clear: %q / %q", url, key)
	}
	if st.HasSecret(settings.SecretRelayKey) {
		t.Fatal("clear left the relay key behind")
	}
}

// Given both a persisted config and the env pair, When ResolveConfig runs,
// Then env wins over the stored values (container first-boot path).
func TestEnvOverridesSettings(t *testing.T) {
	st := openTestSettings(t)
	if err := SaveConfig(st, "https://stored.example.com", "wcr_stored"); err != nil {
		t.Fatal(err)
	}
	// Container first-boot / headless deployments use the env pair
	// (design §3.2); env wins over persisted values.
	t.Setenv(EnvRelayURL, "https://env.example.com")
	t.Setenv(EnvRelayKey, "wcr_env")
	url, key := ResolveConfig(st)
	if url != "https://env.example.com" || key != "wcr_env" {
		t.Fatalf("env precedence broken: %q / %q", url, key)
	}
}

// Given a nil settings store, When ResolveConfig runs, Then the
// environment is still honored.
func TestResolveNilStore(t *testing.T) {
	// A nil store (settings disabled) still honors the environment.
	t.Setenv(EnvRelayURL, "https://env.example.com")
	url, key := ResolveConfig(nil)
	if url != "https://env.example.com" || key != "" {
		t.Fatalf("nil store: %q / %q", url, key)
	}
}

// Given relay URLs across plain-HTTP public hosts and IPs, loopback forms,
// and https, When SaveConfig persists them, Then plain HTTP off loopback
// is refused and never persisted (TLS fail-closed red line — the wcr_ key
// rides every poll as a Bearer credential, so cleartext would leak it).
func TestPlainHTTPRefusedOffLoopback(t *testing.T) {
	for _, tc := range []struct {
		name    string
		url     string
		wantErr bool
	}{
		{"http public host refused", "http://relay.example.com", true},
		{"http public IP refused", "http://203.0.113.10:8080", true},
		{"http loopback IP allowed", "http://127.0.0.1:18443", false},
		{"http IPv6 loopback allowed", "http://[::1]:18443", false},
		{"http localhost allowed", "http://localhost:18443", false},
		{"https public host allowed", "https://relay.example.com", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := openTestSettings(t)
			err := SaveConfig(st, tc.url, "wcr_secret")
			if (err != nil) != tc.wantErr {
				t.Fatalf("SaveConfig(%q) err = %v, wantErr %v", tc.url, err, tc.wantErr)
			}
			if tc.wantErr {
				if got := settings.KeyValue(st.Load(), settings.KeyRelayURL); got != "" {
					t.Fatalf("refused URL still persisted: %q", got)
				}
			}
		})
	}
}

// Given a saved URL and an env URL both bearing trailing slashes, When
// resolved, Then both are canonicalized without the slash — otherwise
// URL+"/tunnel/poll" doubles it and breaks POST respond through ServeMux
// redirects.
func TestTrailingSlashCanonicalized(t *testing.T) {
	st := openTestSettings(t)
	// A trailing slash must never persist: endpoints join as
	// URL+"/tunnel/poll" and "//tunnel/poll" breaks POST respond through
	// ServeMux redirects.
	if err := SaveConfig(st, "https://relay.example.com/", "wcr_secret"); err != nil {
		t.Fatal(err)
	}
	url, _ := ResolveConfig(st)
	if url != "https://relay.example.com" {
		t.Fatalf("stored url %q, want canonical no-trailing-slash form", url)
	}
	// The env path is canonicalized too.
	t.Setenv(EnvRelayURL, "https://env.example.com//")
	url, _ = ResolveConfig(st)
	if url != "https://env.example.com" {
		t.Fatalf("env url %q, want canonical form", url)
	}
}

// Given a closed settings store, When SaveConfig runs, Then it errors.
func TestSaveConfigStoreError(t *testing.T) {
	st := openTestSettings(t)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := SaveConfig(st, "https://relay.example.com", "wcr_secret"); err == nil {
		t.Fatal("save against a closed store must fail")
	}
}

// Given a closed settings store, When ClearConfig runs, Then it errors.
func TestClearConfigStoreError(t *testing.T) {
	st := openTestSettings(t)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ClearConfig(st); err == nil {
		t.Fatal("clear against a closed store must fail")
	}
}

// Given only the env URL set over a fully persisted config, When
// ResolveConfig runs, Then the store fills in the missing key half.
func TestResolveConfigPartialEnv(t *testing.T) {
	// Only one half of the env pair set: the store fills the other.
	st := openTestSettings(t)
	if err := SaveConfig(st, "https://stored.example.com", "wcr_stored"); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvRelayURL, "https://env.example.com")
	url, key := ResolveConfig(st)
	if url != "https://env.example.com" || key != "wcr_stored" {
		t.Fatalf("partial env: %q / %q", url, key)
	}
}
