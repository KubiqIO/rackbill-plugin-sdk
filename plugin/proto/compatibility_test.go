package proto_test

import (
	"context"
	"maps"
	"slices"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	rpc "rackbill.com/sdk/plugin/proto"
)

func appendString(b []byte, number protowire.Number, value string) []byte {
	return protowire.AppendString(protowire.AppendTag(b, number, protowire.BytesType), value)
}

func TestGatewayClientWithLegacyDescribe(t *testing.T) {
	// Model the v1 description before retry windows, refund checks and vaulting.
	// An Empty carrying these wire bytes lets gRPC serve the old schema independently of the current bindings.
	data := appendString(nil, 1, "legacy-card") // name
	data = appendString(data, 4, "CAD")         // currencies
	data = appendString(data, 4, "JPY")
	data = protowire.AppendVarint(protowire.AppendTag(data, 5, protowire.VarintType), 1) // supports_refunds
	describe := func(_ any, _ context.Context, decode func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
		if err := decode(&emptypb.Empty{}); err != nil {
			return nil, err
		}
		reply := &emptypb.Empty{}
		reply.ProtoReflect().SetUnknown(data)
		return reply, nil
	}
	server := grpc.NewServer()
	server.RegisterService(&grpc.ServiceDesc{
		ServiceName: "rackbill.plugin.v1.PaymentGateway", HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{{MethodName: "Describe", Handler: describe}},
	}, struct{}{})
	client := rpc.NewPaymentGatewayClient(dialContractServer(t, server))
	info, err := client.Describe(t.Context(), &rpc.DescribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "legacy-card" || !info.SupportsRefunds || !slices.Equal(info.Currencies, []string{"CAD", "JPY"}) {
		t.Fatalf("legacy gateway description = %v", info)
	}
	if info.IdempotencyWindowSeconds != 0 || info.SupportsRefundChecks || info.SupportsRecurringPayments || info.SupportsPaymentMethodSetup || info.SupportsSavedCardLookup || info.CurrencyUnitsVersion != 0 {
		t.Fatalf("legacy gateway acquired additional capabilities: %v", info)
	}
	if _, err := client.CheckRefund(t.Context(), &rpc.CheckRefundRequest{RefundId: "refund-6"}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("legacy refund check returned %v", err)
	}
}

func TestConsoleTicketWireCompatibility(t *testing.T) {
	// OOB and VM tickets share the same seven fields. Older OOB drivers also
	// sent field 8 to request message framing; it has since been retired.
	vm := &rpc.VMConsoleResponse{
		Type: "vnc", WebsocketUrl: "wss://controller.example.test/session/17",
		Headers:  map[string]string{"Origin": "https://controller.example.test", "X-Session": "one-use"},
		Password: "temporary-grant", CaPem: "controller CA\n", InsecureSkipVerify: true, ExpiresUnix: 2_220_000_017,
	}
	encoded, err := proto.Marshal(vm)
	if err != nil {
		t.Fatal(err)
	}
	retired := protowire.AppendVarint(protowire.AppendTag(nil, 8, protowire.VarintType), 1)
	var oob rpc.OOBConsoleResponse
	if err := proto.Unmarshal(append(encoded, retired...), &oob); err != nil {
		t.Fatal(err)
	}
	if oob.Type != vm.Type || oob.WebsocketUrl != vm.WebsocketUrl || oob.Password != vm.Password || !maps.Equal(oob.Headers, vm.Headers) {
		t.Fatal("OOB ticket lost the VM console endpoint or session credentials")
	}
	if oob.CaPem != vm.CaPem || oob.InsecureSkipVerify != vm.InsecureSkipVerify || oob.ExpiresUnix != vm.ExpiresUnix {
		t.Fatal("OOB ticket lost the VM console trust settings or deadline")
	}
	if !oob.ProtoReflect().Descriptor().ReservedRanges().Has(8) {
		t.Fatal("retired OOB framing field 8 is available for reuse")
	}
	forwarded, err := proto.Marshal(&oob)
	if err != nil {
		t.Fatal(err)
	}
	var received rpc.VMConsoleResponse
	if err := proto.Unmarshal(forwarded, &received); err != nil {
		t.Fatal(err)
	}
	vm.ProtoReflect().SetUnknown(retired)
	if !proto.Equal(&received, vm) {
		t.Fatal("reserializing an OOB ticket changed the session or discarded the unknown framing field")
	}
}

func TestProvisionRequestWithOnlyAccountSSHKeys(t *testing.T) {
	// A host may send the owner's saved keys without choosing any to install on this service.
	accountKey := appendString(nil, 1, "workstation")
	accountKey = appendString(accountKey, 2, "ssh-ed25519 sample-key")
	request := protowire.AppendBytes(protowire.AppendTag(nil, 10, protowire.BytesType), accountKey) // account_ssh_keys
	var provision rpc.ProvisionRequest
	if err := proto.Unmarshal(request, &provision); err != nil {
		t.Fatal(err)
	}
	if len(provision.SshKeys) != 0 {
		t.Fatal("account-only key became a key selected for installation")
	}
	if len(provision.AccountSshKeys) != 1 || provision.AccountSshKeys[0].Name != "workstation" || provision.AccountSshKeys[0].PublicKey != "ssh-ed25519 sample-key" {
		t.Fatalf("account key list = %v", provision.AccountSshKeys)
	}
}
