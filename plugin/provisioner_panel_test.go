package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type hostingPanel struct {
	Provisioner
	info   ProvisionerInfo
	ref    PanelRef
	userIP string
	login  PanelLogin
	gauges []PanelUsageGauge
	err    error
}

func (p *hostingPanel) Describe(context.Context) (ProvisionerInfo, error) {
	return p.info, nil
}

func (p *hostingPanel) PanelLoginURL(_ context.Context, ref PanelRef, userIP string) (PanelLogin, error) {
	p.ref, p.userIP = ref, userIP
	return p.login, p.err
}

func (p *hostingPanel) PanelUsage(_ context.Context, ref PanelRef) ([]PanelUsageGauge, error) {
	p.ref = ref
	return p.gauges, p.err
}

func TestProvisionerPanelLogin(t *testing.T) {
	panel := &hostingPanel{info: ProvisionerInfo{SupportsPanelLogin: true, RequiresDomain: true}, login: PanelLogin{
		Status: ProvisionSucceeded, LoginURL: "https://panel.example.test/session/one-use", ExpiresUnix: 2_200_009_001,
	}}
	provisioner := pluginTestClient[Provisioner](t, &ProvisionerPlugin{Impl: panel}, &ProvisionerPlugin{})
	ctx := t.Context()
	info, err := provisioner.Describe(ctx)
	if err != nil || !info.SupportsPanelLogin || info.SupportsPanelUsage || !info.RequiresDomain {
		t.Fatalf("login-only capabilities = %+v, err %v", info, err)
	}
	client := provisioner.(PanelAccess)
	ref := PanelRef{TenantID: "host-a", ServiceID: "service-4", ExternalRef: "subscription/38", Config: map[string]string{"node": "web-2"}}
	const userIP = "2001:db8:2::9"
	login, err := client.PanelLoginURL(ctx, ref, userIP)
	if err != nil || login != panel.login || panel.userIP != userIP || !reflect.DeepEqual(panel.ref, ref) {
		t.Fatalf("panel login received %+v and IP %q, ticket matches %t, err %v", panel.ref, panel.userIP, login == panel.login, err)
	}

	// A denial belongs in the response. A transport error must discard any
	// ticket a provider happened to return alongside its error.
	panel.login = PanelLogin{Status: ProvisionFailed, FailureReason: "login disabled for this subscription"}
	if login, err := client.PanelLoginURL(ctx, ref, userIP); err != nil || login != panel.login {
		t.Fatalf("declared login failure = %+v, err %v", login, err)
	}
	panel.login = PanelLogin{Status: ProvisionSucceeded, LoginURL: "https://panel.example.test/session/obsolete"}
	panel.err = status.Error(codes.Unavailable, "session service offline")
	if login, err := client.PanelLoginURL(ctx, ref, userIP); status.Code(err) != codes.Unavailable || login != (PanelLogin{}) {
		t.Fatalf("unavailable session service returned a ticket %t, err %v", login.LoginURL != "", err)
	}
}

func TestProvisionerPanelUsage(t *testing.T) {
	panel := &hostingPanel{info: ProvisionerInfo{SupportsPanelUsage: true}, gauges: []PanelUsageGauge{
		{Metric: "storage", Label: "Espace disque", Used: 5<<30 + 23, Limit: 30 << 30, Unit: "bytes"},
		{Metric: "traffic", Label: "Transfer this period", Used: 57 << 30, Limit: 0, Unit: "bytes"},
	}}
	provisioner := pluginTestClient[Provisioner](t, &ProvisionerPlugin{Impl: panel}, &ProvisionerPlugin{})
	ctx := t.Context()
	info, err := provisioner.Describe(ctx)
	if err != nil || !info.SupportsPanelUsage || info.SupportsPanelLogin {
		t.Fatalf("usage-only capabilities = %+v, err %v", info, err)
	}
	client := provisioner.(PanelAccess)
	ref := PanelRef{TenantID: "host-b", ServiceID: "service-9", ExternalRef: "subscription/19", Config: map[string]string{"node": "web-4"}}
	gauges, err := client.PanelUsage(ctx, ref)
	if err != nil || !reflect.DeepEqual(gauges, panel.gauges) || !reflect.DeepEqual(panel.ref, ref) {
		t.Fatalf("panel usage received %+v, returned %+v, err %v", panel.ref, gauges, err)
	}
	panel.err = status.Error(codes.Unavailable, "storage statistics unavailable")
	if gauges, err := client.PanelUsage(ctx, ref); status.Code(err) != codes.Unavailable || len(gauges) != 0 {
		t.Fatalf("failed usage read = %+v, err %v", gauges, err)
	}
	panel.err, panel.gauges = nil, nil
	if gauges, err := client.PanelUsage(ctx, ref); err != nil || len(gauges) != 0 {
		t.Fatalf("empty usage read = %+v, err %v", gauges, err)
	}
}
