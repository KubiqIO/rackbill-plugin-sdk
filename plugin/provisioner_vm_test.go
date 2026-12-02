package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"rackbill.com/sdk/plugin/proto"
)

type monitoredVM struct {
	vmFeatureProvider
	state     VMState
	samples   []VMMetricSample
	console   VMConsole
	action    string
	timeframe string
}

func (p *monitoredVM) VMState(_ context.Context, ref VMRef) (VMState, error) {
	p.checkRef(ref)
	return p.state, p.err
}

func (p *monitoredVM) VMPower(_ context.Context, ref VMRef, action string) (ServiceActionResult, error) {
	p.checkRef(ref)
	p.action = action
	return ServiceActionResult{Status: ProvisionFailed, FailureReason: "guest is locked for backup"}, p.err
}

func (p *monitoredVM) VMMetrics(_ context.Context, ref VMRef, timeframe string) ([]VMMetricSample, error) {
	p.checkRef(ref)
	p.timeframe = timeframe
	return p.samples, p.err
}

func (p *monitoredVM) VMConsole(_ context.Context, ref VMRef) (VMConsole, error) {
	p.checkRef(ref)
	return p.console, p.err
}

func (p *monitoredVM) VMResetPassword(_ context.Context, ref VMRef) (string, error) {
	p.checkRef(ref)
	return "temporary-guest-password", p.err
}

func TestProvisionerVMManagement(t *testing.T) {
	provider := &monitoredVM{
		vmFeatureProvider: vmFeatureProvider{t: t, info: ProvisionerInfo{
			SupportsVM: true, SupportsConsole: true, SupportsPasswordReset: true, MetricsWindowSeconds: 300,
		}},
		state: VMState{State: VMRunning, UptimeSeconds: 178_291, Details: map[string]string{"hostname": "builder.example.test", "node": "west-2"}},
		samples: []VMMetricSample{
			{UnixSeconds: 2_200_000_019, CPUPct: 17.25, MemBytes: 9 << 30, MemTotalBytes: 24 << 30,
				DiskBytes: 53 << 30, DiskTotalBytes: 160 << 30, NetInBps: 88019, NetOutBps: 1827},
			{UnixSeconds: 2_200_000_079, CPUPct: 8.5, MemBytes: 7 << 30, MemTotalBytes: 24 << 30},
		},
		console: VMConsole{Type: "vnc", WebsocketURL: "wss://node.example.test/guests/84/vnc", Headers: map[string]string{"X-Console-Session": "session-86"},
			Password: "console-ticket", CAPEM: "-----BEGIN CERTIFICATE-----\nY2E=\n-----END CERTIFICATE-----\n", ExpiresUnix: 2_200_000_150},
	}
	client := pluginTestClient[Provisioner](t, &ProvisionerPlugin{Impl: provider}, &ProvisionerPlugin{})
	vm := client.(VMManager)
	ctx, ref := t.Context(), vmFeatureRef()
	info, err := client.Describe(ctx)
	if err != nil || !info.SupportsVM || !info.SupportsConsole || !info.SupportsPasswordReset || info.MetricsWindowSeconds != 300 {
		t.Fatalf("VM capability description = %+v, err %v", info, err)
	}
	state, err := vm.VMState(ctx, ref)
	if err != nil || !reflect.DeepEqual(state, provider.state) {
		t.Fatalf("VM state = %+v, want %+v, err %v", state, provider.state, err)
	}
	power, err := vm.VMPower(ctx, ref, VMActionShutdown)
	wantPower := ServiceActionResult{Status: ProvisionFailed, FailureReason: "guest is locked for backup"}
	if err != nil || power != wantPower || provider.action != VMActionShutdown {
		t.Fatalf("power action %q returned %+v, err %v", provider.action, power, err)
	}
	samples, err := vm.VMMetrics(ctx, ref, VMTimeframeDay)
	if err != nil || !reflect.DeepEqual(samples, provider.samples) || provider.timeframe != VMTimeframeDay {
		t.Fatalf("metrics for %q = %+v, want %+v, err %v", provider.timeframe, samples, provider.samples, err)
	}
	console, err := vm.VMConsole(ctx, ref)
	if err != nil || !reflect.DeepEqual(console, provider.console) {
		t.Fatalf("console connection differs from provider response, err %v", err)
	}
	password, err := client.(VMPasswordResetter).VMResetPassword(ctx, ref)
	if err != nil || password != "temporary-guest-password" {
		t.Fatalf("reset password differs from provider response, err %v", err)
	}

	// A VM with no resource history must produce an empty series.
	provider.samples = nil
	if samples, err := vm.VMMetrics(ctx, ref, VMTimeframeCurrent); err != nil || len(samples) != 0 || provider.timeframe != VMTimeframeCurrent {
		t.Fatalf("empty current metrics = %+v for %q, err %v", samples, provider.timeframe, err)
	}
}

