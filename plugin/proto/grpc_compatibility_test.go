package proto_test

import (
	"context"
	"net"
	"slices"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"

	rpc "rackbill.com/sdk/plugin/proto"
)

func dialContractServer(t *testing.T, server *grpc.Server, options ...grpc.DialOption) *grpc.ClientConn {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
	}
	conn, err := grpc.NewClient("passthrough:///plugin", append(opts, options...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// A truncated protobuf field tag lets the client exercise the server's normal decoder.
type truncatedRequestCodec struct{}

func (truncatedRequestCodec) Name() string                { return "proto" }
func (truncatedRequestCodec) Marshal(any) ([]byte, error) { return []byte{0x80}, nil }
func (truncatedRequestCodec) Unmarshal(b []byte, dst any) error {
	return proto.Unmarshal(b, dst.(proto.Message))
}

func registerUnimplementedServices(server *grpc.Server) {
	rpc.RegisterAccountingServer(server, rpc.UnimplementedAccountingServer{})
	rpc.RegisterBackupProviderServer(server, rpc.UnimplementedBackupProviderServer{})
	rpc.RegisterBundleServer(server, rpc.UnimplementedBundleServer{})
	rpc.RegisterContentProviderServer(server, rpc.UnimplementedContentProviderServer{})
	rpc.RegisterDNSProviderServer(server, rpc.UnimplementedDNSProviderServer{})
	rpc.RegisterFraudScreenServer(server, rpc.UnimplementedFraudScreenServer{})
	rpc.RegisterIPAMProviderServer(server, rpc.UnimplementedIPAMProviderServer{})
	rpc.RegisterLoginProviderServer(server, rpc.UnimplementedLoginProviderServer{})
	rpc.RegisterNotifierServer(server, rpc.UnimplementedNotifierServer{})
	rpc.RegisterOOBProviderServer(server, rpc.UnimplementedOOBProviderServer{})
	rpc.RegisterPaymentGatewayServer(server, rpc.UnimplementedPaymentGatewayServer{})
	rpc.RegisterProvisionerServer(server, rpc.UnimplementedProvisionerServer{})
	rpc.RegisterRegistrarServer(server, rpc.UnimplementedRegistrarServer{})
	rpc.RegisterStorageDataServer(server, rpc.UnimplementedStorageDataServer{})
	rpc.RegisterStorageManifestServer(server, rpc.UnimplementedStorageManifestServer{})
	rpc.RegisterUsageSourceServer(server, rpc.UnimplementedUsageSourceServer{})
	rpc.RegisterWidgetProviderServer(server, rpc.UnimplementedWidgetProviderServer{})
}

func pluginUnaryMethods(t *testing.T) []protoreflect.MethodDescriptor {
	t.Helper()
	var methods []protoreflect.MethodDescriptor
	protoregistry.GlobalFiles.RangeFilesByPackage(pluginProtoPackage, func(file protoreflect.FileDescriptor) bool {
		for i := range file.Services().Len() {
			service := file.Services().Get(i)
			for j := range service.Methods().Len() {
				method := service.Methods().Get(j)
				if !method.IsStreamingClient() && !method.IsStreamingServer() {
					methods = append(methods, method)
				}
			}
		}
		return true
	})
	if len(methods) == 0 {
		t.Fatal("rackbill.plugin.v1 has no unary methods")
	}
	return methods
}

func TestUnimplementedUnaryRPCs(t *testing.T) {
	// An unknown route also returns Unimplemented. Report the decoded call in
	// trailers so a missing registration cannot pass as an inherited method.
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		input := req.(proto.Message).ProtoReflect().Descriptor().FullName()
		trace := metadata.Pairs("handler-method", info.FullMethod, "handler-input", string(input))
		trace.Set("rackbill-log-level", metadata.ValueFromIncomingContext(ctx, "rackbill-log-level")...)
		if err := grpc.SetTrailer(ctx, trace); err != nil {
			return nil, err
		}
		return next(ctx, req)
	}))
	registerUnimplementedServices(server)
	conn := dialContractServer(t, server)
	for _, method := range pluginUnaryMethods(t) {
		service := method.Parent()
		t.Run(string(service.Name())+"/"+string(method.Name()), func(t *testing.T) {
			path := "/" + string(service.FullName()) + "/" + string(method.Name())
			ctx := metadata.AppendToOutgoingContext(t.Context(), "rackbill-log-level", "debug")
			req, reply := dynamicpb.NewMessage(method.Input()), dynamicpb.NewMessage(method.Output())
			var trailer metadata.MD
			err := conn.Invoke(ctx, path, req, reply, grpc.Trailer(&trailer))
			if status.Code(err) != codes.Unimplemented {
				t.Fatalf("unimplemented method returned %v", err)
			}
			if !slices.Equal(trailer.Get("handler-method"), []string{path}) ||
				!slices.Equal(trailer.Get("handler-input"), []string{string(method.Input().FullName())}) ||
				!slices.Equal(trailer.Get("rackbill-log-level"), []string{"debug"}) {
				t.Fatalf("unimplemented method trailers = %v", trailer)
			}

			var invalidTrailer metadata.MD
			err = conn.Invoke(ctx, path, req, reply, grpc.ForceCodec(truncatedRequestCodec{}), grpc.Trailer(&invalidTrailer))
			if status.Code(err) != codes.Internal || len(invalidTrailer.Get("handler-method")) != 0 {
				t.Fatalf("invalid request returned %v, handler trailers %v", err, invalidTrailer)
			}
		})
	}
}

