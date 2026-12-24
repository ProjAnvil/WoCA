// Package applecontainer is the sandbox partner for the woca engine:
// a per-run Linux micro-VM executor driven through the CLI of Apple's
// open-source container framework (github.com/apple/container, macOS on
// Apple Silicon). The workspace is bind-mounted at /workspace, the
// network posture is "none" (loopback only, no egress), the file plane
// is jailed to the workspace, and the container is destroyed on Close —
// commands execute behind a hypervisor boundary.
//
// The battery implements the engine's executor.Executor interface (the
// same contract the local and remote-sandbox executors implement) and is
// injected run-scoped through runexec.WithRunExecutor, so tools, hooks
// and background shells resolve it identically; executor.IsSandbox
// recognizes it through its IsSandbox method. Probe reports whether the
// host can run it (platform gate plus container CLI lookup and version
// check).
//
// Importing this package adds no dependency beyond the engine interface
// — the driver is the external container CLI, invoked as a subprocess;
// non-darwin hosts simply get an unsupported Probe verdict.

package applecontainer

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/projanvil/woca/engine/platform/executor"
)

// The local VM sandbox (Apple's open-source container framework, driven
// through its CLI): one persistent Linux micro-VM per run, the run's
// workspace bind-mounted at /workspace, every agent-visible command an
// exec inside it. The isolation boundary is the hypervisor (each
// container is its own VM), so the executor keeps no network egress (the
// default network posture is "none") and jails the file plane to the
// workspace. Host-side plugin runtimes, MCP stdio servers and LSP keep
// running on the build-time local executor — the sandbox is scoped per
// run via runexec.WithRunExecutor, mirroring the EE worker's per-run
// sandbox provisioning.

// DefaultImage is the OCI image used when the config's Image field
// is empty: Debian slim ships bash and the coreutils the shell
// tool assumes (Alpine has no bash).
const DefaultImage = "docker.io/library/debian:bookworm-slim"

// DefaultMemory is the per-sandbox VM memory allocation. The
// CLI's own default (1 GiB) is too small for build workloads; the
// allocation balloons, so an idle sandbox holds far less resident.
const DefaultMemory int64 = 4 << 30

// localVMRoot is the sandbox-internal mount point of the host workspace.
const localVMRoot = "/workspace"

// pipeWaitDelay bounds how long Wait stays blocked after the CLI process
// exited while a surviving grandchild still holds the pipes — mirroring
// the local executor's constant off the same exported KillGrace so the
// two backends behave identically.
const pipeWaitDelay = executor.KillGrace + time.Second

// localVMCLIVar overrides the container CLI path (same pattern as the
// scv-bin autodetect seam).
const localVMCLIVar = "WOCA_CONTAINER_CLI"

// Status reports whether this machine can run the local VM
// sandbox. Reason is empty when Supported and carries an actionable
// message otherwise.
type Status struct {
	Supported  bool
	Reason     string
	CLIPath    string
	CLIVersion string
}

// Config configures one sandbox instance (one run).
type Config struct {
	// Image is the OCI image reference for the sandbox root filesystem.
	// Empty means DefaultImage.
	Image string
	// HostRoot is the absolute host workspace path bind-mounted at
	// /workspace; the file plane is jailed to it.
	HostRoot string
	// CLI overrides the container CLI path; empty resolves the
	// WOCA_CONTAINER_CLI environment value, then "container" on PATH.
	CLI string
	// Network is the container network attachment; empty means "none"
	// (loopback only, no egress).
	Network string
	// MemoryBytes is the VM memory allocation; 0 means
	// DefaultMemory.
	MemoryBytes int64
	// UID/GID is the guest identity for sandbox processes so files the
	// sandbox writes on the bind mount land owned by the host user. Zero
	// values default to the current host uid/gid.
	UID int
	GID int
}

// LocalVM is an executor.Executor backed by a persistent container from Apple's
// container framework. The container is provisioned lazily on first use
// and destroyed by Close; IsSandbox reports true so the host-bound
// surfaces (file-history undo, worktree switching, MCP stdio, LSP) keep
// their sandbox-run degradation.
type LocalVM struct {
	cli       string
	image     string
	hostRoot  string
	network   string
	memory    int64
	uid, gid  int
	id        string
	ensureIn  sync.Once
	ensureErr error
	closeOnce sync.Once
}

// compile-time interface checks.
var (
	_ executor.Executor             = (*LocalVM)(nil)
	_ interface{ IsSandbox() bool } = (*LocalVM)(nil)
	_ interface{ Close() error }    = (*LocalVM)(nil)
)

