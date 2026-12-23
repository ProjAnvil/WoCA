package cpserde

import (
	"path/filepath"
	"testing"

	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"
	"github.com/projanvil/langchain-golang/langgraph/checkpoint/savertest"
	lgcpsqlite "github.com/projanvil/langchain-golang/langgraph/checkpoint/sqlite"
)

type testPayload struct {
	Question string
	Options  []string
}

// Given the upstream sqlite saver layered with woca's serializer, When
// the fork's own conformance suite runs over the pair, Then it passes —
// the same bar the upstream modules clear with the stock serializer.
func TestUpstreamSqliteSaverConformance(t *testing.T) {
	savertest.Run(t, func(t *testing.T) lgcheckpoint.Saver {
		s, err := lgcpsqlite.New(filepath.Join(t.TempDir(), "checkpoints.db"), NewSerializer())
		if err != nil {
			t.Fatalf("sqlite.New: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

// Given a registered harness struct, When DumpsTyped and LoadsTyped
// round-trip it, Then the envelope carries the woca-prefixed tag and the
// value comes back intact.
func TestRegisterTypeRoundTrip(t *testing.T) {
	RegisterType(testPayload{}, "cpserde.testPayload")
	ser := NewSerializer()

	typ, data, err := ser.DumpsTyped(testPayload{Question: "q", Options: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	if typ != "woca:cpserde.testPayload" {
		t.Fatalf("tag = %q", typ)
	}
	back, err := ser.LoadsTyped(typ, data)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := back.(testPayload)
	if !ok || got.Question != "q" || len(got.Options) != 2 {
		t.Fatalf("round trip = %#v", back)
	}
}

// Given an unregistered struct, When DumpsTyped serializes it,
// Then it stays an error with no silent degradation.
func TestUnknownStructStaysError(t *testing.T) {
	type unregistered struct{ X int }
	if _, _, err := NewSerializer().DumpsTyped(unregistered{X: 1}); err == nil {
		t.Fatal("unregistered struct serialized")
	}
}

type conflictPayload struct{ A int }

// Given a name already registered to another type, When RegisterType
// reuses it, Then it panics.
func TestRegisterTypeValidationPanics(t *testing.T) {
	RegisterType(testPayload{}, "cpserde.testPayload") // already registered
	defer func() { t.Log(recover()) }()
	RegisterType(conflictPayload{}, "cpserde.testPayload")
	t.Fatal("duplicate name accepted")
}

// Given a non-struct value, When RegisterType registers it,
// Then it panics.
func TestRegisterTypeNonStructPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("non-struct accepted")
		}
	}()
	RegisterType(42, "int")
}

// Given a type re-registered under a different name, When RegisterType
// runs, Then the conflicting re-registration panics.
func TestRegisterTypeReregisterConflictPanics(t *testing.T) {
	type dual struct{}
	RegisterType(dual{}, "cpserde.dual")
	defer func() {
		if recover() == nil {
			t.Fatal("conflicting re-registration accepted")
		}
	}()
	RegisterType(dual{}, "cpserde.dual-other")
}

// Given an envelope name that was never registered, When LoadsTyped
// decodes it, Then it errors.
func TestLoadsTypedUnknownEnvelopeName(t *testing.T) {
	if _, err := NewSerializer().LoadsTyped("woca:nope", []byte("{}")); err == nil {
		t.Fatal("unknown envelope name decoded")
	}
}

type badPayload struct {
	Ch chan int `json:"ch"`
}

// Given a registered type whose json.Marshal fails (a chan field), When
// DumpsTyped serializes it, Then the marshal failure surfaces as an
// error, never a panic.
func TestDumpsTypedUnmarshalableFallsBackToError(t *testing.T) {
	// The woca envelope path json.Marshal fails on a chan field — but such
	// a type must be registered to reach it; marshal failure surfaces as an
	// error, never a panic.
	RegisterType(badPayload{}, "cpserde.bad")
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panic: %v", r)
		}
	}()
	if _, _, err := NewSerializer().DumpsTyped(badPayload{Ch: make(chan int)}); err == nil {
		t.Fatal("unmarshalable value serialized")
	}
}
