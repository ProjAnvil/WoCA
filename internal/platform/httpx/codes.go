// codes.go is the error-code registry (api-standard.md §1): the stable,
// non-localized identity of every API error. New codes are born here
// and nowhere else; messages stay English and the frontend maps
// code → i18n key.

package httpx

import "net/http"

// Common identity codes (0001–0099) — every segment uses the same
// numbers for the same meanings.
const (
	// CodeUnauthorized: missing or malformed credential.
	CodeUnauthorized = "0001"
	// CodeCredentialRevoked: the credential was valid once; revocation is
	// terminal (no grace, no fallback).
	CodeCredentialRevoked = "0002"
	// CodeForbidden: authenticated, but the scope/tenant gate said no.
	CodeForbidden = "0003"
	// CodeNotFound: the addressed resource does not exist.
	CodeNotFound = "0004"
)

// Common request codes (0100–0199).
const (
	CodeInvalidRequest = "0100"
	CodeMalformedJSON  = "0101"
	// CodeRateLimited: the caller tripped an attempt limiter (HTTP 429).
	CodeRateLimited = "0103"
)

// Common admission codes (0200–0299) — the session admission plane (queue
// gates and their waiters).
const (
	// CodeQueueFull: the addressed queue is at capacity (HTTP 409).
	CodeQueueFull = "0200"
	// CodeAbandoned: the caller went away before its queued request was
	// acted on (HTTP 503).
	CodeAbandoned = "0201"
	// CodeQueueChanged: the queued-input set changed under the caller's
	// reorder request (HTTP 409) — a raced drain or concurrent mutation;
	// the client must refresh the snapshot and pick again.
	CodeQueueChanged = "0202"
)

// Workspace app-card codes (0300–0399) — the chat card's app read path
// (GET /api/workspace/file on .woca/apps/ files, the AppWrite tool's
// directory).
const (
	// CodeAppNotFound: the app file is absent from the workspace (HTTP 404).
	CodeAppNotFound = "0301"
	// CodeAppTooLarge: the app file exceeds the apps-max-bytes cap (HTTP 413).
	CodeAppTooLarge = "0302"
	// CodeAppUnreadable: the app file is present but its bytes are not
	// valid UTF-8 (HTTP 415).
	CodeAppUnreadable = "0303"
)

// Common internal/downstream codes (0500–0599).
const (
	CodeInternal         = "0500"
	CodeNotImplemented   = "0501" // the deployment form does not mount this surface
	CodePlaneUnreachable = "0502" // edge → core plane forward failed
	CodeStarting         = "0503" // surface is booting
)

// Segment prefixes.
const (
	SegBusiness = "S-B" // server core + bridge extras
	SegEdge     = "S-E"
	SegConfig   = "S-C" // config plane + console auth
	SegOps      = "S-O"
	SegGateway  = "S-G" // machine channel: entrygw + authcore
	SegWorker   = "S-W"
	SegClientN  = "C-N" // native client
)

// CodedError carries a segment-scoped code with its HTTP status.
type CodedError struct {
	Status  int
	Segment string // one of the Seg* constants
	Code    string // the numeric registry value, e.g. CodeUnauthorized
	Message string // English; never localized server-side
}

// ErrorID renders the wire form (e.g. "S-E-0001").
func (e CodedError) ErrorID() string { return e.Segment + "-" + e.Code }

// WriteCoded emits the standard envelope:
//
//	{"error": "<english message>", "code": "S-E-0001"}
//
// The code field is always present on errors (api-standard.md §1.1).
func WriteCoded(w http.ResponseWriter, e CodedError) {
	WriteJSON(w, e.Status, map[string]string{"error": e.Message, "code": e.ErrorID()})
}

// WriteCodedMsg is the common shorthand: segment + numeric code + status
// implied by the code family.
func WriteCodedMsg(w http.ResponseWriter, status int, segment, code, message string) {
	WriteCoded(w, CodedError{Status: status, Segment: segment, Code: code, Message: message})
}
