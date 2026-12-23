package relayclient

import (
	"io"
	"net/http"
	"testing"
	"time"
)

// Given the SSE path's flush-before-content-type ordering, When the
// snapshot is taken, Then headers freeze at first write keeping the
// content type, Content-Length is dropped from snapshots, isEventStream
// matches, the implicit status is 200, and the body passes through.
func TestRecorderFreezesAtFirstWrite(t *testing.T) {
	pr, pw := io.Pipe()
	rec := newStreamRecorder(pw)
	go func() {
		defer rec.finish()
		// The ledger SSE path's awkward order (internal/server/runs.go):
		// a probe flush FIRST, the content type set only afterwards.
		// Freezing at flush would lose the content type and the SPA's
		// onopen check would reject the stream; freezing at first write
		// keeps it (design §6.3).
		rec.Flush()
		rec.Header().Set("Content-Type", "text/event-stream")
		rec.Header().Set("Content-Length", "123") // dropped from snapshots
		rec.Header().Set("Connection", "keep-alive")
		_, _ = rec.Write([]byte("data: x\n\n"))
		_ = pw.Close()
	}()
	<-rec.ready
	snap := rec.snapshot()
	if got := snap["Content-Type"]; len(got) != 1 || got[0] != "text/event-stream" {
		t.Fatalf("content type lost at snapshot: %v", snap)
	}
	if _, ok := snap["Content-Length"]; ok {
		t.Fatalf("Content-Length must be dropped from snapshots: %v", snap)
	}
	if !rec.isEventStream() {
		t.Fatal("isEventStream false for a text/event-stream snapshot")
	}
	if status := rec.committedStatus(); status != http.StatusOK {
		t.Fatalf("implicit status: %d, want 200", status)
	}
	body, _ := io.ReadAll(pr)
	if string(body) != "data: x\n\n" {
		t.Fatalf("body: %q", body)
	}
}

// Given a handler setting a header then calling WriteHeader twice, When
// the recorder commits, Then the first status wins (418 over the ignored
// 200) and the header set before the freeze is captured.
func TestRecorderExplicitStatusFreezesOnce(t *testing.T) {
	pr, pw := io.Pipe()
	rec := newStreamRecorder(pw)
	go func() {
		defer rec.finish()
		rec.Header().Set("X-First", "1")
		rec.WriteHeader(http.StatusTeapot)
		rec.WriteHeader(http.StatusOK) // ignored: status froze at the first call
		_, _ = rec.Write([]byte("chunk"))
		_ = pw.Close()
	}()
	<-rec.ready
	if rec.committedStatus() != http.StatusTeapot {
		t.Fatalf("status: %d, want 418 (first WriteHeader wins)", rec.committedStatus())
	}
	if snap := rec.snapshot(); snap["X-First"][0] != "1" {
		t.Fatalf("snapshot: %v", snap)
	}
	_, _ = io.ReadAll(pr)
}

// Given a handler that never writes, When finish runs, Then the uploader
// is released via ready and the empty response commits a 200 status.
func TestRecorderEmptyResponse(t *testing.T) {
	// A handler that never writes still releases the uploader via finish.
	pr, pw := io.Pipe()
	rec := newStreamRecorder(pw)
	go func() {
		defer rec.finish()
		_ = pw.Close()
	}()
	select {
	case <-rec.ready:
	case <-time.After(time.Second):
		t.Fatal("finish did not release ready")
	}
	if rec.committedStatus() != http.StatusOK {
		t.Fatal("empty response must commit 200")
	}
	_, _ = io.ReadAll(pr)
}
