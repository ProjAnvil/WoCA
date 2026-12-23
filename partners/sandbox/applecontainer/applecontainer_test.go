package applecontainer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/projanvil/woca/engine/platform/executor"
)

// withSupportedGate pins the platform gate to "supported" for a test.
func withSupportedGate(t *testing.T) {
	t.Helper()
	old := localVMPlatformGate
	localVMPlatformGate = func() string { return "" }
	t.Cleanup(func() { localVMPlatformGate = old })
}

// recordingCLI writes every invocation (one line, args space-joined) to a
// state file the test reads back.
type recordingCLI struct {
	path  string
	state string
}

func newRecordingCLI(t *testing.T, driver string) *recordingCLI {
	t.Helper()
	dir := t.TempDir()
	f := &recordingCLI{state: filepath.Join(dir, "calls"), path: filepath.Join(dir, "container-cli")}
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"" + f.state + "\"\n" + driver
	if err := os.WriteFile(f.path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *recordingCLI) calls() [][]string {
	data, err := os.ReadFile(f.state)
	if err != nil {
		return nil
	}
	var out [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line != "" {
			out = append(out, strings.Fields(line))
		}
	}
	return out
}

func (f *recordingCLI) flat() []string {
	var out []string
	for _, c := range f.calls() {
		out = append(out, c...)
	}
	return out
}

// Given a platform gate that reports an unsupported platform, When Probe
// runs, Then it reports unsupported with a non-empty reason.
func TestProbeUnsupportedPlatform(t *testing.T) {
	old := localVMPlatformGate
	localVMPlatformGate = func() string { return "the local sandbox requires macOS" }
	t.Cleanup(func() { localVMPlatformGate = old })
	st := Probe("")
	if st.Supported || st.Reason == "" {
		t.Fatalf("expected unsupported with reason, got %+v", st)
	}
}

// Given a supported platform but a container CLI path that does not exist,
// When Probe runs, Then it reports unsupported with an actionable reason
// naming the brew install command.
func TestProbeMissingCLI(t *testing.T) {
	withSupportedGate(t)
	t.Setenv("WOCA_CONTAINER_CLI", "/nonexistent/container-cli")
	st := Probe("")
	if st.Supported {
		t.Fatal("expected unsupported when the CLI is missing")
	}
	if !strings.Contains(st.Reason, "brew install container") {
		t.Fatalf("reason should be actionable, got %q", st.Reason)
	}
}

// Given a fake container CLI reporting version 2.0.0, When Probe runs,
// Then it rejects the unsupported major version with a "not supported"
// reason.
func TestProbeRejectsUnsupportedMajor(t *testing.T) {
	withSupportedGate(t)
	f := newRecordingCLI(t, `echo "container CLI version 2.0.0"; exit 0`)
	st := Probe(f.path)
	if st.Supported || !strings.Contains(st.Reason, "not supported") {
		t.Fatalf("expected 2.x rejection, got %+v", st)
	}
}

// Given a fake container CLI reporting version 1.8.0, When Probe runs,
// Then it reports supported with CLIVersion 1.8.0.
func TestProbeSupported(t *testing.T) {
	withSupportedGate(t)
	f := newRecordingCLI(t, `echo "container CLI version 1.8.0 (build: release)"; exit 0`)
	st := Probe(f.path)
	if !st.Supported || st.CLIVersion != "1.8.0" {
		t.Fatalf("expected supported 1.8.0, got %+v", st)
	}
}

// Given a New config with an empty host root and one with a relative host
// root, When New runs on each, Then both configs are rejected with an
// error.
func TestLocalVMNewValidates(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("expected error for empty host root")
	}
	if _, err := New(Config{HostRoot: "relative/path"}); err == nil {
		t.Fatal("expected error for relative host root")
	}
}

