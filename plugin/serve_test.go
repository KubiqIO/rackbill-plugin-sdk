package plugin

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	health "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	wire "google.golang.org/protobuf/proto"
	"rackbill.com/sdk/plugin/proto"
)

func TestPluginServerGameFileMessageLimits(t *testing.T) {
	// A 4 MiB file plus its path and protobuf framing must fit. A file
	// occupying the entire 16 MiB message budget exceeds it once framed.
	const messageLimit = 16 << 20
	tooLarge := make([]byte, messageLimit)
	readOverhead := wire.Size(&proto.GameFileReadResponse{Content: tooLarge}) - len(tooLarge)
	panel := &gameFilesPanel{
		gameTestPanel: gameTestPanel{t: t},
		contents: map[string][]byte{
			"/exact-limit.dat": tooLarge[:messageLimit-readOverhead],
			"/oversize.dat":    tooLarge,
		},
	}
	server := grpcServer(nil)
	if err := (&ProvisionerPlugin{Impl: panel}).GRPCServer(nil, server); err != nil {
		t.Fatal(err)
	}
	client := proto.NewProvisionerClient(dialTestServer(t, server))
	// Give the client room in both directions so only the server enforces the limit.
	options := []grpc.CallOption{grpc.MaxCallSendMsgSize(2 * messageLimit), grpc.MaxCallRecvMsgSize(2 * messageLimit)}
	ref := gameRefToProto(gameTestRef())
	path := "/world.dat"
	content := bytes.Repeat([]byte("save"), 1<<20)
	write := func(data []byte) error {
		_, err := client.WriteGameFile(t.Context(), &proto.GameFileWriteRequest{Ref: ref, Path: path, Content: data}, options...)
		return err
	}
	if err := write(content); err != nil {
		t.Fatalf("write 4 MiB file: %v", err)
	}
	if err := write(tooLarge); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("oversized write returned %v", err)
	}
	got, err := client.ReadGameFile(t.Context(), &proto.GameFileReadRequest{Ref: ref, Path: path}, options...)
	if err != nil || !bytes.Equal(got.GetContent(), content) {
		t.Fatalf("read after refused write returned %d bytes, err %v", len(got.GetContent()), err)
	}

	writeOverhead := wire.Size(&proto.GameFileWriteRequest{Ref: ref, Path: path, Content: tooLarge}) - len(tooLarge)
	if err := write(tooLarge[:messageLimit-writeOverhead]); err != nil {
		t.Fatalf("write at the message limit returned %v", err)
	}
	got, err = client.ReadGameFile(t.Context(), &proto.GameFileReadRequest{Ref: ref, Path: "/exact-limit.dat"}, options...)
	if err != nil || wire.Size(got) != messageLimit {
		t.Fatalf("read at the message limit returned %d wire bytes, err %v", wire.Size(got), err)
	}
	got, err = client.ReadGameFile(t.Context(), &proto.GameFileReadRequest{Ref: ref, Path: "/oversize.dat"}, options...)
	if status.Code(err) != codes.ResourceExhausted || got != nil {
		t.Fatalf("oversized read returned %d bytes, err %v", len(got.GetContent()), err)
	}
}

type loggingHealthService struct {
	health.UnimplementedHealthServer
}

func (loggingHealthService) Check(context.Context, *health.HealthCheckRequest) (*health.HealthCheckResponse, error) {
	Log.Debug("checking health")
	return &health.HealthCheckResponse{Status: health.HealthCheckResponse_SERVING}, nil
}

func (loggingHealthService) Watch(*health.HealthCheckRequest, grpc.ServerStreamingServer[health.HealthCheckResponse]) error {
	Log.Debug("watching health")
	return status.Error(codes.Unavailable, "watch interrupted")
}

func TestLogRPCWithUnqualifiedMethodName(t *testing.T) {
	logs := captureLog(t, LogDebug)
	logRPC("Collect", 37*time.Millisecond, status.Error(codes.Unavailable, "meter offline"))

	level, message, fields := parseHclogLine(t, logs.String())
	if level != LogDebug || !strings.Contains(message, "meter offline") ||
		fields["rpc"] != "Collect" || fields["code"] != "Unavailable" || fields["duration_ms"] != float64(37) {
		t.Fatalf("unexpected RPC diagnostic: %s", logs.String())
	}
}

func TestPluginServerAppliesLogLevelBeforeEachRPC(t *testing.T) {
	logs := captureLog(t, LogInfo)
	server := grpcServer(nil)
	health.RegisterHealthServer(server, loggingHealthService{})
	client := health.NewHealthClient(dialTestServer(t, server))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	debug := metadata.AppendToOutgoingContext(ctx, MetadataLogLevel, LogDebug)
	quiet := metadata.AppendToOutgoingContext(ctx, MetadataLogLevel, LogInfo)
	for _, level := range []context.Context{debug, quiet} {
		if res, err := client.Check(level, &health.HealthCheckRequest{}); err != nil || res.GetStatus() != health.HealthCheckResponse_SERVING {
			t.Fatalf("Check = %v, %v", res, err)
		}
	}
	watch, err := client.Watch(debug, &health.HealthCheckRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := watch.Recv(); status.Code(err) != codes.Unavailable {
		t.Fatalf("Watch returned %v, want Unavailable", err)
	}

	// Only the two calls made at debug should log, first from the handler
	// and then from the interceptor with the outcome of that same RPC.
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected four debug records, got %s", logs)
	}
	for i, want := range []struct{ message, rpc, code string }{
		{message: "checking health"},
		{message: "rpc Check ok", rpc: "Check"},
		{message: "watching health"},
		{message: "watch interrupted", rpc: "Watch", code: codes.Unavailable.String()},
	} {
		level, message, fields := parseHclogLine(t, lines[i])
		if level != LogDebug || !strings.Contains(message, want.message) {
			t.Errorf("record %d = %s", i, lines[i])
		}
		if want.rpc != "" {
			duration, ok := fields["duration_ms"].(float64)
			if fields["rpc"] != want.rpc || !ok || duration < 0 {
				t.Errorf("RPC record %d = %v", i, fields)
			}
		}
		if want.code != "" && fields["code"] != want.code {
			t.Errorf("RPC failure code = %v, want %s", fields["code"], want.code)
		}
	}
}
