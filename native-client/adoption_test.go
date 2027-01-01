package main

import "testing"

// Given a fresh install (local marker, no profile) with a reachable
// unenrolled bridge, When startup runs the adoption rule, Then the
// embedded bridge is adopted zero-login — first run lands in the chat.
func TestAdoptOnFreshInstall(t *testing.T) {
	if !shouldAdoptEmbedded(adoptionInputs{}) {
		t.Fatal("fresh install must adopt")
	}
}

// Given an unreachable bridge probe on a fresh install, When the rule
// runs, Then adoption still happens: the loopback bind is trusted and the
// connect page cannot work either when the bridge is unhealthy.
func TestAdoptWhenProbeUnreachable(t *testing.T) {
	if !shouldAdoptEmbedded(adoptionInputs{ProbeFailed: true}) {
		t.Fatal("unreachable probe on a fresh install must still adopt")
	}
}

// Given an enrolled marker, When the rule runs, Then no silent local
// adoption: the bridge authenticates (apikey posture) and the user enters
// through the sign-in flow.
func TestNoAdoptWhenEnrolled(t *testing.T) {
	if shouldAdoptEmbedded(adoptionInputs{MarkerEnrolled: true}) {
		t.Fatal("enrolled bridge must not adopt zero-login")
	}
}

// Given an active connection profile, When the rule runs, Then no
// adoption: the profile is the user's standing choice (a remote target or
// a prior explicit selection).
func TestNoAdoptWithActiveProfile(t *testing.T) {
	if shouldAdoptEmbedded(adoptionInputs{HasActiveProfile: true}) {
		t.Fatal("an existing profile must override silent adoption")
	}
}

// Given a stale local marker but a probe reporting enrollment (drift from
// a settings-page enrollment), When the rule runs, Then no local adoption:
// the reconciliation flow owns the posture flip.
func TestNoAdoptOnEnrolledDrift(t *testing.T) {
	if shouldAdoptEmbedded(adoptionInputs{ProbeEnrolled: true}) {
		t.Fatal("probe-reported enrollment must defer to reconciliation")
	}
}
