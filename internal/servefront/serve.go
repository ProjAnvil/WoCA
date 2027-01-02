// Package servefront implements the server-role frontends — the embedded
// web UI server (serve) and the background web-GUI daemon (web) — on top of
// the shared agentbuild composition root. Future server entries
// (woca-scheduler, woca-gateway) import this package instead of the terminal
// frontends, which stay in the personal cmd/woca entry.

package servefront

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	enginea2a "github.com/projanvil/woca/engine/a2a"
	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/engine/logging"
	"github.com/projanvil/woca/engine/tracing"
	hosta2a "github.com/projanvil/woca/internal/a2a"
	"github.com/projanvil/woca/internal/assembly"
	"github.com/projanvil/woca/internal/boot"
	"github.com/projanvil/woca/internal/fsb"
	"github.com/projanvil/woca/internal/platform/authn"
	"github.com/projanvil/woca/internal/relayclient"
	"github.com/projanvil/woca/internal/runstate"
	"github.com/projanvil/woca/internal/scheduled"
	"github.com/projanvil/woca/internal/server"
	"github.com/projanvil/woca/internal/session"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/projanvil/woca/internal/settingswatch"
	"github.com/projanvil/woca/partners/sandbox/applecontainer"
)

// ServeSessionDir resolves the serve form's session persistence directory:
// WOCA_SESSION_DIR first (shared-session deployments — queue dispatch with
// workers persisting transcripts — point every role at one volume), then the
// personal default (<session.DefaultDir>/sessions, same as the shared base).
// The TUI's session sidebar points at the same directory so both frontends
// list and persist one store.
func ServeSessionDir() string {
	if d := os.Getenv("WOCA_SESSION_DIR"); d != "" {
		return d
	}
	if d := session.DefaultDir(); d != "" {
		return filepath.Join(d, "sessions")
	}
	return ""
}

// serveForm carries the serve deployment form's specifics: everything about
// server.Config that is NOT shared with the TUI /web base
// (agentbuild.App.BaseServerConfig). ServeWithEdition fills it from its
// flags, environment, edition, and the services it assembles.
type serveForm struct {
	ed            Edition
	authProv      authn.Provider
	native        server.NativeAuth
	runLedger     *runstate.Ledger
	dispatchQueue bool
	runsOffHost   bool
	plane         server.MsgPlane
	fsSvc         *fsb.Service
	sessionDir    string
	grafanaURL    string
	// sandboxFlagged mirrors opts.Sandbox != nil: the personal posture keeps
	// the process-level sandbox flag (WOCA_SANDBOX_ENDPOINT) as the sandbox
	// signal.
	sandboxFlagged bool
	// scheduled is the durable scheduled-task service (nil when the form has
	// no settings database). Built by ServeWithEdition once the settings are
	// open, after the agent build consumed the tool slot.
	scheduled *scheduled.Service
	// a2aLoopback mounts the A2A wire face (the fleet endpoint + agent
	// card) on the API mux. The closure runs inside Config.Extras — after
	// Server construction, when the A2A slot's runtime halves are stored.
	a2aLoopback func(mux *http.ServeMux)
}

