// woca-worker is the Phase 3 execution role (design §5.3/§13): it claims
// runs from the shared runstate ledger and executes them through the
// agent, mirroring events into run_events. Deploy alongside woca-scheduler
// against the same database; neither links the interactive surfaces.
//
// Server governance baseline (design §12.3): /healthz + /metrics on a
// dedicated probe port (default :9092, --obs-addr), OTLP export when
// WOCA_OTEL_EXPORTER_OTLP_ENDPOINT is set, and run-lifecycle metrics
// (claims, finishes, duration).

package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/engine/logging"
	"github.com/projanvil/woca/engine/tracing"
	"github.com/projanvil/woca/internal/assembly"
	"github.com/projanvil/woca/internal/ee/discovery"
	"github.com/projanvil/woca/internal/ee/msgplane"
	"github.com/projanvil/woca/internal/ee/nacosrt"
	"github.com/projanvil/woca/internal/ee/obs"
	"github.com/projanvil/woca/internal/ee/worker"
	"github.com/projanvil/woca/internal/platform/eventbus"
	"github.com/projanvil/woca/internal/runstate"
	"github.com/projanvil/woca/internal/settingswatch"
	"github.com/projanvil/woca/internal/webfx"
	"github.com/projanvil/woca/internal/wocadb"
	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

func main() {
	discovery.Install()
	root := newWorkerRoot()
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newWorkerRoot() *cobra.Command {
	var logLevel string
	var autoCompact int
	root := &cobra.Command{
		Use:           "woca-worker",
		Short:         "woca execution worker (claims runs from the shared queue)",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			level, err := logging.ParseLevel(logLevel)
			if err != nil {
				return err
			}
			log := logging.NewConsole(os.Stderr, level)
			obsAddr, _ := cmd.Flags().GetString("obs-addr")

			// Observability (design §12.3): local structured spans remain the
			// first sink; OTel export chains behind them.
			obsInst, err := obs.Setup(cmd.Context(), obs.FromEnv())
			if err != nil {
				return fmt.Errorf("observability: %w", err)
			}
			defer func() { _ = obsInst.Shutdown(context.WithoutCancel(cmd.Context())) }()
			_ = obsInst.Install(cmd.Context())
			tracing.SetDefault(tracing.NewMultiSink(
				tracing.NewLocalSink(log), obsInst.Sink()))

			probeStop, err := serveProbes(cmd.Context(), obsAddr, log, obsInst)
			if err != nil {
				return err
			}
			defer probeStop()

			// The settings database carries the runstate tables. The worker
			// is a server artifact (design §5.1): the embedded ladyM engine
			// is excluded — memory is remote (ladyM enterprise) or none,
			// enforced with the same enterprise gate woca-scheduler uses.
			opts := assembly.NewOptions()
			opts.LogLevel, opts.EnterpriseMemory, opts.Sandbox = logLevel, true, agentbuild.SandboxFromEnv()
			opts.CompactLimit = autoCompact
			db, err := openWorkerDB(cmd, &opts.Options)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()
			ledger, err := runstate.New(db)
			if err != nil {
				return fmt.Errorf("run ledger: %w", err)
			}

			ap, st, err := assembly.BuildAgent(cmd.Context(), opts, log)
			if err != nil {
				return err
			}
			defer ap.PluginMgr.Close()
			defer ap.Agent.Close()
			defer func() {
				for _, v := range slices.Backward(ap.Teardown) {
					v()
				}
			}()

			bus := eventbus.NewLocalWithRetention(1024)
			defer func() { _ = bus.Close() }()

			// Message plane (design §5.4): the same live settings resolver
			// the gateways use, so a console plane switch re-configures the
			// worker without a restart. Nil settings keep pure-PG polling.
			var idle worker.IdleWaiter
			if ap.Settings != nil {
				plane := msgplane.New(func() msgplane.Config {
					c := ap.Settings.Load()
					return msgplane.Config{Mode: c.MsgPlaneMode, NATSURL: c.MsgPlaneNATSURL, Subject: c.MsgPlaneSubject}
				}, log)
				defer plane.Close()
				idle = msgplane.NewWaiter(plane)
				defer idle.(*msgplane.Waiter).Close()
			}

			// Shared transcript store on WOCA_SESSION_DIR (nil disables
			// persistence); session busy states ride the same condition.
			sessions := worker.NewFileSessions(os.Getenv("WOCA_SESSION_DIR"), log)
			var states worker.SessionStates
			if sessions != nil {
				states = worker.NewDBSessionStates(db)
			}

			w := worker.New(worker.Config{
				Ledger:   ledger,
				Agent:    ap.Agent,
				Bus:      bus,
				Logger:   log,
				ID:       workerID(),
				Metrics:  workerMetrics(obsInst),
				Sessions: sessions,
				States:   states,
				Idle:     idle,
				// Per-run sandbox wiring (design §4.5): the materialized
				// sandbox_backends table (nacos pack apply) plus the backend
				// secrets landed in the settings store by the same apply.
				DB: db,
				SecretFor: func(backendID string) string {
					if ap.Settings == nil {
						return ""
					}
					return ap.Settings.GetSecret("sandbox-api-key:" + backendID)
				},
			})

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			// Registry + config delivery (full-stack posture): register with
			// nacos — WOCA_NACOS_URL is required, without the registry the
			// worker refuses to start (fail-closed, no fallback) — and take
			// configuration from the delivered pack (no PG settings
			// watcher in this posture).
			nacosBase := nacosrt.ServerFromEnv()
			if nacosBase == "" {
				return fmt.Errorf("worker requires WOCA_NACOS_URL (the nacos registry); refusing to start without it")
			}
			if obsAddr == "" || obsAddr == "off" {
				return fmt.Errorf("worker requires --obs-addr (the advertise port) when registering with nacos")
			}
			rt, err := nacosrt.New(nacosrt.Config{
				Server: nacosBase, Service: "woca-worker", Advertise: obsAddr,
				St: st, DB: db,
				Identity: settingswatch.Identity{
					ServiceID: workerID(), Role: "worker", Addr: obsAddr,
					// Refreshed live by the heartbeat below: the marker rides
					// every ack rewrite, so enabling/disabling a backend
					// applies without a restart.
					Capabilities: workerCapabilities(db),
				},
				OnChange: func() {
					mainLog := logging.Component(log, "main")
					if err := ap.RebuildModel(); err != nil {
						mainLog.Warn().Err(err).Msg("model hot-swap after config change failed")
					}
					if err := ap.RebuildMemory(); err != nil {
						mainLog.Warn().Err(err).Msg("memory hot-swap after config change failed")
					}
					if ap.Agent != nil && ap.Agent.Obs() != nil {
						ap.Agent.Obs().SetEnabled(ap.Settings.Load().DebugLog)
					}
				},
			}, log)
			if err != nil {
				return err
			}
			if err := rt.Start(ctx); err != nil {
				return err
			}
			go rt.Loop(ctx)

			// Capability heartbeat (design §10.2 M-4): rewrite this worker's
			// ack row every 10s — generation from the last applied pack,
			// capabilities from the live enabled-sandbox state — so the
			// dispatcher's 15s live window never prunes a healthy idle
			// worker.
			go w.AckHeartbeat(ctx, 0, func() wocadb.ConfigAck {
				return wocadb.ConfigAck{
					Role:         "worker",
					Generation:   rt.LastGeneration(),
					Capabilities: workerCapabilities(db),
				}
			})

			return w.Run(ctx)
		},
	}
	root.Flags().StringVar(&logLevel, "log-level", "info", "debug | info | warn | error")
	root.Flags().IntVar(&autoCompact, "auto-compact", agent.AutoCompactThreshold, "auto-compact the conversation above this token estimate (0 disables; default: 80% of the model's context window)")
	root.Flags().String("db", "", "settings database: sqlite path, postgres:// DSN (env WOCA_DB)")
	root.Flags().String("obs-addr", obs.DefaultAddr(9092), "healthz/metrics listener address, or \"off\" (env WOCA_OBS_ADDR)")
	return root
}