// localVMPlatformGate reports the unsupported reason for this platform
// (empty = supported). It is a variable so tests can exercise the
// supported posture on any OS; production pins the container
// framework's requirements — macOS on Apple Silicon.
var localVMPlatformGate = func() string {
	if runtime.GOOS != "darwin" {
		return "the local sandbox requires macOS (Apple's container framework)"
	}
	if runtime.GOARCH != "arm64" {
		return "the local sandbox requires Apple Silicon"
	}
	return ""
}

// Probe reports whether the local VM sandbox can run here: the
// platform gate plus the container CLI lookup and a version check (the
// CLI's compatibility promise is per major version; 1.x is the tested
// surface). The probe is advisory for capability surfaces — provisioning
// re-validates fail-closed.
func Probe(cliOverride string) Status {
	if reason := localVMPlatformGate(); reason != "" {
		return Status{Supported: false, Reason: reason}
	}
	cli := cliOverride
	if cli == "" {
		cli = os.Getenv(localVMCLIVar)
	}
	if cli == "" {
		var err error
		cli, err = exec.LookPath("container")
		if err != nil {
			return Status{
				Supported: false,
				Reason:    "the container CLI was not found: brew install container (or set " + localVMCLIVar + ")",
			}
		}
	} else if _, err := os.Stat(cli); err != nil {
		return Status{
			Supported: false,
			Reason:    "the container CLI override " + cli + " does not exist (fix " + localVMCLIVar + " or brew install container)",
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := runLocalVMCommand(ctx, cli, nil, "--version")
	if err != nil {
		return Status{
			Supported: false,
			Reason:    fmt.Sprintf("container CLI check failed: %v", err),
			CLIPath:   cli,
		}
	}
	ver, ok := parseLocalVMVersion(string(out))
	if !ok {
		return Status{
			Supported: false,
			Reason:    fmt.Sprintf("unrecognized container CLI version output: %q", strings.TrimSpace(string(out))),
			CLIPath:   cli,
		}
	}
	if ver[0] != 1 {
		return Status{
			Supported: false,
			Reason:    fmt.Sprintf("container CLI version %d.%d.%d is not supported (tested against 1.x)", ver[0], ver[1], ver[2]),
			CLIPath:   cli,
		}
	}
	return Status{
		Supported:  true,
		CLIPath:    cli,
		CLIVersion: fmt.Sprintf("%d.%d.%d", ver[0], ver[1], ver[2]),
	}
}

// versionRE matches the CLI's "--version" output, e.g.
// "container CLI version 1.8.0 (build: release, commit: unspeci)".
var localVMVersionRE = regexp.MustCompile(`version (\d+)\.(\d+)\.(\d+)`)

// parseLocalVMVersion extracts the [major, minor, patch] triple from a
// container CLI version string.
func parseLocalVMVersion(s string) ([3]int, bool) {
	m := localVMVersionRE.FindStringSubmatch(s)
	if m == nil {
		return [3]int{}, false
	}
	var ver [3]int
	for i := 0; i < 3; i++ {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return [3]int{}, false
		}
		ver[i] = n
	}
	return ver, true
}

// New validates the configuration and returns the executor. The
// container itself is created lazily on first use so an unused sandbox
// costs nothing.
func New(cfg Config) (*LocalVM, error) {
	if cfg.HostRoot == "" {
		return nil, errors.New("local sandbox: host root is required")
	}
	if !filepath.IsAbs(cfg.HostRoot) {
		return nil, fmt.Errorf("local sandbox: host root %q must be absolute", cfg.HostRoot)
	}
	cli := cfg.CLI
	if cli == "" {
		cli = os.Getenv(localVMCLIVar)
	}
	if cli == "" {
		var err error
		cli, err = exec.LookPath("container")
		if err != nil {
			return nil, errors.New("local sandbox: the container CLI was not found (brew install container)")
		}
	}
	image := cfg.Image
	if image == "" {
		image = DefaultImage
	}
	network := cfg.Network
	if network == "" {
		network = "none"
	}
	memory := cfg.MemoryBytes
	if memory <= 0 {
		memory = DefaultMemory
	}
	uid, gid := cfg.UID, cfg.GID
	if uid == 0 && gid == 0 {
		uid, gid = os.Getuid(), os.Getgid()
	}
	return &LocalVM{
		cli:      cli,
		image:    image,
		hostRoot: filepath.Clean(cfg.HostRoot),
		network:  network,
		memory:   memory,
		uid:      uid,
		gid:      gid,
	}, nil
}

// IsSandbox marks the local VM executor for executor.IsSandbox.
func (v *LocalVM) IsSandbox() bool { return true }

// runLocalVMCommand runs the CLI once, capturing both streams. A
// non-zero exit is returned as an error carrying the stderr snippet;
// callers that need the exit code as data (exec passthrough) use
// runLocalVMExec instead.
func runLocalVMCommand(ctx context.Context, cli string, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, cli, args...)
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return stdout.Bytes(), ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
				msg = fmt.Sprintf("exit status %d", exitErr.ExitCode())
			} else {
				msg = err.Error()
			}
		}
		return stdout.Bytes(), fmt.Errorf("container %s: %s", args[0], msg)
	}
	return stdout.Bytes(), nil
}

