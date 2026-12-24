// nacoswiring.go carries the nacos registry seam's three shapes: what the
// edition supplies (NacosAssembly), what the serve path threads through
// (NacosWiring), and what comes back (NacosRuntime — a fail-closed
// lifecycle: no registry, no process).

package servefront

import (
	"context"

	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/projanvil/woca/internal/settingswatch"
	"github.com/projanvil/woca/internal/wocadb"
	"github.com/rs/zerolog"
)

// NacosAssembly is what a server-role entry point declares to join the
// full-stack registry: where nacos is, who this process is, and how to
// build the runtime (the entry closes over internal/ee/nacosrt; this
// package stays enterprise-free like the Observability seam).
type NacosAssembly struct {
	Server    string // nacos base URL, e.g. http://nacos:8848
	Service   string // nacos service name, e.g. woca-scheduler
	Advertise string // optional host:port override (default: the serve addr)
	// Build constructs the runtime over the wiring the serve path
	// completes (settings store, ack identity, rebuild hooks). Required.
	Build func(a NacosAssembly, w NacosWiring, log zerolog.Logger) (NacosRuntime, error)
}

// NacosWiring is the serve path's half of the assembly.
type NacosWiring struct {
	St        *settingsstore.Store
	DB        *wocadb.DB
	Identity  settingswatch.Identity
	OnChange  func()
	Advertise string
}

// NacosRuntime is the registry runtime's lifecycle as the serve path
// uses it: Start is the fail-closed startup gate; Loop owns heartbeat
// and config subscription until ctx ends.
type NacosRuntime interface {
	Start(ctx context.Context) error
	Loop(ctx context.Context)
}
