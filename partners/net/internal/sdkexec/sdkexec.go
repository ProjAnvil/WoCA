// Package sdkexec holds every a2a-go SDK touchpoint shared by the A2A wire
// bindings: the Executor adaptation onto the SDK's AgentExecutor, card
// fetching, and the vocabulary translation maps. Internal on purpose — its
// signatures mention SDK types, and the battery's public face stays
// engine-vocabulary only.

package sdkexec

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/url"
	"strings"

	sdk "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	enginea2a "github.com/projanvil/woca/engine/a2a"
)

// New adapts an engine Executor to the SDK's AgentExecutor: TaskRequest in,
// a2a.Event sequence out. Both wire bindings (JSON-RPC, gRPC) build their
// transport handlers over this one adaptation — the semantics never fork.
func New(exec enginea2a.Executor) a2asrv.AgentExecutor {
	return &adapter{exec: exec}
}

type adapter struct {
	exec enginea2a.Executor
}

func (w *adapter) Execute(ctx context.Context, ec *a2asrv.ExecutorContext) iter.Seq2[sdk.Event, error] {
	req := &enginea2a.TaskRequest{
		Caller:    CallerFrom(ec),
		ContextID: ec.ContextID,
		Message:   MessageText(ec.Message),
		Metadata:  MetadataFrom(ec),
	}
	return func(yield func(sdk.Event, error) bool) {
		next, stop := iter.Pull2(w.exec.Handle(ctx, req))
		defer stop()
		// Peek the first item: an error BEFORE any event is a refusal —
		// no task exists, so no submitted snapshot is minted and the error
		// travels as the sequence's error (the SDK maps it to a JSON-RPC
		// error response). Pinned by TestRefusalBeforeTask.
		ev, err, ok := next()
		if !ok {
			return
		}
		if err != nil {
			yield(nil, err)
			return
		}
		if ec.StoredTask == nil {
			if !yield(sdk.NewSubmittedTask(ec, ec.Message), nil) {
				return
			}
		}
		if !yieldEvent(ec, ev, yield) {
			return
		}
		for {
			ev, err, ok = next()
			if !ok {
				return
			}
			if err != nil {
				// A mid-sequence error: the task exists (submitted was
				// minted), so surface the failure the same way rather
				// than swallowing it into a hang.
				yield(nil, err)
				return
			}
			if !yieldEvent(ec, ev, yield) {
				return
			}
		}
	}
}

func (w *adapter) Cancel(ctx context.Context, ec *a2asrv.ExecutorContext) iter.Seq2[sdk.Event, error] {
	return func(yield func(sdk.Event, error) bool) {
		for ev, err := range w.exec.Cancel(ctx, string(ec.TaskID)) {
			_ = err // errors map to the executor's own failed/canceled snapshot
			if err == nil && !yieldEvent(ec, ev, yield) {
				return
			}
		}
	}
}

func yieldEvent(ec *a2asrv.ExecutorContext, ev enginea2a.TaskEvent, yield func(sdk.Event, error) bool) bool {
	if ev.Delta != "" {
		return yield(sdk.NewArtifactEvent(ec, sdk.NewTextPart(ev.Delta)), nil)
	}
	t := ev.Task
	msg := (*sdk.Message)(nil)
	if t.StatusMessage != "" {
		msg = sdk.NewMessage(sdk.MessageRoleAgent, sdk.NewTextPart(t.StatusMessage))
	}
	// The SDK server stops the response after a terminal TaskStatusUpdateEvent
	// (TaskState.Terminal), so no explicit final flag is set here.
	return yield(sdk.NewStatusUpdateEvent(ec, StateToSDK(t.State), msg), nil)
}

// CallerFrom extracts the delegating identity from a wire request.
func CallerFrom(ec *a2asrv.ExecutorContext) string {
	if ec.User != nil && ec.User.Name != "" {
		return ec.User.Name
	}
	if v, ok := ec.Metadata["caller"].(string); ok {
		return v
	}
	return ""
}