// serveConfig layers the serve form's specifics over the shared base config
// (arch-cleanup 2026-11-08 F2). The personal non-dispatch form (no auth
// plane, no dispatch) leaves every shared base field exactly as
// BaseServerConfig set it — the consistency test pins that equivalence.
func serveConfig(ap *agentbuild.App, st *settingsstore.Store, f serveForm) server.Config {
	cfg := assembly.BaseServerConfig(ap, st)
	cfg.Scheduled = f.scheduled
	cfg.Auth = f.authProv
	// A non-local auth plane (serve --auth apikey, the bridge edition)
	// owns the deployment: observability plugins are console-managed
	// there, and serve-side user writes are rejected.
	cfg.ObservabilityConsoleManaged = f.authProv != nil
	cfg.ModelCatalog = f.ed.ModelCatalog
	cfg.ResolveModel = f.ed.ResolveModel
	cfg.AnonymousAPIPaths = f.ed.AnonymousAPIPaths
	cfg.HostGateExemptPrefixes = f.ed.HostGateExemptPrefixes
	cfg.StreamReauth = f.ed.StreamReauth
	cfg.NativeAuth = f.native
	cfg.RunLedger = f.runLedger
	cfg.DispatchToQueue = f.dispatchQueue
	// Session activity surface (PM §4.8): the personal posture serves it
	// from this process's agent; a dispatching form runs its sessions on
	// workers, so the local agent sees no session activity and the API
	// answers 501 instead of an empty panel. The enterprise edition
	// keeps this off until its routed activity design lands.
	cfg.ActivityAPI = !f.dispatchQueue
	cfg.RunsOffHost = f.runsOffHost
	cfg.SandboxEnabled = func() bool {
		// Enterprise injection wins; the personal posture keeps the
		// process-level sandbox flag (WOCA_SANDBOX_ENDPOINT) as the
		// sandbox signal.
		if f.ed.SandboxEnabled != nil {
			return f.ed.SandboxEnabled()
		}
		return f.sandboxFlagged
	}
	cfg.SandboxEndpoint = f.ed.SandboxEndpoint
	cfg.WorkspaceRoot = f.ed.WorkspaceRoot
	// Local VM sandbox capability (personal posture): the probe is the
	// engine's platform gate + container CLI check. It rides the config
	// unconditionally — the executor itself no-ops wherever the setting
	// is off, and non-darwin builds report unsupported through the gate.
	cfg.LocalSandboxProbe = func() applecontainer.Status {
		return applecontainer.Probe("")
	}
	cfg.MsgPlane = f.plane
	cfg.Static = f.ed.Static
	cfg.SessionDir = f.sessionDir
	cfg.GrafanaURL = f.grafanaURL
	cfg.FS = f.fsSvc
	cfg.Audit = f.ed.Audit
	cfg.Extras = func(mux *http.ServeMux) {
		if f.ed.Routes != nil {
			f.ed.Routes(mux, f.authProv)
		}
		if f.a2aLoopback != nil {
			f.a2aLoopback(mux)
		}
	}
	return cfg
}

// Serve runs the embedded web UI server (personal-edition posture: local
// telemetry only).
func Serve(ctx context.Context, opts assembly.Options, addr string, noBrowser bool, authMode string) error {
	return ServeWithEdition(ctx, opts, addr, noBrowser, authMode, Edition{})
}