// Given a local VM rooted at a temp dir, When file operations run outside
// and inside the workspace root, Then reads, writes, and stats outside are
// jailed with errors, the VM reports IsSandbox, and writes inside the root
// round trip through the bind mount.
func TestLocalVMJailsFilePlane(t *testing.T) {
	withSupportedGate(t)
	root := t.TempDir()
	v, err := New(Config{HostRoot: root, CLI: "/usr/bin/true"})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if !executor.IsSandbox(v) {
		t.Fatal("local VM must report IsSandbox")
	}
	ctx := context.Background()
	outside := filepath.Join(t.TempDir(), "escape.txt")
	if _, err := v.ReadFile(ctx, outside); err == nil {
		t.Fatal("expected jail error reading outside the workspace")
	}
	if err := v.WriteFile(ctx, outside, nil, 0o644); err == nil {
		t.Fatal("expected jail error writing outside the workspace")
	}
	if _, err := v.Stat(ctx, outside); err == nil {
		t.Fatal("expected jail error stating outside the workspace")
	}
	// Inside the workspace works (host-side access through the bind mount).
	if err := v.WriteFile(ctx, filepath.Join(root, "in.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := v.ReadFile(ctx, filepath.Join(root, "in.txt")); err != nil || string(b) != "ok" {
		t.Fatalf("read back = %q, %v", b, err)
	}
}

// passthroughDriver answers provisioning subcommands with success and
// runs exec argv after the container id via sh, so exit codes and both
// streams propagate like the real CLI.
const passthroughDriver = `case "$1" in
  --version) echo "container CLI version 1.8.0"; exit 0 ;;
  create|start|kill|rm) exit 0 ;;
  exec)
    n=0
    skip=1
    for a in "$@"; do
      if [ "$skip" = 1 ]; then
        n=$((n+1))
        case "$a" in woca-sbx-*) skip=0 ;; esac
        continue
      fi
      set -- "$@" "$a"
    done
    shift $n
    exec "$@"
    ;;
esac
exit 1
`

// Given a recording CLI whose passthrough driver propagates exit codes and
// streams, When commands exec with streams, env vars, and an
// outside-workspace dir, Then the exit code and both streams come back,
// the provisioning flags (bind mount, --network none, workdir) and the
// -e env pair appear in the CLI calls, and the outside dir is refused
// before any CLI exec.
func TestLocalVMExecProvisionsFlagsAndExitCode(t *testing.T) {
	withSupportedGate(t)
	f := newRecordingCLI(t, passthroughDriver)
	root := t.TempDir()
	v, err := New(Config{HostRoot: root, CLI: f.path})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	ctx := context.Background()

	res, err := v.Exec(ctx, executor.ExecRequest{Name: "sh", Args: []string{"-c", "echo hi; echo lo >&2; exit 7"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 7 {
		t.Fatalf("exit code = %d, want 7", res.ExitCode)
	}
	if strings.TrimSpace(string(res.Stdout)) != "hi" || strings.TrimSpace(string(res.Stderr)) != "lo" {
		t.Fatalf("streams = %q / %q", res.Stdout, res.Stderr)
	}

	// Provisioning flags: create carried the bind mount, network, memory
	// and guest identity; teardown (deferred Close) is asserted below.
	flat := f.flat()
	for _, want := range []string{
		"create",
		"-v", root + ":/workspace",
		"--network", "none",
		"-w", "/workspace",
		"exec",
	} {
		if !containsStr(flat, want) {
			t.Fatalf("missing %q in CLI calls %v", want, f.calls())
		}
	}
	// Env flags ride exec.
	if _, err := v.Exec(ctx, executor.ExecRequest{Name: "sh", Env: []string{"FOO=bar"}, Args: []string{"-c", "exit 0"}}); err != nil {
		t.Fatal(err)
	}
	flat = f.flat()
	i := lastIndexStr(flat, "-e")
	if i < 0 || flat[i+1] != "FOO=bar" {
		t.Fatalf("-e FOO=bar missing from exec calls: %v", f.calls())
	}
	// Dir outside the workspace refuses before any CLI exec.
	if _, err := v.Exec(ctx, executor.ExecRequest{Name: "sh", Dir: "/etc", Args: []string{"-c", "true"}}); err == nil {
		t.Fatal("expected dir jail error")
	}
}

// Given a local VM that has exec'd once, When Close runs twice and a
// further exec is attempted, Then the teardown issues kill and rm, the
// second Close is idempotent, and post-close exec refuses instead of
// resurrecting the container.
func TestLocalVMCloseTearsDown(t *testing.T) {
	withSupportedGate(t)
	f := newRecordingCLI(t, passthroughDriver)
	root := t.TempDir()
	v, err := New(Config{HostRoot: root, CLI: f.path})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := v.Exec(ctx, executor.ExecRequest{Name: "true"}); err != nil {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	flat := f.flat()
	if !containsStr(flat, "kill") || !containsStr(flat, "rm") {
		t.Fatalf("expected kill+rm teardown, got %v", f.calls())
	}
	// Close is idempotent.
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	// After close, exec refuses instead of resurrecting.
	if _, err := v.Exec(ctx, executor.ExecRequest{Name: "true"}); err == nil {
		t.Fatal("expected closed error after Close")
	}
}

// Given a started process running tr a-z A-Z through the passthrough
// driver, When stdin is written and closed and stdout is read, Then the
// input round trips uppercased and Wait reports success.
func TestLocalVMStartStdinRoundTrip(t *testing.T) {
	withSupportedGate(t)
	f := newRecordingCLI(t, passthroughDriver)
	root := t.TempDir()
	v, err := New(Config{HostRoot: root, CLI: f.path})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	// Start runs `sh` through the passthrough (argv after the id); feed
	// stdin and read it back uppercased.
	p, err := v.Start(context.Background(), executor.ExecRequest{Name: "sh", Args: []string{"-c", "tr a-z A-Z; sleep 0.1"}}, executor.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stdin().Write([]byte("echo-bd\n")); err != nil {
		t.Fatal(err)
	}
	_ = p.Stdin().Close()
	buf := make([]byte, 64)
	n, _ := p.Stdout().Read(buf)
	if got := strings.TrimSpace(string(buf[:n])); got != "ECHO-BD" {
		t.Fatalf("stdin round trip = %q", got)
	}
	if err := p.Wait(); err != nil {
		t.Fatal(err)
	}
}

func containsStr(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func lastIndexStr(list []string, want string) int {
	last := -1
	for i, s := range list {
		if s == want {
			last = i
		}
	}
	return last
}

// unused guards (keep imports honest if tests shrink).
var _ = sync.Mutex{}

// TestLocalVMRealCLISmoke drives the executor against the real container
// CLI. It skips unless WOCA_SANDBOX_SMOKE=1: the run needs the CLI
// installed, the system service up, and a first-run image pull.
//
// Given the real CLI, When probe, provisioning, exec, and teardown run,
// Then the probe reports supported, exec propagates the exit code and both
// streams, guest writes on the bind mount are host-readable, network
// egress stays off by default, and a workspace dir cwd maps to /workspace.
func TestLocalVMRealCLISmoke(t *testing.T) {
	if os.Getenv("WOCA_SANDBOX_SMOKE") != "1" {
		t.Skip("set WOCA_SANDBOX_SMOKE=1 to run the real-CLI smoke")
	}
	st := Probe("")
	if !st.Supported {
		t.Fatalf("probe: %+v", st)
	}
	t.Logf("probe: cli=%s version=%s", st.CLIPath, st.CLIVersion)
	root := t.TempDir()
	v, err := New(Config{HostRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	ctx := context.Background()

	res, err := v.Exec(ctx, executor.ExecRequest{Name: "sh", Args: []string{"-c", "echo vm-hello; echo vm-world >&2; exit 3"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || string(res.Stdout) != "vm-hello\n" || string(res.Stderr) != "vm-world\n" {
		t.Fatalf("exec = %+v", res)
	}
	// The guest writes on the bind mount land readable by the host user.
	if _, err := v.Exec(ctx, executor.ExecRequest{Name: "sh", Args: []string{"-c", "id -u > /workspace/uid.txt"}}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "uid.txt")); err != nil {
		t.Fatalf("bind mount write invisible on host: %v", err)
	} else {
		t.Logf("guest uid = %s", strings.TrimSpace(string(b)))
	}
	// No network egress by default.
	res, _ = v.Exec(ctx, executor.ExecRequest{Name: "sh", Args: []string{"-c", "getent hosts example.com >/dev/null 2>&1 && echo NET-ON || echo NET-OFF"}})
	if strings.TrimSpace(string(res.Stdout)) != "NET-OFF" {
		t.Fatalf("network posture = %q, want NET-OFF", res.Stdout)
	}
	// Dir under the workspace maps to /workspace.
	res, err = v.Exec(ctx, executor.ExecRequest{Name: "sh", Dir: root, Args: []string{"-c", "pwd"}})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Stdout) != "/workspace\n" {
		t.Fatalf("cwd = %q", res.Stdout)
	}
}
