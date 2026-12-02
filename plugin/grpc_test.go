package plugin

import (
	"context"
	"net"
	"testing"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

func dialTestServer(t *testing.T, server *grpc.Server) *grpc.ClientConn {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///plugin", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func pluginTestConn(t *testing.T, register func(*grpc.Server) error) *grpc.ClientConn {
	t.Helper()
	server := grpc.NewServer()
	if err := register(server); err != nil {
		t.Fatal(err)
	}
	return dialTestServer(t, server)
}

// Only the server adapter holds the provider implementation. The host
// reaches it through the same typed client it would dispense for a binary.
func pluginTestClient[T any](t *testing.T, server, host goplugin.GRPCPlugin) T {
	t.Helper()
	conn := pluginTestConn(t, func(s *grpc.Server) error { return server.GRPCServer(nil, s) })
	client, err := host.GRPCClient(t.Context(), nil, conn)
	if err != nil {
		t.Fatal(err)
	}
	return client.(T)
}
