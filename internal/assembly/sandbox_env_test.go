package assembly

import (
	"testing"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/agentbuild"
)

// Given no WOCA_SANDBOX_ENDPOINT, SandboxFromEnv returns nil (local
// executor); given endpoint, api-key, and timeout env vars, it builds the
// matching sandbox config.
func TestSandboxFromEnv(t *testing.T) {
	t.Setenv("WOCA_SANDBOX_ENDPOINT", "")
	if cfg := agentbuild.SandboxFromEnv(); cfg != nil {
		t.Fatalf("no endpoint = %+v, want nil (local executor)", cfg)
	}
	t.Setenv("WOCA_SANDBOX_ENDPOINT", "http://sbx:8080")
	t.Setenv("WOCA_SANDBOX_API_KEY", "k")
	t.Setenv("WOCA_SANDBOX_TIMEOUT_MS", "1500")
	cfg := agentbuild.SandboxFromEnv()
	if cfg == nil || cfg.Endpoint != "http://sbx:8080" || cfg.APIKey != "k" || cfg.Timeout.Milliseconds() != 1500 {
		t.Fatalf("cfg = %+v", cfg)
	}
}

// Given a fresh NewOptions, the assembly default posture holds: the
// composition root's defaults (derived compact limit) plus the
// assembly-owned zero values.
func TestNewOptionsSmoke(t *testing.T) {
	o := NewOptions()
	if o.CompactLimit != agent.AutoCompactThreshold {
		t.Fatalf("compact limit = %d, want the derived default", o.CompactLimit)
	}
	if o.DB != "" || o.EnterpriseMemory {
		t.Fatalf("assembly defaults = %+v", o)
	}
}
