package assembly

import (
	"testing"

	"github.com/projanvil/woca/internal/agent"
	"github.com/projanvil/woca/internal/agentbuild"
)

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

// TestNewOptionsSmoke pins the assembly default posture: the composition
// root's defaults plus the assembly-owned zero values.
func TestNewOptionsSmoke(t *testing.T) {
	o := NewOptions()
	if o.CompactLimit != agent.AutoCompactThreshold {
		t.Fatalf("compact limit = %d, want the derived default", o.CompactLimit)
	}
	if o.DB != "" || o.EnterpriseMemory {
		t.Fatalf("assembly defaults = %+v", o)
	}
}
