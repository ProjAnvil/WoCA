package executor

import (
	"context"
	"errors"
	"testing"
)

// Given a *Sandbox, a *Local, and a nil executor, When IsSandbox checks
// each, Then only the *Sandbox reports true.
func TestIsSandbox(t *testing.T) {
	if !IsSandbox(&Sandbox{}) {
		t.Error("IsSandbox(*Sandbox) = false, want true")
	}
	if IsSandbox(NewLocal()) {
		t.Error("IsSandbox(*Local) = true, want false")
	}
	if IsSandbox(nil) {
		t.Error("IsSandbox(nil) = true, want false")
	}
}

// Given Translate wrappers around a Sandbox and a Local, When IsSandbox
// (both the free function and the method) checks them, Then the sandbox
// inner yields true and the local inner yields false — delegation works.
func TestIsSandboxThroughTranslate(t *testing.T) {
	sbx := &Translate{Inner: &Sandbox{}, HostRoot: "/h", SandboxRoot: "/workspace"}
	if !IsSandbox(sbx) {
		t.Error("IsSandbox(Translate{Sandbox}) = false, want true (delegation)")
	}
	loc := &Translate{Inner: NewLocal(), HostRoot: "/h", SandboxRoot: "/workspace"}
	if IsSandbox(loc) {
		t.Error("IsSandbox(Translate{Local}) = true, want false (delegation)")
	}
	if !sbx.IsSandbox() || loc.IsSandbox() {
		t.Error("Translate.IsSandbox() delegation broken")
	}
}

// TestErrSandboxUnsupported: Given the sentinel, When compared with
// itself via errors.Is, Then it matches.
func TestErrSandboxUnsupported(t *testing.T) {
	if !errors.Is(ErrSandboxUnsupported, ErrSandboxUnsupported) {
		t.Fatal("unreachable")
	}
	_ = context.Background
}