// workerCapabilities reports the live capability set for the ack row:
// "sandbox" when the materialized config carries an enabled backend.
func workerCapabilities(db *wocadb.DB) string {
	if db == nil {
		return ""
	}
	if row, err := nacosrt.EnabledSandbox(db.DB); err == nil && row != nil {
		return "sandbox"
	}
	return ""
}

// workerMetrics adapts the obs instruments into the worker's plain hooks.
func workerMetrics(o *obs.Obs) *worker.Metrics {
	wm := o.Worker()
	if wm == nil {
		return nil
	}
	return &worker.Metrics{
		OnClaim: func() { wm.Claimed.Add(context.Background(), 1) },
		OnFinish: func(status string, dur float64) {
			attrs := metric.WithAttributes(attribute.String("status", status))
			wm.Runs.Add(context.Background(), 1, attrs)
			wm.RunDur.Record(context.Background(), dur)
		},
	}
}

// serveProbes binds the /healthz + /metrics listener through webfx — the
// probe surface gets the same request id + log + recovery treatment as
// every other woca surface. "off" disables it; a failure to bind is fatal
// (a probe port the operator asked for and cannot have is a configuration
// error, not a degraded mode).
func serveProbes(ctx context.Context, addr string, log zerolog.Logger, o *obs.Obs) (stop func(), err error) {
	if addr == "" || addr == "off" {
		return func() {}, nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("obs listener %s: %w", addr, err)
	}
	r := webfx.New(webfx.Options{Logger: logging.Component(log, "worker")})
	r.UseDefaults()
	r.Handle("/", o.Handler())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = r.Serve(ctx, ln)
	}()
	fmt.Fprintf(os.Stderr, "woca-worker probes: %s\n", addr)
	return func() {
		_ = ln.Close()
		<-done
	}, nil
}

// openWorkerDB opens the shared settings/runstate database.
func openWorkerDB(cmd *cobra.Command, opts *agentbuild.Options) (*wocadb.DB, error) {
	target, _ := cmd.Flags().GetString("db")
	if target == "" {
		target = os.Getenv("WOCA_DB")
	}
	if target == "" || target == "none" {
		return nil, fmt.Errorf("the worker requires a shared database (set --db or WOCA_DB)")
	}
	db, err := wocadb.Open(target)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, fmt.Errorf("the worker requires a database")
	}
	return db, nil
}

// workerID mints the lease identity: hostname + pid. The pid alone is not
// unique in containers (every container is pid 1 — the live stack had two
// workers both leasing as "worker-1", making ledger owner rows ambiguous).
func workerID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	if i := strings.IndexByte(host, '.'); i > 0 {
		host = host[:i]
	}
	return fmt.Sprintf("worker-%s-%d", host, os.Getpid())
}
