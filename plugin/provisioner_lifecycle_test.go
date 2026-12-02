package plugin

import (
	"context"
	"reflect"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"rackbill.com/sdk/plugin/proto"
)

type lifecycleProvisioner struct {
	order   ProvisionInput
	action  ServiceActionInput
	method  string
	renewal ServiceRenewInput
	err     error
}

func (p *lifecycleProvisioner) Describe(context.Context) (ProvisionerInfo, error) {
	return ProvisionerInfo{
		Name: "licenses", SupportsRenew: true,
		ConfigFields: []ConfigField{{Key: "endpoint", Scope: ScopeTenant}, {Key: "edition"}},
	}, p.err
}

func (p *lifecycleProvisioner) Provision(_ context.Context, in ProvisionInput) (ProvisionResult, error) {
	p.order = in
	if in.Config["edition"] == "" {
		return ProvisionResult{Status: ProvisionFailed, FailureReason: "edition is required"}, nil
	}
	return ProvisionResult{Status: ProvisionSucceeded, ExternalRef: "license/48", Details: map[string]string{"edition": in.Config["edition"]}}, p.err
}

func (p *lifecycleProvisioner) Suspend(_ context.Context, in ServiceActionInput) (ServiceActionResult, error) {
	p.method, p.action = "suspend", in
	return ServiceActionResult{Status: ProvisionSucceeded}, p.err
}

func (p *lifecycleProvisioner) Unsuspend(_ context.Context, in ServiceActionInput) (ServiceActionResult, error) {
	p.method, p.action = "unsuspend", in
	if in.ExternalRef == "license/expired" {
		return ServiceActionResult{Status: ProvisionFailed, FailureReason: "license expired"}, nil
	}
	return ServiceActionResult{Status: ProvisionSucceeded}, p.err
}

func (p *lifecycleProvisioner) Terminate(_ context.Context, in ServiceActionInput) (ServiceActionResult, error) {
	p.method, p.action = "terminate", in
	return ServiceActionResult{Status: ProvisionSucceeded}, p.err
}

func (p *lifecycleProvisioner) RenewService(_ context.Context, in ServiceRenewInput) (ServiceActionResult, error) {
	p.renewal = in
	return ServiceActionResult{Status: ProvisionSucceeded}, p.err
}

// A Go zero time also survives a round trip as a negative Unix timestamp.
// Plugins in other languages rely on the specified zero wire value.
type provisionPeriodWire struct {
	proto.ProvisionerClient
	periodEndUnix int64
}

func (w *provisionPeriodWire) Provision(ctx context.Context, req *proto.ProvisionRequest, opts ...grpc.CallOption) (*proto.ProvisionResponse, error) {
	w.periodEndUnix = req.PeriodEndUnix
	return w.ProvisionerClient.Provision(ctx, req, opts...)
}

