package scvidx

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeScv writes a shell script masquerading as the scv CLI: it records
// its argv to a file and emits the given stdout lines before exiting.
func fakeScv(t *testing.T, stdout string, exit int) (bin string, argvFile string) {
	t.Helper()
	dir := t.TempDir()
	bin = filepath.Join(dir, "scv")
	argvFile = filepath.Join(dir, "argv")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > %[2]q
cat <<'EOF'
%[3]s
EOF
exit %[4]d
`, bin, argvFile, stdout, exit)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, argvFile
}

// Given a fake scv binary emitting JSONL events (plus human noise) that
// ends in a done job_result with an output_dir and one doc, When Run
// executes it, Then the result is StateDone carrying the output dir, docs,
// and the parsed event count, and the argv carries the workspace, project,
// scv-home, quiet, skip-unchanged, provider/model/lang flags and the
// API-key env var name — never the key itself.
func TestRunParsesDoneContract(t *testing.T) {
	home := t.TempDir()
	outDir := filepath.Join(home, "analysis", "demo")
	readme := filepath.Join(outDir, "SUMMARY.md")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(readme, []byte("# summary\nthe code"), 0o644); err != nil {
		t.Fatal(err)
	}
	events := fmt.Sprintf(`{"id":"j_1","seq":1,"ts":"2026-12-14T00:00:00Z","type":"stage_started","stage":"checking"}
{"id":"j_1","seq":2,"ts":"2026-12-14T00:00:01Z","type":"stage_finished","stage":"checking"}
human noise on stdout is skipped
{"id":"j_1","seq":3,"ts":"2026-12-14T00:00:02Z","type":"job_result","stage":"done","detail":{"state":"done","output_dir":%q,"docs":[%q]}}
`, outDir, readme)
	bin, argvFile := fakeScv(t, events, 0)
	ws := t.TempDir()

	res := Run(t.Context(), RunInput{
		Workspace: ws, Project: "demo", ScvHome: home, Bin: bin,
		Provider: "anthropic", Model: "claude-x", APIKey: "k", Lang: "en",
	})
	if res.State != StateDone || res.Err != nil {
		t.Fatalf("run = %+v", res)
	}
	if res.OutputDir != outDir || len(res.Docs) != 1 || res.Docs[0] != readme {
		t.Fatalf("result = %+v", res)
	}
	if res.Events != 3 {
		t.Fatalf("events = %d", res.Events)
	}

	// The model key travels by environment variable, never argv; the
	// quiet and skip-unchanged flags are present.
	argv, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Fields(string(argv))
	joined := " " + strings.Join(args, " ") + " "
	for _, want := range []string{
		" run ", " " + ws + " ", " --project demo ", " --scv-home ", " --skip-unchanged ",
		" --quiet ", " --provider anthropic ", " --model claude-x ",
		" --api-key-env " + APIKeyEnv, " --lang en ",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("argv %q missing %q", joined, want)
		}
	}
	if strings.Contains(joined, " k ") {
		t.Fatal("api key leaked into argv")
	}
}

// Given a fake scv binary, When it reports a skipped job_result with exit
// 0, Then Run returns StateSkipped; when it reports a failed job_result
// with exit 5, Then Run returns StateFailed with the typed error payload;
// when a done job_result arrives without credentials, Then the run is
// structure-only and the argv carries no model flags.
func TestRunSkippedAndFailed(t *testing.T) {
	ws := t.TempDir()
	// Skipped: exit 0, job_result state skipped — nothing to inject.
	bin, _ := fakeScv(t, `{"id":"j_1","seq":1,"type":"job_result","stage":"done","detail":{"state":"skipped","reason":"unchanged"}}`, 0)
	res := Run(t.Context(), RunInput{Workspace: ws, ScvHome: t.TempDir(), Bin: bin})
	if res.State != StateSkipped {
		t.Fatalf("skipped run = %+v", res)
	}

	// Failed: exit 5 carries the typed error payload.
	bin, _ = fakeScv(t, `{"id":"j_1","seq":1,"type":"job_result","stage":"failed","error":{"code":"PERCEIVE_FAILED","message":"no git"}}`, 5)
	res = Run(t.Context(), RunInput{Workspace: ws, ScvHome: t.TempDir(), Bin: bin})
	if res.State != StateFailed || res.Err == nil || !strings.Contains(res.Err.Error(), "PERCEIVE_FAILED") {
		t.Fatalf("failed run = %+v err=%v", res, res.Err)
	}

	// Structure-only: no model flags without credentials.
	bin, argvFile := fakeScv(t, `{"id":"j_1","seq":1,"type":"job_result","stage":"done","detail":{"state":"done"}}`, 0)
	res = Run(t.Context(), RunInput{Workspace: ws, ScvHome: t.TempDir(), Bin: bin})
	if res.State != StateDone {
		t.Fatalf("structure-only run = %+v", res)
	}
	argv, _ := os.ReadFile(argvFile)
	if strings.Contains(string(argv), "--provider") {
		t.Fatalf("model flags without a model: %s", argv)
	}
}

// Given an scv binary that sleeps past the configured timeout, When Run
// executes it, Then the run fails with an error instead of hanging.
func TestRunTimeoutKills(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "scv")
	script := "#!/bin/sh\nsleep 30\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	res := Run(t.Context(), RunInput{
		Workspace: t.TempDir(), ScvHome: t.TempDir(), Bin: bin, Timeout: 100 * time.Millisecond,
	})
	if res.State != StateFailed || res.Err == nil {
		t.Fatalf("timed-out run = %+v", res)
	}
}

// Given an explicit binary path, SCV_HOME, and workspace names, When
// Locate and Slug run, Then an existing override wins and an absent one
// is rejected, $SCV_HOME resolves the default location, slugging maps a
// directory name to a lowercase hyphenated id and the root to
// "workspace".
func TestLocateAndSlug(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin", "scv")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := Locate(bin); err != nil || got != bin {
		t.Fatalf("locate override = %q %v", got, err)
	}
	if _, err := Locate(filepath.Join(dir, "absent")); err == nil {
		t.Fatal("absent override accepted")
	}
	t.Setenv("SCV_HOME", dir)
	if got, err := Locate(""); err != nil || got != bin {
		t.Fatalf("locate $SCV_HOME = %q %v", got, err)
	}
	if got := Slug("/x/My Repo_2/"); got != "my-repo_2" {
		t.Fatalf("slug = %q", got)
	}
	if got := Slug("/"); got != "workspace" {
		t.Fatalf("empty slug = %q", got)
	}
}