// ensure provisions the container: create (bind mount, resource limits,
// network posture, guest identity) then start. The first create on a new
// image also pulls and unpacks it, which can take minutes — the context
// carries no hidden deadline.
func (v *LocalVM) ensure(ctx context.Context) error {
	v.ensureIn.Do(func() {
		name := "woca-sbx-" + randomID()
		args := []string{
			"create", "--name", name,
			"-v", v.hostRoot + ":" + localVMRoot,
			"-m", strconv.FormatInt(v.memory/(1<<20), 10) + "M",
			"--network", v.network,
			"-u", fmt.Sprintf("%d:%d", v.uid, v.gid),
			"-w", localVMRoot,
			"--label", "woca-sandbox=run",
			v.image, "sleep", "infinity",
		}
		if _, err := runLocalVMCommand(ctx, v.cli, nil, args...); err != nil {
			v.ensureErr = fmt.Errorf("local sandbox: create: %w", err)
			return
		}
		if _, err := runLocalVMCommand(ctx, v.cli, nil, "start", name); err != nil {
			// Best-effort cleanup so a failed start leaves no stopped
			// container behind.
			_, _ = runLocalVMCommand(context.Background(), v.cli, nil, "rm", name)
			v.ensureErr = fmt.Errorf("local sandbox: start: %w", err)
			return
		}
		v.id = name
	})
	if v.ensureErr != nil {
		return v.ensureErr
	}
	if v.id == "" {
		return errors.New("local sandbox: container was closed")
	}
	return nil
}

// Close kills and removes the container. Safe to call multiple times;
// errors are returned but the sandbox is considered gone.
func (v *LocalVM) Close() error {
	var err error
	v.closeOnce.Do(func() {
		if v.id == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, e := runLocalVMCommand(ctx, v.cli, nil, "kill", v.id); e != nil {
			err = fmt.Errorf("local sandbox: kill: %w", e)
		}
		if _, e := runLocalVMCommand(ctx, v.cli, nil, "rm", v.id); e != nil && err == nil {
			err = fmt.Errorf("local sandbox: rm: %w", e)
		}
		v.id = ""
	})
	return err
}

// randomID returns a short hex suffix for container names.
func randomID() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(b)
}

// toGuest maps a host path under the workspace to its sandbox form.
// Empty input maps to the workspace root. Paths outside the workspace
// return an error — the sandbox is jailed, there is no passthrough.
func (v *LocalVM) toGuest(path string) (string, error) {
	if path == "" {
		return localVMRoot, nil
	}
	p := filepath.Clean(path)
	if p == v.hostRoot {
		return localVMRoot, nil
	}
	if after, ok := strings.CutPrefix(filepath.ToSlash(p), filepath.ToSlash(v.hostRoot)+"/"); ok {
		return localVMRoot + "/" + after, nil
	}
	return "", fmt.Errorf("local sandbox: path %q is outside the workspace %q", path, v.hostRoot)
}

// jailFile validates that a file-plane path is inside the workspace and
// returns its cleaned host form.
func (v *LocalVM) jailFile(path string) (string, error) {
	p, err := v.toGuest(path)
	if err != nil {
		return "", err
	}
	if p == localVMRoot {
		return v.hostRoot, nil
	}
	return filepath.Join(v.hostRoot, filepath.FromSlash(strings.TrimPrefix(p, localVMRoot+"/"))), nil
}

// execArgs assembles the exec CLI arguments for one command: guest
// identity, environment, working directory, then the argv itself.
func (v *LocalVM) execArgs(req executor.ExecRequest) ([]string, error) {
	dir, err := v.toGuest(req.Dir)
	if err != nil {
		return nil, err
	}
	args := []string{"exec", "-u", fmt.Sprintf("%d:%d", v.uid, v.gid), "-w", dir}
	for _, kv := range req.Env {
		args = append(args, "-e", kv)
	}
	return args, nil
}