// ServeWithEdition runs the embedded web UI server with an enterprise
// edition assembly attached (observability, API-key auth, message plane);
// the zero Edition keeps the personal-edition posture.
func ServeWithEdition(ctx context.Context, opts assembly.Options, addr string, noBrowser bool, authMode string, ed Edition) error {
	// An unset log level disables zerolog entirely (logging.ParseLevel maps
	// "" to Disabled) — a server role running silent hides its watcher and
	// message-plane lifelines from operators. Default server roles to info.
	if opts.LogLevel == "" {
		opts.LogLevel = "info"
	}
	level, err := logging.ParseLevel(opts.LogLevel)
	if err != nil {
		return err
	}
	log := logging.NewConsole(os.Stderr, level)
	// CLI boot choreography (internal/boot): the banner plus one aligned
	// line per component lifecycle, and the mirrored stop sequence on
	// shutdown. stderr keeps stdout machine-consumable.
	report := boot.New(os.Stderr)
	boot.Banner(os.Stderr)
	// Observability seam (Phase 2 §6.5): one structured line per tool/LLM/
	// skill span, correlated by tenant/run/session. The enterprise edition
	// chains the OTel sink behind it (design §6.5.3).
	tracing.SetDefault(tracing.NewLocalSink(log))
	obs := ed.obs
	if obs != nil {
		if err := obs.Install(ctx); err != nil {
			return fmt.Errorf("observability: %w", err)
		}
		defer func() { _ = obs.Shutdown(context.WithoutCancel(ctx)) }()
	}

	if authMode == "" {
		authMode = os.Getenv("WOCA_AUTH")
	}
	var authProv authn.Provider
	if authMode != "" && authMode != "local" {
		switch authMode {
		case "apikey", "api-key", "api-keys", "keys":
		default:
			return fmt.Errorf("unknown --auth mode %q (want local or apikey)", authMode)
		}
		if ed.Authn == nil {
			return fmt.Errorf("apikey auth requires an enterprise server binary (woca-scheduler); the personal edition trusts the local machine")
		}
	}

	hs, scheme, serveErr, swapHandler, err := bindEarly(addr, obs)
	if err != nil {
		return err
	}
	// apikey auth is the multi-tenant posture: every tenant-sharing
	// subsystem must be remote or off. EnterpriseMemory forbids the
	// embedded ladyM engine (memory-engine must be remote or none).
	//
	// This reads like edition knowledge but is a product invariant on a
	// shared flag, and it cannot ride the Edition.Authn seam: the option
	// must reach BuildAgent, while the authn factory (and thus any
	// provider-existence signal) only runs afterwards, on ap.Settings.
	// "local" is servefront's own flag vocabulary, not an edition term —
	// a static Edition capability would regress local-auth bridges that
	// legitimately keep the embedded engine.
	if authMode != "" && authMode != "local" {
		opts.EnterpriseMemory = true
	}
	// Queue dispatch (Phase 3 wiring): WOCA_RUN_DISPATCH=queue routes runs
	// to the shared run-queue for woca-worker instances to execute, instead
	// of in-process. RunsOffHost additionally opens the run surface to
	// remote tenants — a deployment form whose workers execute sandboxed
	// (WOCA_SANDBOX_ENDPOINT) may set both.
	dispatchQueue := strings.EqualFold(os.Getenv("WOCA_RUN_DISPATCH"), "queue")
	runsOffHost := dispatchQueue && strings.EqualFold(os.Getenv("WOCA_RUNS_OFF_HOST"), "true")
	opts.Sandbox = agentbuild.SandboxFromEnv()
	if ed.PreBuildConfig != nil {
		hook := ed.PreBuildConfig
		opts.OnSettingsReady = func(ctx context.Context, st *settingsstore.Store) error {
			hook(ctx, st, log)
			return nil
		}
	}
	// Durable scheduled tasks: the tool joins the agent toolset through a
	// late-bound slot (the service needs the settings database the same
	// build opens); the service itself is constructed right after, once the
	// settings are available.
	scheduledSlot := &scheduled.Slot{}
	opts.ExtraTools = append(opts.ExtraTools, scheduled.TaskTools(scheduledSlot)...)
	// A2A side agents (design spec 2026-12-22-a2a-side-agents): the
	// delegation capability attaches as an empty shell here — the toolset
	// joins through agentbuild's A2A slot — and the runtime halves
	// (in-process executor over the Server, registry over the session
	// index) Store below, once the Server exists.
	a2aCap := &enginea2a.Capability{}
	opts.A2A = a2aCap
	var (
		ap *agentbuild.App
		st *settingsstore.Store
	)
	if err := report.Start("agent assembly", func() (string, error) {
		var err error
		ap, st, err = assembly.BuildAgent(ctx, opts, log)
		if err != nil {
			return "", err // ap stays nil; the model field would panic
		}
		return ap.Cfg.Model, nil
	}); err != nil {
		_ = hs.Close()
		return err
	}
	var scheduledSvc *scheduled.Service
	if st != nil && st.DB() != nil {
		if err := report.Start("scheduled tasks", func() (string, error) {
			scheduledSvc = scheduled.NewService(scheduled.NewWocadbBackend(st.DB()), scheduled.OwnerID(), nil)
			return "durable due-task delivery", nil
		}); err != nil {
			return err
		}
		scheduledSlot.Store(scheduledSvc)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	defer func() {
		for _, v := range slices.Backward(ap.Teardown) {
			v()
		}
	}()

	var native server.NativeAuth
	if authMode != "" && authMode != "local" {
		authProv, native, err = ed.Authn(st)
		if err != nil {
			_ = hs.Close()
			return err
		}
	}

	sessionDir := ServeSessionDir()
	// Message plane (design §5.4): the enterprise edition injects the
	// plane through Edition.Plane — its resolver reads the settings store
	// live, so console edits (mode / NATS URL / subject) apply to the very
	// next dispatch without a restart; the plane is a best-effort overlay
	// on top of the always-on PG queue. Personal deployments keep the
	// poll-only PG queue.
	var plane server.MsgPlane
	if ed.Plane != nil && st != nil {
		if err := report.Start("message plane", func() (string, error) {
			plane = ed.Plane(st, log)
			return "NATS overlay on the PG queue", nil
		}); err != nil {
			return err
		}
		report.StoppedWith("message plane", plane.Close)
	}
	if ed.OnSettings != nil {
		ed.OnSettings(st)
	}
	var runLedger *runstate.Ledger
	if db := st.DB(); db != nil {
		if err := report.Start("run ledger", func() (string, error) {
			runLedger, err = runstate.New(db)
			return "durable run state", err
		}); err != nil {
			_ = hs.Close()
			return fmt.Errorf("run ledger: %w", err)
		}
	}
	fsSvc := ed.FS
	if fsSvc == nil {
		fsSvc = defaultFS(addr)
	}
	srv := server.New(serveConfig(ap, st, serveForm{
		ed:             ed,
		authProv:       authProv,
		native:         native,
		runLedger:      runLedger,
		dispatchQueue:  dispatchQueue,
		runsOffHost:    runsOffHost,
		plane:          plane,
		fsSvc:          fsSvc,
		sessionDir:     sessionDir,
		grafanaURL:     os.Getenv("WOCA_GRAFANA_URL"),
		sandboxFlagged: opts.Sandbox != nil,
		scheduled:      scheduledSvc,
		a2aLoopback: func(mux *http.ServeMux) {
			// The A2A wire face mounts on the MAIN mux — no extra port.
			// The card advertises the fleet endpoint below this server's
			// own URL; discovery rides the standard well-known path. v1
			// mounts without its own auth scope: the personal posture's
			// local bind plus the deployment's transport security carry it
			// (a scoped A2A token lands with the EE assembly).
			h, err := hosta2a.LoopbackHandler(a2aCap, scheme+"://"+addr+"/a2a", log)
			if err != nil {
				a2aLog := logging.Component(log, "a2a")
				a2aLog.Warn().Err(err).Msg("a2a loopback face disabled")
				return
			}
			mux.Handle("/.well-known/agent-card.json", h)
			mux.Handle("/a2a", http.StripPrefix("/a2a", h))
			mux.Handle("/a2a/", http.StripPrefix("/a2a", h))
		},
	}))
	// The A2A runtime halves install after the Server exists: the registry
	// derives discovery from the session index, the in-process executor
	// drives side sessions through the Server's queue and wake driver.
	a2aReg := hosta2a.NewRegistry(srv)
	inprocExec := hosta2a.NewInproc(srv, log)
	a2aCap.Store(inprocExec, a2aReg.List())
	if cards := a2aReg.List(); len(cards) > 0 {
		report.Note("a2a side agents", fmt.Sprintf("fleet card with %d workspace skill(s)", len(cards)))
	}
	// Relay upgrade (personal posture, the relay-as-registry shape): when
	// this serve is fronted by a woca-relay, the executor wraps into
	// local-first routing — a workspace miss consults the relay's peer
	// directory and dials the named machine through the same relay — and
	// a ticker keeps the discovery cards current with peer liveness.
	if relayURL, relayKey := relayclient.ResolveConfig(st); relayURL != "" && relayKey != "" {
		dir := hosta2a.NewRelayDirectory(relayURL, relayKey, log)
		routing := hosta2a.NewRouting(inprocExec, dir, log)
		a2aCap.SetExecutor(routing)
		report.Note("a2a relay", relayURL)
		go func() {
			refresh := func() {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				a2aCap.SetCards(routing.RefreshCards(ctx, a2aReg.List()))
			}
			refresh()
			t := time.NewTicker(30 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					refresh()
				}
			}
		}()
	}
	real := http.Handler(srv.Handler())
	// HTTP span plane (obs): one telemetry span per request, attributed to
	// the service's registry identity — the counterpart of the chat/tool
	// spans. Optional-interface seam: plain-core Observability (personal
	// edition, or an edition that opts out, e.g. the bridge) simply lacks
	// the method.
	if hm, ok := obs.(interface {
		HTTPMiddleware() func(http.Handler) http.Handler
	}); ok {
		real = hm.HTTPMiddleware()(real)
	}
	if obs != nil {
		real = obs.Wrap(real)
	}
	swapHandler.Store(real)
	if ed.Handler != nil {
		ed.Handler(real)
	}

	url := scheme + "://" + addr
	report.Start("http server", func() (string, error) { return url, nil })
	if !noBrowser && ed.Static != nil {
		agentbuild.OpenBrowser(url)
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	if ed.Start != nil {
		go ed.Start(ctx, obs, st, log)
	}

	// Config-plane watcher (design §16.3/§16.7): the config service owns
	// settings writes now; rebuild the model/memory/debug-log hooks when
	// its writes move the generation fingerprint. The waiter's wake channel
	// turns the config plane's NATS push into an immediate rebuild; the
	// poll stays the safety net.
	var cfgWake <-chan struct{}
	if plane != nil {
		cfgWake = plane.Wake()
	}
	// Service run-state gauges (design §12.3): push the admission state
	// into the obs instruments on a short cadence so the series stay live.
	if obs != nil {
		go func() {
			tick := time.NewTicker(5 * time.Second)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					active, queued := srv.RunStateCounts()
					obs.SetRunState(int64(active), int64(queued))
				}
			}
		}()
	}

	rebuild := func() {
		feLog := logging.Component(log, "servefront")
		if err := ap.RebuildModel(); err != nil {
			feLog.Warn().Err(err).Msg("model hot-swap after config change failed")
		}
		if err := ap.RebuildMemory(); err != nil {
			feLog.Warn().Err(err).Msg("memory hot-swap after config change failed")
		}
		if ap.Agent != nil && ap.Agent.Obs() != nil {
			ap.Agent.Obs().SetEnabled(ap.Settings.Load().DebugLog)
		}
		for _, hook := range ap.Rebuild {
			if err := hook(); err != nil {
				feLog.Warn().Err(err).Msg("dependent assembly rebuild after config change failed")
			}
		}
	}
	// The registry runtime's generation (optional surface, the same
	// optional-interface pattern as the HTTP middleware seam above): the
	// embedded run loop's heartbeat carries it so the config plane sees
	// this scheduler at its current pack. Only the registry posture has
	// one.
	var nacosGen func() string
	if ed.Nacos != nil {
		// Full-stack posture: register with nacos (fail-closed — no
		// registry, no process) and take configuration from the
		// delivered pack. The PG settings watcher does not run.
		advertise := ed.Nacos.Advertise
		if advertise == "" {
			advertise = addr
		}
		rt, err := ed.Nacos.Build(*ed.Nacos, NacosWiring{
			St:        st,
			DB:        st.DB(),
			Identity:  settingswatch.Identity{ServiceID: "srv-" + shortHost(), Role: "server", Addr: advertise},
			OnChange:  rebuild,
			Advertise: advertise,
		}, log)
		if err != nil {
			return err
		}
		if err := rt.Start(ctx); err != nil {
			return err
		}
		if lg, ok := rt.(interface{ LastGeneration() string }); ok {
			nacosGen = lg.LastGeneration
		}
		go rt.Loop(ctx)
	} else {
		go settingswatch.Watch(ctx, st, st.DB(), settingswatch.Identity{
			ServiceID: "srv-" + shortHost(), Role: "server",
		}, log, cfgWake, rebuild)
	}

	// Embedded run loop seam (Edition.RunLoop): the edition's loop starts
	// here in its own goroutine, at startup's tail — after the registry
	// posture settled (the generation binding above is direct, and the
	// loop never starts on the fail-closed registry error path). Nil
	// keeps the personal posture: nothing claims the run queue here.
	if ed.RunLoop != nil {
		go ed.RunLoop(ctx, RunLoopDeps{
			Agent: ap.Agent, Settings: st, Ledger: runLedger,
			Plane: plane, SessionDir: sessionDir, Obs: obs, Log: log,
			NacosGeneration: nacosGen,
		})
	}

	err = srv.ServeStarted(ctx, hs, serveErr)
	report.Shutdown()
	return err
}