func TestProvisionerOrderAndRenewal(t *testing.T) {
	provider := &lifecycleProvisioner{}
	wire := &provisionPeriodWire{ProvisionerClient: dialProvisionerRPC(t, provider)}
	client := ProvisionerClient(wire)
	ctx := t.Context()
	info, err := client.Describe(ctx)
	if err != nil || !info.SupportsRenew || info.PlacesOnNodes() || !info.HasTenantSettings() || !HasScope(info.ConfigFields, ScopeProduct) {
		t.Fatalf("license provisioner description = %+v, err %v", info, err)
	}

	order := ProvisionInput{
		TenantID: "company-a", AccountID: "account-17", AccountEmail: "owner@example.test", AccountName: "Web studio",
		ServiceID: "service-8", Label: "editor seats", Config: map[string]string{"edition": "team", "seats": "3"},
		PeriodEnd: time.Date(2040, 6, 1, 9, 0, 0, 123, time.FixedZone("buyer", -7*60*60)),
	}
	created, err := client.Provision(ctx, order)
	wantOrder := order
	wantOrder.PeriodEnd = order.PeriodEnd.UTC().Truncate(time.Second)
	if wire.periodEndUnix != order.PeriodEnd.Unix() {
		t.Fatalf("period_end_unix = %d, want %d", wire.periodEndUnix, order.PeriodEnd.Unix())
	}
	wantResult := ProvisionResult{Status: ProvisionSucceeded, ExternalRef: "license/48", Details: map[string]string{"edition": "team"}}
	if err != nil || !reflect.DeepEqual(provider.order, wantOrder) || !reflect.DeepEqual(created, wantResult) {
		t.Fatalf("Provision received %+v, returned %+v, err %v", provider.order, created, err)
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	nextOrder := order
	nextOrder.ServiceID = "service-9"
	if result, err := client.Provision(canceledCtx, nextOrder); status.Code(err) != codes.Canceled || !reflect.DeepEqual(result, ProvisionResult{}) || provider.order.ServiceID != order.ServiceID {
		t.Fatalf("canceled order = %+v, err %v, last order received %q", result, err, provider.order.ServiceID)
	}

	renewal := ServiceRenewInput{
		TenantID: order.TenantID, ServiceID: order.ServiceID, ExternalRef: created.ExternalRef,
		Config: order.Config, PeriodEnd: order.PeriodEnd.AddDate(0, 1, 0),
	}
	renewed, err := client.(ServiceRenewer).RenewService(ctx, renewal)
	wantRenewal := renewal
	wantRenewal.PeriodEnd = renewal.PeriodEnd.UTC().Truncate(time.Second)
	if err != nil || !reflect.DeepEqual(provider.renewal, wantRenewal) || renewed != (ServiceActionResult{Status: ProvisionSucceeded}) {
		t.Fatalf("RenewService received %+v, returned %+v, err %v", provider.renewal, renewed, err)
	}

	// A one-time order has no paid-through date. A plugin's declared failure
	// is returned as a result so the host can record the reason.
	order.PeriodEnd = time.Time{}
	order.Config = nil
	failed, err := client.Provision(ctx, order)
	if wire.periodEndUnix != 0 {
		t.Fatalf("one-time order period_end_unix = %d, want 0", wire.periodEndUnix)
	}
	if err != nil || !provider.order.PeriodEnd.IsZero() || !reflect.DeepEqual(failed, ProvisionResult{Status: ProvisionFailed, FailureReason: "edition is required"}) {
		t.Fatalf("one-time order period end = %v, result %+v, err %v", provider.order.PeriodEnd, failed, err)
	}
}

func TestProvisionerServiceActions(t *testing.T) {
	provider := &lifecycleProvisioner{}
	client := pluginTestClient[Provisioner](t, &ProvisionerPlugin{Impl: provider}, &ProvisionerPlugin{})
	for _, tc := range []struct {
		name, ref string
		call      func(context.Context, ServiceActionInput) (ServiceActionResult, error)
		want      ServiceActionResult
	}{
		{"suspend", "license/78", client.Suspend, ServiceActionResult{Status: ProvisionSucceeded}},
		{"unsuspend", "license/78", client.Unsuspend, ServiceActionResult{Status: ProvisionSucceeded}},
		{"unsuspend", "license/expired", client.Unsuspend, ServiceActionResult{Status: ProvisionFailed, FailureReason: "license expired"}},
		{"terminate", "license/78", client.Terminate, ServiceActionResult{Status: ProvisionSucceeded}},
	} {
		t.Run(tc.name+"/"+tc.ref, func(t *testing.T) {
			in := ServiceActionInput{TenantID: "company-b", ServiceID: "service-" + tc.name, ExternalRef: tc.ref, Config: map[string]string{"edition": "studio"}}
			result, err := tc.call(t.Context(), in)
			if err != nil || result != tc.want || provider.method != tc.name || !reflect.DeepEqual(provider.action, in) {
				t.Fatalf("%s received %+v, returned %+v, err %v", provider.method, provider.action, result, err)
			}
		})
	}
}

func TestProvisionerLifecycleRPCErrors(t *testing.T) {
	provider := &lifecycleProvisioner{err: status.Error(codes.ResourceExhausted, "provider rate limit")}
	client := pluginTestClient[Provisioner](t, &ProvisionerPlugin{Impl: provider}, &ProvisionerPlugin{})
	ctx := t.Context()
	if info, err := client.Describe(ctx); status.Code(err) != codes.ResourceExhausted || !reflect.DeepEqual(info, ProvisionerInfo{}) {
		t.Fatalf("failed description = %+v, err %v", info, err)
	}
	order := ProvisionInput{TenantID: "host-a", ServiceID: "service-8", Config: map[string]string{"edition": "team"}}
	if result, err := client.Provision(ctx, order); status.Code(err) != codes.ResourceExhausted || !reflect.DeepEqual(result, ProvisionResult{}) {
		t.Fatalf("failed order = %+v, err %v", result, err)
	}
	renewal := ServiceRenewInput{TenantID: order.TenantID, ServiceID: order.ServiceID, ExternalRef: "license/48", Config: order.Config, PeriodEnd: time.Unix(2_200_000_000, 0)}
	if result, err := client.(ServiceRenewer).RenewService(ctx, renewal); status.Code(err) != codes.ResourceExhausted || result != (ServiceActionResult{}) {
		t.Fatalf("failed renewal = %+v, err %v", result, err)
	}
	action := ServiceActionInput{TenantID: order.TenantID, ServiceID: order.ServiceID, ExternalRef: renewal.ExternalRef}
	for name, call := range map[string]func(context.Context, ServiceActionInput) (ServiceActionResult, error){
		"suspend": client.Suspend, "unsuspend": client.Unsuspend, "terminate": client.Terminate,
	} {
		t.Run(name, func(t *testing.T) {
			result, err := call(t.Context(), action)
			if status.Code(err) != codes.ResourceExhausted || status.Convert(err).Message() != "provider rate limit" || result != (ServiceActionResult{}) {
				t.Fatalf("failed %s = %+v, err %v", name, result, err)
			}
		})
	}
}