// MetadataFrom copies the request's string-valued metadata (e.g. the target
// workspace selector) into the process vocabulary.
func MetadataFrom(ec *a2asrv.ExecutorContext) map[string]string {
	if len(ec.Metadata) == 0 {
		return nil
	}
	out := make(map[string]string, len(ec.Metadata))
	for k, v := range ec.Metadata {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

// MessageText flattens the text parts of a wire message. Non-text parts are
// skipped: v1 delegations are plain text.
func MessageText(m *sdk.Message) string {
	if m == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range m.Parts {
		if txt, ok := p.Content.(sdk.Text); ok {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(string(txt))
		}
	}
	return b.String()
}

// StateToSDK maps the process vocabulary onto the SDK wire constants.
func StateToSDK(s enginea2a.TaskState) sdk.TaskState {
	switch s {
	case enginea2a.TaskSubmitted:
		return sdk.TaskStateSubmitted
	case enginea2a.TaskWorking:
		return sdk.TaskStateWorking
	case enginea2a.TaskInputRequired:
		return sdk.TaskStateInputRequired
	case enginea2a.TaskCompleted:
		return sdk.TaskStateCompleted
	case enginea2a.TaskFailed:
		return sdk.TaskStateFailed
	case enginea2a.TaskCanceled:
		return sdk.TaskStateCanceled
	case enginea2a.TaskRejected:
		return sdk.TaskStateRejected
	}
	return sdk.TaskStateUnspecified
}

// StateFromSDK maps wire constants onto the process vocabulary. Unknown
// values degrade to failed: the caller must see a terminal state.
func StateFromSDK(s sdk.TaskState) enginea2a.TaskState {
	switch s {
	case sdk.TaskStateSubmitted:
		return enginea2a.TaskSubmitted
	case sdk.TaskStateWorking:
		return enginea2a.TaskWorking
	case sdk.TaskStateInputRequired:
		return enginea2a.TaskInputRequired
	case sdk.TaskStateCompleted:
		return enginea2a.TaskCompleted
	case sdk.TaskStateCanceled:
		return enginea2a.TaskCanceled
	case sdk.TaskStateRejected:
		return enginea2a.TaskRejected
	}
	return enginea2a.TaskFailed
}

// FetchCard GETs /.well-known/agent-card.json below the configured base URL.
// A nil client means http.DefaultClient. spec.Peer rides as X-Woca-Peer for
// routing intermediaries.
func FetchCard(ctx context.Context, spec enginea2a.A2ARemoteSpec, client *http.Client) (*sdk.AgentCard, error) {
	base, err := url.Parse(strings.TrimSuffix(spec.CardURL, "/"))
	if err != nil {
		return nil, err
	}
	cardURL := base.JoinPath("/.well-known/agent-card.json")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cardURL.String(), nil)
	if err != nil {
		return nil, err
	}
	if spec.Auth != "" {
		req.Header.Set("Authorization", "Bearer "+spec.Auth)
	}
	if spec.Peer != "" {
		req.Header.Set("X-Woca-Peer", spec.Peer)
	}
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("card fetch: %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var card sdk.AgentCard
	if err := json.Unmarshal(body, &card); err != nil {
		return nil, fmt.Errorf("card decode: %w", err)
	}
	return &card, nil
}

// CardFromSDK converts a wire card into the process vocabulary.
func CardFromSDK(c *sdk.AgentCard) enginea2a.AgentCard {
	out := enginea2a.AgentCard{
		Name:        c.Name,
		Description: c.Description,
		Streaming:   c.Capabilities.Streaming,
	}
	for _, s := range c.Skills {
		out.Skills = append(out.Skills, enginea2a.Skill{ID: s.ID, Name: s.Name, Description: s.Description, Tags: s.Tags})
	}
	return out
}

// TaskFromSDK converts a wire task into the process vocabulary.
func TaskFromSDK(t *sdk.Task) enginea2a.Task {
	out := enginea2a.Task{
		ID:        string(t.ID),
		ContextID: t.ContextID,
		State:     StateFromSDK(t.Status.State),
	}
	if t.Status.Message != nil {
		out.StatusMessage = MessageText(t.Status.Message)
	}
	for _, a := range t.Artifacts {
		art := enginea2a.Artifact{Name: a.Name}
		for _, p := range a.Parts {
			if art.MIMEType == "" {
				art.MIMEType = p.MediaType
			}
			if txt, ok := p.Content.(sdk.Text); ok {
				art.Text += string(txt)
			}
		}
		out.Artifacts = append(out.Artifacts, art)
	}
	return out
}

// EventFromSDK converts a wire event to a TaskEvent; ok is false for event
// kinds v1 does not surface (task snapshots arriving outside the stream).
func EventFromSDK(ev sdk.Event) (enginea2a.TaskEvent, bool) {
	switch v := ev.(type) {
	case *sdk.TaskStatusUpdateEvent:
		return enginea2a.TaskEvent{Task: enginea2a.Task{
			ID:            string(v.TaskID),
			ContextID:     v.ContextID,
			State:         StateFromSDK(v.Status.State),
			StatusMessage: MessageText(v.Status.Message),
		}}, true
	case *sdk.TaskArtifactUpdateEvent:
		var text string
		for _, p := range v.Artifact.Parts {
			if txt, ok := p.Content.(sdk.Text); ok {
				text += string(txt)
			}
		}
		return enginea2a.TaskEvent{Delta: text}, true
	case *sdk.Task:
		return enginea2a.TaskEvent{Task: TaskFromSDK(v)}, true
	}
	return enginea2a.TaskEvent{}, false
}