type vendorManifest struct{ rpc.UnimplementedBundleServer }

func (vendorManifest) DescribeBundle(context.Context, *rpc.DescribeBundleRequest) (*rpc.DescribeBundleResponse, error) {
	return &rpc.DescribeBundleResponse{Kinds: []string{"usage", "future-kind", "notifier"}}, nil
}

func TestBundleClientReadsNewKindsFromIndependentServer(t *testing.T) {
	// A bundle can implement the public manifest directly. An older host
	// needs the full ordered list to discover the kinds it recognizes.
	server := grpc.NewServer()
	rpc.RegisterBundleServer(server, vendorManifest{})
	client := rpc.NewBundleClient(dialContractServer(t, server))
	reply, err := client.DescribeBundle(t.Context(), &rpc.DescribeBundleRequest{})
	if err != nil || !slices.Equal(reply.GetKinds(), []string{"usage", "future-kind", "notifier"}) {
		t.Fatalf("vendor manifest returned %v, err %v", reply.GetKinds(), err)
	}
}

type mailDeliveryServer struct {
	rpc.UnimplementedNotifierServer
}

func (mailDeliveryServer) Send(_ context.Context, req *rpc.SendRequest) (*rpc.SendResponse, error) {
	if req.Channel != "email" {
		return nil, status.Errorf(codes.InvalidArgument, "unsupported channel %q", req.Channel)
	}
	return &rpc.SendResponse{Status: "sent", ProviderId: req.TenantId + "/" + req.To}, nil
}

func TestPartialNotifierClient(t *testing.T) {
	server := grpc.NewServer()
	rpc.RegisterNotifierServer(server, mailDeliveryServer{})
	client := rpc.NewNotifierClient(dialContractServer(t, server))
	ctx := t.Context()
	reply, err := client.Send(ctx, &rpc.SendRequest{Channel: "email", TenantId: "tenant-2", To: "ops@example.test"})
	if err != nil || reply.GetStatus() != "sent" || reply.GetProviderId() != "tenant-2/ops@example.test" {
		t.Fatalf("email delivery = %v, %v", reply, err)
	}
	reply, err = client.Send(ctx, &rpc.SendRequest{Channel: "chat"})
	if reply != nil || status.Code(err) != codes.InvalidArgument || status.Convert(err).Message() != `unsupported channel "chat"` {
		t.Fatalf("unsupported channel = %v, %v", reply, err)
	}
	options, err := client.ListConfigOptions(ctx, &rpc.ListConfigOptionsRequest{})
	if options != nil || status.Code(err) != codes.Unimplemented {
		t.Fatalf("optional configuration lookup = %v, %v", options, err)
	}
}
