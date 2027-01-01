package main

// adoption.go names the embedded bridge's first-run adoption decision —
// the default-posture flip's whole rule — so it is testable without a
// process graph. Product design §5.1/§6.6.

// adoptionInputs is the startup adoption decision's whole world.
type adoptionInputs struct {
	// MarkerEnrolled: the local posture marker says the embedded bridge
	// joined a private cloud.
	MarkerEnrolled bool
	// HasActiveProfile: a connection profile (remote or prior loopback)
	// is already active — the user chose a target.
	HasActiveProfile bool
	// ProbeFailed: the embedded bridge's status endpoint did not answer
	// within the probe window.
	ProbeFailed bool
	// ProbeEnrolled: the status endpoint reports the bridge enrolled
	// (drift: the marker is stale).
	ProbeEnrolled bool
}

// shouldAdoptEmbedded reports whether startup silently adopts the embedded
// bridge as the zero-login default. The rule: only an unenrolled bridge
// (marker AND probe agree, or the probe is unreachable and the marker says
// local) with no prior profile choice adopts — first run lands directly in
// the chat. Everything else defers: an enrolled bridge authenticates, a
// stale-marker drift heals through reconciliation, and an existing profile
// is the user's standing choice. A failed probe still adopts: the loopback
// bind is trusted and the alternative (the connect page) cannot work
// either when the bridge is unhealthy.
func shouldAdoptEmbedded(in adoptionInputs) bool {
	if in.MarkerEnrolled {
		return false
	}
	if in.HasActiveProfile {
		return false
	}
	return in.ProbeFailed || !in.ProbeEnrolled
}
