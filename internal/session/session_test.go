package session

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/projanvil/langchain-golang/core/messages"
)

// Given a State with messages, plan mode, todos and tasks saved via
// SaveState, When LoadState reads the file back, Then the loaded state
// deep-equals the original.
func TestSaveStateLoadStateRoundTrip(t *testing.T) {
	want := State{
		Messages: []messages.Message{
			messages.System("you are a helpful assistant"),
			messages.Human("hello"),
			messages.AI("hi there"),
		},
		PlanMode: true,
		Todos: []Todo{
			{Content: "write tests", Status: "in_progress", ActiveForm: "writing tests"},
			{Content: "ship it", Status: "pending"},
		},
		Tasks: []Task{
			{ID: "task-1", Subject: "subject one", Description: "description one", Status: "done"},
			{ID: "task-2", Subject: "subject two", Description: "", Status: "open"},
		},
	}

	path := filepath.Join(t.TempDir(), "state.json")
	if err := SaveState(path, want); err != nil {
		t.Fatalf("SaveState() error = %v", err)
	}

	got, err := LoadState(path)
	if err != nil {
		t.Fatalf("LoadState() error = %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LoadState() mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

// Given a path with no file behind it, When LoadState runs, Then it
// returns the zero State and no error.
func TestLoadStateMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "does-not-exist.json")
	got, err := LoadState(path)
	if err != nil {
		t.Fatalf("LoadState() error = %v, want nil", err)
	}
	if !reflect.DeepEqual(got, State{}) {
		t.Fatalf("LoadState() = %#v, want empty State", got)
	}
}

// Given a path whose nested parent directories do not exist, When
// SaveState writes to it, Then the directories are created and the file
// exists on disk.
func TestSaveStateCreatesParentDirectories(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "dir", "state.json")
	if err := SaveState(path, State{PlanMode: true}); err != nil {
		t.Fatalf("SaveState() error = %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("snapshot file not created: %v", err)
	}
}

// Given HOME pointing at a temp dir, When DefaultDir runs, Then it is
// $HOME/.woca; given HOME empty, Then DefaultDir returns "".
func TestDefaultDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got := DefaultDir(); got != filepath.Join(home, ".woca") {
		t.Fatalf("DefaultDir = %q", got)
	}
	t.Setenv("HOME", "")
	if got := DefaultDir(); got != "" {
		t.Fatalf("DefaultDir without home = %q", got)
	}
}

// Given messages saved to a nested path, When Load reads them back, Then
// count and contents round-trip; given a missing or malformed JSONL file,
// Load errors; given a file blocking the parent dir, Save errors.
func TestSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "s.jsonl")
	msgs := []messages.Message{
		messages.System("sys"),
		messages.Human("hello"),
		messages.AI("hi there"),
	}
	if err := Save(path, msgs); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(msgs) {
		t.Fatalf("loaded %d messages, want %d", len(got), len(msgs))
	}
	if got[1].Content != "hello" || got[2].Content != "hi there" {
		t.Fatalf("contents = %+v", got)
	}

	// Load errors: missing file and malformed content.
	if _, err := Load(filepath.Join(t.TempDir(), "missing.jsonl")); err == nil {
		t.Error("expected missing-file error")
	}
	bad := filepath.Join(t.TempDir(), "bad.jsonl")
	if err := os.WriteFile(bad, []byte("not-json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(bad); err == nil {
		t.Error("expected decode error")
	}

	// Save into an unwritable location.
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Save(filepath.Join(blocker, "s.jsonl"), msgs); err == nil {
		t.Error("expected mkdir failure")
	}
}

// Given a populated State, When SaveState writes and LoadState reads it
// back, Then plan mode, todos, tasks and messages survive; a missing file
// loads empty without error, malformed JSON errors, an unwritable parent
// and a directory path fail on SaveState.
func TestSaveLoadStateRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.json")
	st := State{
		Messages: []messages.Message{messages.Human("hi")},
		PlanMode: true,
		Todos:    []Todo{{Content: "task", Status: "in_progress", ActiveForm: "tasking"}},
		Tasks:    []Task{{ID: "task-1", Subject: "s", Description: "d", Status: "done"}},
	}
	if err := SaveState(path, st); err != nil {
		t.Fatal(err)
	}
	got, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.PlanMode || len(got.Todos) != 1 || len(got.Tasks) != 1 || len(got.Messages) != 1 {
		t.Fatalf("state = %+v", got)
	}

	// Missing file: empty state without error.
	if got, err := LoadState(filepath.Join(t.TempDir(), "nope.json")); err != nil || got.PlanMode {
		t.Fatalf("missing state = %+v %v", got, err)
	}
	// Malformed file: decode error.
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadState(bad); err == nil {
		t.Error("expected decode error")
	}
	// Unwritable location.
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SaveState(filepath.Join(blocker, "state.json"), st); err == nil {
		t.Error("expected mkdir failure")
	}
	// A directory in place of the file fails at Create.
	if err := SaveState(t.TempDir(), st); err == nil {
		t.Error("expected create failure")
	}
}

// Given two messages, When Encode produces the JSONL payload and Decode
// reads it back, Then the bytes end with a newline and round-trip to the
// originals — Encode/Decode is the single codec, so the legacy file path
// and the blobstore path produce identical bytes.
func TestEncodeDecodeRoundTrip(t *testing.T) {
	msgs := []messages.Message{messages.Human("a"), messages.AI("b")}
	data, err := Encode(msgs)
	if err != nil {
		t.Fatal(err)
	}
	if data[len(data)-1] != '\n' {
		t.Fatal("JSONL payload must end with a newline")
	}
	back, err := Decode(data)
	if err != nil || len(back) != 2 || back[1].Content != "b" {
		t.Fatalf("round trip = %+v err=%v", back, err)
	}
}
