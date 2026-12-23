package boot

import (
	"bytes"
	"errors"
	"regexp"
	"strings"
	"testing"
)

// Given Version set to a known string, When the banner is rendered, Then
// it contains the "woca <version>" line and the block art.
func TestBanner(t *testing.T) {
	old := Version
	Version = "9.9.9-test"
	defer func() { Version = old }()
	var b bytes.Buffer
	Banner(&b)
	out := b.String()
	if !strings.Contains(out, "woca 9.9.9-test") {
		t.Fatalf("banner missing version line: %q", out)
	}
	if !strings.Contains(out, "██████╗") {
		t.Fatalf("banner missing block art: %q", out)
	}
}

// Given a fresh Reporter, When a start succeeds, Then the output has a
// ready line naming the component and its detail; when the start function
// fails, Then that error is returned and the output has a "✗ <name>"
// failed line carrying the error text.
func TestStartReadyAndFailed(t *testing.T) {
	r := New(&bytes.Buffer{})
	if err := r.Start("agent assembly", func() (string, error) { return "deepseek-v4-pro", nil }); err != nil {
		t.Fatal(err)
	}
	out := reporterOut{r}.buf(t)
	if !regexp.MustCompile(` · agent assembly\s+ready  deepseek-v4-pro \((\d+(\.|\d)?[a-zμ]+|0s)\)`).MatchString(out) {
		t.Fatalf("ready line = %q", out)
	}

	boom := errors.New("boom")
	if err := r.Start("broken", func() (string, error) { return "", boom }); !errors.Is(err, boom) {
		t.Fatalf("Start error = %v", err)
	}
	out = reporterOut{r}.buf(t)
	if !strings.Contains(out, "✗ broken") || !strings.Contains(out, "failed") || !strings.Contains(out, "boom") {
		t.Fatalf("failed line = %q", out)
	}
}

// Given a reporter with two started components, one note, and one
// registered stop action, When Shutdown runs, Then components stop in
// reverse start order with the stop action executed once, the shutdown
// framing is printed, and notes stay out of the report; when Shutdown runs
// a second time, Then nothing more is printed.
func TestShutdownReverseOrderAndIdempotent(t *testing.T) {
	r := New(&bytes.Buffer{})
	_ = r.Start("first", func() (string, error) { return "a", nil })
	_ = r.Start("second", func() (string, error) { return "b", nil })
	r.Note("workspace", "/repo") // notes never join the shutdown report
	var stopped []string
	r.StoppedWith("http server", func() { stopped = append(stopped, "http") })

	r.Shutdown()
	out := reporterOut{r}.buf(t)
	// Reverse start order, searched from the shutdown header so a start
	// line's echo of the same name never wins the index. Notes stay out.
	tail := out[strings.Index(out, "shutting down"):]
	idxHTTP := strings.Index(tail, "http server")
	idxSecond := strings.Index(tail, "second")
	idxFirst := strings.Index(tail, "first")
	if !(idxHTTP >= 0 && idxHTTP < idxSecond && idxSecond < idxFirst) {
		t.Fatalf("shutdown order wrong: %q", out)
	}
	if strings.Contains(out, "shutting down") == false || strings.Contains(out, "exited cleanly") == false {
		t.Fatalf("shutdown framing missing: %q", out)
	}
	if strings.Contains(tail, "workspace") {
		t.Fatalf("note leaked into shutdown: %q", out)
	}
	if len(stopped) != 1 || stopped[0] != "http" {
		t.Fatalf("stop actions = %v", stopped)
	}

	// Idempotent: the second call prints nothing.
	r.Shutdown()
	if got := (reporterOut{r}).buf(t); got != out {
		t.Fatalf("second Shutdown printed more: %q", got)
	}
}

// reporterOut is a test helper reading back the Reporter's private writer.
type reporterOut struct{ r *Reporter }

func (x reporterOut) buf(t *testing.T) string {
	t.Helper()
	b, ok := x.r.w.(*bytes.Buffer)
	if !ok {
		t.Fatalf("writer is %T, want *bytes.Buffer", x.r.w)
	}
	return b.String()
}
