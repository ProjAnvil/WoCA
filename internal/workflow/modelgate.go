package workflow

import (
	"context"

	"github.com/projanvil/langchain-golang/langchain/agents/middleware"
)

// ModelGate caps in-flight model requests per assembled agent (the
// models.max-concurrent settings key, restart-class — middleware freezes
// at assembly). Over-cap calls queue FIFO on the semaphore; a cancelled
// ctx aborts its wait. A nil ModelGate (limit 0) means no gate installs.
type ModelGate struct {
	sem chan struct{}
}

// NewModelGate returns a gate admitting n concurrent model calls (nil
// when n is not positive).
func NewModelGate(n int) *ModelGate {
	if n <= 0 {
		return nil
	}
	return &ModelGate{sem: make(chan struct{}, n)}
}

// WrapModelCall is the fork's middleware hook vocabulary: acquire, call
// through, release.
func (g *ModelGate) WrapModelCall(ctx context.Context, request middleware.ModelRequest, handler middleware.ModelHandler) (middleware.ModelResponse, error) {
	select {
	case g.sem <- struct{}{}:
	case <-ctx.Done():
		return middleware.ModelResponse{}, ctx.Err()
	}
	defer func() { <-g.sem }()
	return handler(ctx, request)
}