func checkVMRPCError(t *testing.T, operation string, code codes.Code, empty bool, err error) {
	t.Helper()
	if _, refused := IsRefused(err); refused || !empty || status.Code(err) != code {
		t.Errorf("%s returned empty result %t, err %v (want %v)", operation, empty, err, code)
	}
}

func TestProvisionerVMManagementErrors(t *testing.T) {
	offline := &monitoredVM{
		vmFeatureProvider: vmFeatureProvider{t: t, err: status.Error(codes.Unavailable, "hypervisor offline")},
		state:             VMState{State: VMRunning}, samples: []VMMetricSample{{UnixSeconds: 2_200_000_019}},
		console: VMConsole{Password: "obsolete-ticket"},
	}
	for _, tc := range []struct {
		name string
		impl Provisioner
		code codes.Code
	}{
		{"provider offline", offline, codes.Unavailable},
		{"provider without VM support", testProvisioner{}, codes.Unimplemented},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := pluginTestClient[Provisioner](t, &ProvisionerPlugin{Impl: tc.impl}, &ProvisionerPlugin{})
			vm := client.(VMManager)
			ctx, ref := t.Context(), vmFeatureRef()
			state, err := vm.VMState(ctx, ref)
			checkVMRPCError(t, "state", tc.code, reflect.DeepEqual(state, VMState{}), err)
			power, err := vm.VMPower(ctx, ref, VMActionStop)
			checkVMRPCError(t, "power", tc.code, power == (ServiceActionResult{}), err)
			samples, err := vm.VMMetrics(ctx, ref, VMTimeframeWeek)
			checkVMRPCError(t, "metrics", tc.code, len(samples) == 0, err)
			console, err := vm.VMConsole(ctx, ref)
			checkVMRPCError(t, "console", tc.code, reflect.DeepEqual(console, VMConsole{}), err)
			password, err := client.(VMPasswordResetter).VMResetPassword(ctx, ref)
			checkVMRPCError(t, "reset password", tc.code, password == "", err)
		})
	}
}

// Older plugins can mint a console ticket without a CA bundle or expiry hint.
type legacyVMConsole struct {
	proto.UnimplementedProvisionerServer
	allowInsecure bool
}

func (s *legacyVMConsole) GetVMConsole(_ context.Context, req *proto.VMRequest) (*proto.VMConsoleResponse, error) {
	want := vmFeatureRef()
	if req.TenantId != want.TenantID || req.ServiceId != want.ServiceID || req.ExternalRef != want.ExternalRef || !reflect.DeepEqual(req.Config, want.Config) {
		return nil, status.Error(codes.InvalidArgument, "unknown guest")
	}
	return &proto.VMConsoleResponse{Type: "vnc", WebsocketUrl: "wss://console.example.test/84", Password: "legacy-ticket", InsecureSkipVerify: s.allowInsecure}, nil
}

func TestProvisionerLegacyConsole(t *testing.T) {
	legacy := &legacyVMConsole{}
	conn := pluginTestConn(t, func(s *grpc.Server) error {
		proto.RegisterProvisionerServer(s, legacy)
		return nil
	})
	client := ProvisionerClient(proto.NewProvisionerClient(conn)).(VMManager)
	for _, allowInsecure := range []bool{false, true} {
		legacy.allowInsecure = allowInsecure
		console, err := client.VMConsole(t.Context(), vmFeatureRef())
		want := VMConsole{Type: "vnc", WebsocketURL: "wss://console.example.test/84", Password: "legacy-ticket", InsecureSkipVerify: allowInsecure}
		if err != nil || !reflect.DeepEqual(console, want) {
			t.Fatalf("legacy console ticket or TLS settings differ with insecure_skip_verify=%t, err %v", allowInsecure, err)
		}
	}
}
