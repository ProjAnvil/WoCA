package ladym

import (
	"context"
	"errors"
	"fmt"

	ladymengine "github.com/ProjAnvil/LadyM/engine"

	"github.com/projanvil/woca/internal/memory"
)

// RecordOperation implements memory.OperationEngine over the embedded engine.
func (l *LadyM) RecordOperation(_ context.Context, workspace string, op memory.Operation) (string, error) {
	scope := l.eng.Scope(l.workspace(workspace))
	m, err := scope.RecordOperation(ladymengine.OperationEvent{
		Agent:       "woca",
		Action:      op.Action,
		Resources:   op.Resources,
		Observation: op.Summary,
		Outcome:     op.Outcome,
	})
	if err != nil {
		return "", fmt.Errorf("memory: record operation: %w", err)
	}
	if m == nil {
		return "", nil
	}
	if m.Metadata["gated"] == "dropped" {
		return "", nil // dropped by the attention gate; nothing was persisted
	}
	return m.ID, nil
}

// RecallOperations implements memory.OperationEngine over the embedded engine.
func (l *LadyM) RecallOperations(_ context.Context, workspace, resource string, topK int) ([]memory.OperationHit, error) {
	if resource == "" {
		return nil, errors.New("memory: operations query requires a resource")
	}
	if topK <= 0 {
		topK = 10
	}
	scope := l.eng.Scope(l.workspace(workspace))
	res, err := scope.RecallOperations(ladymengine.OperationsQuery{Resource: resource, Limit: topK})
	if err != nil {
		return nil, fmt.Errorf("memory: recall operations: %w", err)
	}
	out := make([]memory.OperationHit, 0, len(res.Items))
	for _, item := range res.Items {
		if item == nil || item.Memory == nil {
			continue
		}
		hit := hitFromMemory(item.Memory, item.Score)
		action, _ := item.Memory.Metadata["action"].(string)
		outcome, _ := item.Memory.Metadata["outcome"].(string)
		out = append(out, memory.OperationHit{
			ID: hit.ID, Action: action, Summary: hit.Summary,
			Outcome: outcome, Score: hit.Score,
		})
	}
	return out, nil
}