// defaultFS wires the folder-browser service for a serve bind: loopback
// binds keep the permissive whole-filesystem posture (§4.3 — the local
// single-user experience stays unchanged); any wider bind jails browsing
// to WOCA_FS_ROOTS or the home directory.
func defaultFS(addr string) *fsb.Service {
	roots := []string{}
	if v := os.Getenv("WOCA_FS_ROOTS"); v != "" {
		roots = filepath.SplitList(v)
	}
	return fsb.New(roots, isLoopbackBind(addr))
}

func isLoopbackBind(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if host == "" {
		return false // ":port" binds every interface
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// shortHost returns this machine's short hostname for service identities.
func shortHost() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "unknown"
	}
	if i := strings.IndexByte(host, '.'); i > 0 {
		return host[:i]
	}
	return host
}

// startingHandler serves the window between the port bind and the agent
// becoming ready: health keeps the webd readiness probe (and load
// balancers) happy, other API routes report 503, and the UI reloads itself
// until boot completes.
func startingHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/health" {
		payload := map[string]any{"ok": true, "starting": true}
		if u := os.Getenv("WOCA_GRAFANA_URL"); u != "" {
			payload["grafana_url"] = u
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(payload)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		w.Header().Set("Content-Type", "application/json")
		http.Error(w, `{"error":"starting"}`, http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, `<!doctype html><meta http-equiv="refresh" content="1"><title>woca starting…</title><p>woca is starting…</p>`)
}
