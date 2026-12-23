package grpc

import (
	"context"
	"iter"
	"net"
	"net/http"
	"testing"

	sdk "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	a2agrpc "github.com/a2aproject/a2a-go/v2/a2agrpc/v1"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	enginea2a "github.com/projanvil/woca/engine/a2a"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// echoExec echoes the delegation as one completed task.
type echoExec struct{}

func (echoExec) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		cid := req.ContextID
		if cid == "" {
			cid = "grpc-minted"
		}
		yield(enginea2a.TaskEvent{Task: enginea2a.Task{
			ID:            "t1",
			ContextID:     cid,
			State:         enginea2a.TaskCompleted,
			StatusMessage: "grpc echo: " + req.Message,
		}}, nil)
	}
}

func (echoExec) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {}
}

// TestGRPCHandlerRoundTrip serves NewGRPCHandler on a loopback gRPC server,
// publishes the card over HTTP, and dials with the SDK's gRPC transport —
// proving the binding serves the same Executor semantics.
func TestGRPCHandlerRoundTrip(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcAddr := ln.Addr().String()

	handler, err := NewGRPCHandler(enginea2a.AgentCard{
		Name:      "echo-grpc",
		Streaming: false,
		URL:       grpcAddr,
	}, echoExec{})
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	handler.RegisterWith(srv)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)

	// The card rides HTTP as the spec's discovery surface, advertising the
	// gRPC interface at the gRPC address.
	cardSrv := &http.Server{Handler: a2asrv.NewStaticAgentCardHandler(&sdk.AgentCard{
		Name:                "echo-grpc",
		SupportedInterfaces: []*sdk.AgentInterface{sdk.NewAgentInterface(grpcAddr, sdk.TransportProtocolGRPC)},
		DefaultInputModes:   []string{"text/plain"},
		DefaultOutputModes:  []string{"text/plain"},
	})}
	cardLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = cardSrv.Serve(cardLn) }()
	t.Cleanup(func() { _ = cardSrv.Close() })

	client, err := a2aclient.NewFromCard(context.Background(), &sdk.AgentCard{
		Name:                "echo-grpc",
		SupportedInterfaces: []*sdk.AgentInterface{sdk.NewAgentInterface(grpcAddr, sdk.TransportProtocolGRPC)},
		DefaultInputModes:   []string{"text/plain"},
		DefaultOutputModes:  []string{"text/plain"},
	}, a2agrpc.WithGRPCTransport(grpc.WithTransportCredentials(insecure.NewCredentials())))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Destroy()

	msg := sdk.NewMessage(sdk.MessageRoleUser, sdk.NewTextPart("ping"))
	res, err := client.SendMessage(context.Background(), &sdk.SendMessageRequest{Message: msg})
	if err != nil {
		t.Fatal(err)
	}
	task, ok := res.(*sdk.Task)
	if !ok {
		t.Fatalf("result type = %T", res)
	}
	if task.Status.State != sdk.TaskStateCompleted {
		t.Fatalf("state = %s", task.Status.State)
	}
	if task.Status.Message == nil || !contains(task.Status.Message, "grpc echo: ping") {
		t.Fatalf("message missing: %+v", task.Status.Message)
	}
}

func contains(m *sdk.Message, want string) bool {
	for _, p := range m.Parts {
		if txt, ok := p.Content.(sdk.Text); ok && string(txt) == want {
			return true
		}
	}
	return false
}