// Exec runs one command inside the sandbox. A non-zero exit is reported
// via executor.ExecResult.ExitCode, not as an error — the CLI propagates the
// command's exit status.
func (v *LocalVM) Exec(ctx context.Context, req executor.ExecRequest) (executor.ExecResult, error) {
	if err := ctx.Err(); err != nil {
		return executor.ExecResult{}, err
	}
	prefix, err := v.execArgs(req)
	if err != nil {
		return executor.ExecResult{}, err
	}
	if err := v.ensure(ctx); err != nil {
		return executor.ExecResult{}, err
	}
	argv := append(append(prefix, v.id), req.Name)
	argv = append(argv, req.Args...)
	cmd := exec.CommandContext(ctx, v.cli, argv...)
	cmd.Stdin = bytes.NewReader(req.Stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	res := executor.ExecResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	if err == nil {
		return res, nil
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && ctx.Err() == nil {
		res.ExitCode = exitErr.ExitCode()
		return res, nil
	}
	return res, fmt.Errorf("local sandbox: exec: %w", err)
}

// localVMProcess adapts the CLI process behind one sandbox Start call.
// Killing it terminates the CLI process; the guest exec session ends
// with it, and the container teardown (run end) is the hard guarantee
// that nothing survives the sandbox.
type localVMProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Reader
}

func (p *localVMProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *localVMProcess) Stdout() io.Reader     { return p.stdout }

func (p *localVMProcess) Wait() error {
	err := p.cmd.Wait()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return &executor.ExitError{Code: exitErr.ExitCode()}
	}
	return err
}

func (p *localVMProcess) Kill() error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}

// Start launches a long-running command inside the sandbox with its
// standard input kept open (background shells). The CLI forwards the
// streams; a context cancellation or Kill terminates the CLI process and
// with it the guest exec session.
func (v *LocalVM) Start(ctx context.Context, req executor.ExecRequest, opts executor.StartOptions) (executor.Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	prefix, err := v.execArgs(req)
	if err != nil {
		return nil, err
	}
	if err := v.ensure(ctx); err != nil {
		return nil, err
	}
	// -i keeps the guest process's stdin open for the CLI's lifetime.
	argv := append(append(append(prefix, "-i"), v.id), req.Name)
	argv = append(argv, req.Args...)
	cmd := exec.CommandContext(ctx, v.cli, argv...)
	cmd.WaitDelay = pipeWaitDelay
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	var stdout io.Reader
	if opts.Stdout != nil {
		cmd.Stdout = opts.Stdout
	} else if stdout, err = cmd.StdoutPipe(); err != nil {
		return nil, err
	}
	cmd.Stderr = opts.Stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("local sandbox: start: %w", err)
	}
	return &localVMProcess{cmd: cmd, stdin: stdin, stdout: stdout}, nil
}

// ReadFile reads the whole file at path, jailed to the workspace. The
// bind mount makes host-side access byte-identical to the sandbox view.
func (v *LocalVM) ReadFile(ctx context.Context, path string) ([]byte, error) {
	p, err := v.jailFile(path)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

// WriteFile writes data to path, jailed to the workspace.
func (v *LocalVM) WriteFile(ctx context.Context, path string, data []byte, perm fs.FileMode) error {
	p, err := v.jailFile(path)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.WriteFile(p, data, perm)
}

// MkdirAll creates path and missing parents, jailed to the workspace.
func (v *LocalVM) MkdirAll(ctx context.Context, path string, perm fs.FileMode) error {
	p, err := v.jailFile(path)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.MkdirAll(p, perm)
}

// Stat returns file information for path, jailed to the workspace.
func (v *LocalVM) Stat(ctx context.Context, path string) (fs.FileInfo, error) {
	p, err := v.jailFile(path)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return os.Stat(p)
}

// Glob returns paths matching pattern, jailed to the workspace. The
// pattern's literal root prefix must be inside the workspace; results
// are host paths.
func (v *LocalVM) Glob(ctx context.Context, pattern string) ([]string, error) {
	if _, err := v.jailFile(pattern); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return filepath.Glob(pattern)
}

// Grep walks root, jailed to the workspace, delegating to the local
// implementation's walker (the bind mount makes it equivalent).
func (v *LocalVM) Grep(ctx context.Context, root string, pattern *regexp.Regexp) ([]executor.GrepMatch, error) {
	p, err := v.jailFile(root)
	if err != nil {
		return nil, err
	}
	return (&executor.Local{}).Grep(ctx, p, pattern)
}
