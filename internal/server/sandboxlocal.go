package server

// Per-run local VM sandbox (personal edition): when the
// local-sandbox-enabled setting is on and the machine supports Apple's
// container framework, every server-started run executes its
// agent-visible commands inside a dedicated Linux micro-VM — the
// workspace bind-mounted at /workspace, no network egress, the file
// plane jailed to the workspace. The sandbox rides the run context via
// runexec (the same per-run decoration the EE worker applies), so tools,
// hooks and background shells resolve it identically, and the run's
// terminal event destroys the container.

import (
	"context"
	"fmt"

	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/runexec"
	"github.com/projanvil/woca/partners/sandbox/applecontainer"
)

// decorateRunSandbox provisions the run's local VM sandbox when the
// settings enable it, returning the decorated context plus the teardown
// that destroys the sandbox. Nil teardown means the run executes
// without a local sandbox. Every enabled-but-broken posture fails the
// run with an actionable error: no silent local fallback.
//
// The off-host postures own sandboxing elsewhere — dispatched runs
// execute on workers with their own backend, and a bound
// sandbox-endpoint form (WOCA_SANDBOX_ENDPOINT) already routes the
// process executor remotely — so the local VM never stacks on top.
func (s *Server) decorateRunSandbox(ctx context.Context, workspace string) (context.Context, func(), error) {
	if s.settings == nil {
		return ctx, nil, nil
	}
	if !s.settings.Load().LocalSandboxEnabled {
		return ctx, nil, nil
	}
	if s.dispatch || (s.sandboxEndpoint != nil && s.sandboxEndpoint() != "") {
		return ctx, nil, nil
	}
	if workspace == "" {
		workspace = s.workdir
	}
	if s.localSandboxProbe == nil {
		return ctx, nil, fmt.Errorf("local sandbox: enabled but this build does not support it")
	}
	status := s.localSandboxProbe()
	if !status.Supported {
		return ctx, nil, fmt.Errorf("local sandbox: enabled but unavailable: %s", status.Reason)
	}
	image := s.settings.Load().LocalSandboxImage
	if image == "" {
		image = applecontainer.DefaultImage
	}
	newFn := s.localSandboxNew
	if newFn == nil {
		newFn = func(cfg applecontainer.Config) (executor.Executor, error) {
			return applecontainer.New(cfg)
		}
	}
	x, err := newFn(applecontainer.Config{Image: image, HostRoot: workspace})
	if err != nil {
		return ctx, nil, fmt.Errorf("local sandbox: %w", err)
	}
	teardown := func() { _ = closeLocalSandbox(x) }
	s.log.Info().Str("image", image).Str("workspace", workspace).Msg("run sandbox provisioned (local VM)")
	return runexec.WithRunExecutor(ctx, x), teardown, nil
}

// closeLocalSandbox destroys a provisioned sandbox when it supports it.
func closeLocalSandbox(x executor.Executor) error {
	if c, ok := x.(interface{ Close() error }); ok {
		return c.Close()
	}
	return nil
}
