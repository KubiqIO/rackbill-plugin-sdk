package proto_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	rpc "rackbill.com/sdk/plugin/proto"
)

type clientCallKey struct{}

type clientCall struct {
	path           string
	request, reply proto.Message
	options        []grpc.CallOption
	serverError    *error
}

// A client interceptor sees the same public call a host-side relay or cache
// would handle. It can supply a reply locally or pass the call to the plugin.
func checkClientCall(ctx context.Context, path string, req, reply any, cc *grpc.ClientConn, next grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	want, ok := ctx.Value(clientCallKey{}).(clientCall)
	if !ok {
		return fmt.Errorf("client discarded the caller's context")
	}
	in, ok := req.(proto.Message)
	if path != want.path {
		return fmt.Errorf("dispatched %s, want %s", path, want.path)
	}
	if !ok || reflect.TypeOf(in) != reflect.TypeOf(want.request) || !proto.Equal(in, want.request) {
		return fmt.Errorf("%s request = %T %v, want %T %v", path, req, req, want.request, want.request)
	}
	if reflect.TypeOf(reply) != reflect.TypeOf(want.reply) {
		return fmt.Errorf("%s reply type = %T, want %T", path, reply, want.reply)
	}
	remaining := opts
	for _, option := range want.options {
		i := slices.Index(remaining, option)
		if i < 0 {
			return fmt.Errorf("%s lost or reordered caller option %T", path, option)
		}
		remaining = remaining[i+1:]
	}
	if want.serverError != nil {
		err := next(ctx, path, req, reply, cc, opts...)
		*want.serverError = err
		return err
	}
	proto.Merge(reply.(proto.Message), want.reply)
	return nil
}

func clientCallMessage(t *testing.T, desc protoreflect.MessageDescriptor, marker string) proto.Message {
	t.Helper()
	mt, err := protoregistry.GlobalTypes.FindMessageByName(desc.FullName())
	if err != nil {
		t.Fatal(err)
	}
	m := mt.New().Interface()
	if fields := desc.Fields(); fields.Len() > 0 {
		proto.Merge(m, accessorPayload(t, fields.Get(0)))
	}
	// A field from a newer peer makes empty request and reply types observable too.
	m.ProtoReflect().SetUnknown(appendString(nil, protowire.MaxValidNumber, marker))
	return m
}

func TestTypedUnaryClients(t *testing.T) {
	server := grpc.NewServer()
	registerUnimplementedServices(server)
	conn := dialContractServer(t, server, grpc.WithUnaryInterceptor(checkClientCall))
	clients := map[protoreflect.Name]any{
		"Accounting":      rpc.NewAccountingClient(conn),
		"BackupProvider":  rpc.NewBackupProviderClient(conn),
		"Bundle":          rpc.NewBundleClient(conn),
		"ContentProvider": rpc.NewContentProviderClient(conn),
		"DNSProvider":     rpc.NewDNSProviderClient(conn),
		"FraudScreen":     rpc.NewFraudScreenClient(conn),
		"IPAMProvider":    rpc.NewIPAMProviderClient(conn),
		"LoginProvider":   rpc.NewLoginProviderClient(conn),
		"Notifier":        rpc.NewNotifierClient(conn),
		"OOBProvider":     rpc.NewOOBProviderClient(conn),
		"PaymentGateway":  rpc.NewPaymentGatewayClient(conn),
		"Provisioner":     rpc.NewProvisionerClient(conn),
		"Registrar":       rpc.NewRegistrarClient(conn),
		"StorageData":     rpc.NewStorageDataClient(conn),
		"StorageManifest": rpc.NewStorageManifestClient(conn),
		"UsageSource":     rpc.NewUsageSourceClient(conn),
		"WidgetProvider":  rpc.NewWidgetProviderClient(conn),
	}
	for _, method := range pluginUnaryMethods(t) {
		service := method.Parent()
		t.Run(string(service.Name())+"/"+string(method.Name()), func(t *testing.T) {
			client, ok := clients[service.Name()]
			if !ok {
				t.Fatalf("missing Go client for %s", service.FullName())
			}
			stub := reflect.ValueOf(client).MethodByName(string(method.Name()))
			if !stub.IsValid() {
				t.Fatalf("%T has no %s method", client, method.Name())
			}
			path := "/" + string(service.FullName()) + "/" + string(method.Name())
			request := clientCallMessage(t, method.Input(), "request "+path)
			reply := clientCallMessage(t, method.Output(), "reply "+path)
			signature := reflect.FuncOf(
				[]reflect.Type{reflect.TypeFor[context.Context](), reflect.TypeOf(request), reflect.TypeFor[[]grpc.CallOption]()},
				[]reflect.Type{reflect.TypeOf(reply), reflect.TypeFor[error]()}, true,
			)
			if stub.Type() != signature {
				t.Fatalf("Go signature %s, want %s", stub.Type(), signature)
			}
			var header, trailer metadata.MD
			options := []grpc.CallOption{grpc.Header(&header), grpc.Trailer(&trailer)}
			call := func(serverError *error) (proto.Message, error) {
				want := clientCall{path: path, request: proto.Clone(request), reply: reply, options: options, serverError: serverError}
				ctx := context.WithValue(t.Context(), clientCallKey{}, want)
				out := stub.CallSlice([]reflect.Value{reflect.ValueOf(ctx), reflect.ValueOf(request), reflect.ValueOf(options)})
				err, _ := out[1].Interface().(error)
				if out[0].IsNil() {
					return nil, err
				}
				return out[0].Interface().(proto.Message), err
			}
			if got, err := call(nil); err != nil || !proto.Equal(got, reply) {
				t.Fatalf("interceptor reply = %v, %v, want %v", got, err, reply)
			}
			var fromPlugin error
			got, err := call(&fromPlugin)
			if got != nil || status.Code(fromPlugin) != codes.Unimplemented || !proto.Equal(status.Convert(err).Proto(), status.Convert(fromPlugin).Proto()) {
				t.Fatalf("unimplemented plugin returned %v, caller received %v, %v", fromPlugin, got, err)
			}
		})
	}
}
