// Package a2a provides the semantics layer for Agent-to-Agent (A2A)
// interoperability: the task lifecycle vocabulary shared by in-process and
// wire executors, the translation between A2A task state and engine session
// mechanics, and thin constructors around the a2a-go SDK.
//
// Layering contract (2026-12-22 design spec,
// docs/superpowers/specs/2026-12-22-a2a-side-agents-design.md): this package
// owns semantics and the SDK boundary only. Hosts (the woca app assembly
// layer, other engine embedders) own the implementations — the registry, the
// in-process executor, tool injection, and listeners.
//
// SDK types never appear in this package's exported API. The SDK is young and
// tracks a moving protocol (v1.1 is RC at the time of writing); confining it
// here keeps the engine's public vocabulary stable.
//
// Only the JSON-RPC binding is supported. The gRPC and protobuf packages of
// the SDK (a2agrpc, a2apb) must not be imported: they add ~9 MB of linked
// runtime for a binding the woca deployment shape does not use. The
// imports_test.go guard enforces this.

package a2a

import "time"

// TaskState is the lifecycle state of a delegated task. The values mirror the
// A2A task state machine; the neutral spelling keeps the process-internal
// vocabulary independent of the SDK's wire constants.
type TaskState string

const (
	// TaskSubmitted means the task was accepted but execution has not started.
	TaskSubmitted TaskState = "submitted"
	// TaskWorking means the task is executing.
	TaskWorking TaskState = "working"
	// TaskInputRequired means execution is suspended waiting for answers.
	TaskInputRequired TaskState = "input-required"
	// TaskCompleted means the task finished successfully (terminal).
	TaskCompleted TaskState = "completed"
	// TaskFailed means the task failed (terminal).
	TaskFailed TaskState = "failed"
	// TaskCanceled means the task was canceled (terminal).
	TaskCanceled TaskState = "canceled"
	// TaskRejected means the task was refused before execution (terminal).
	TaskRejected TaskState = "rejected"
)

// Terminal reports whether the state ends the task lifecycle.
func (s TaskState) Terminal() bool {
	switch s {
	case TaskCompleted, TaskFailed, TaskCanceled, TaskRejected:
		return true
	}
	return false
}

// Artifact is a task output. v1 carries text artifacts; Data is reserved for
// binary outputs.
type Artifact struct {
	Name     string `json:"name,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Data     []byte `json:"data,omitempty"`
}

// Task is a delegated unit of work as seen by a caller. In-process and wire
// executors return the same shape: the state machine is the contract, the
// transport is an implementation detail of the executor.
type Task struct {
	ID            string     `json:"id"`
	ContextID     string     `json:"contextId"`
	State         TaskState  `json:"state"`
	StatusMessage string     `json:"statusMessage,omitempty"`
	Artifacts     []Artifact `json:"artifacts,omitempty"`
	Caller        string     `json:"caller,omitempty"`
}

// Skill is one declared capability of an agent. Skills are explicitly
// declared by the host; tools are never auto-enumerated (opaque execution).
type Skill struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
}

// AgentCard is the discovery vocabulary: what an agent is and what it can do.
// The wire card served by NewJSONRPCServer and the registry listing share
// this shape.
type AgentCard struct {
	Name        string  `json:"name"`
	Description string  `json:"description,omitempty"`
	Skills      []Skill `json:"skills,omitempty"`
	URL         string  `json:"url,omitempty"`
	Streaming   bool    `json:"streaming"`
}

// A2ARemoteSpec describes one remote A2A agent for the client side, mirroring
// the shape of agentbuild.MCPServerSpec. Hosts resolve delegate targets to
// remote specs when the peer is not in the local registry.
type A2ARemoteSpec struct {
	// Name is the local alias for the remote agent.
	Name string
	// CardURL is the base URL serving the remote agent card
	// (/.well-known/agent-card.json is fetched below it).
	CardURL string
	// Optional marks the remote as skippable when unreachable.
	Optional bool
	// ConnectTimeout bounds card fetch and dial. Zero means no bound.
	ConnectTimeout time.Duration
	// Auth carries scheme-specific credentials for the remote endpoint.
	// v1: bearer token string, empty for none.
	Auth string
	// Peer names the target behind a routing intermediary (e.g. a relay
	// fronting several agents): the wire battery sends it as the
	// X-Woca-Peer header on every request. Empty = direct endpoint.
	Peer string
}
