package plugin

import (
	"context"
	"reflect"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type licenseProvider struct {
	lifecycleProvisioner
	details  LicenseDetails
	checks   LicenseCheckPage
	from, to time.Time
	edit     LicenseAllowlistEdit
	editErr  error
}

func (p *licenseProvider) Describe(context.Context) (ProvisionerInfo, error) {
	return ProvisionerInfo{Name: "license", SupportsLicense: true, SupportsLicenseAllowlists: true}, nil
}
func (p *licenseProvider) ServiceLicense(_ context.Context, ref ServiceActionInput) (LicenseDetails, error) {
	p.action = ref
	return p.details, nil
}
func (p *licenseProvider) ServiceLicenseChecks(_ context.Context, ref ServiceActionInput, page, limit int32) (LicenseCheckPage, error) {
	p.action = ref
	p.checks.Page, p.checks.Limit = page, limit
	return p.checks, nil
}
func (p *licenseProvider) ServiceLicenseUsage(_ context.Context, ref ServiceActionInput, from, to time.Time) (float64, error) {
	p.action, p.from, p.to = ref, from, to
	return 7, nil
}
func (p *licenseProvider) ResetLicenseIPs(_ context.Context, ref ServiceActionInput) (ServiceActionResult, error) {
	p.action = ref
	return ServiceActionResult{Status: ProvisionSucceeded}, nil
}

func (p *licenseProvider) EditLicenseAllowlist(_ context.Context, ref ServiceActionInput, edit LicenseAllowlistEdit) (ServiceActionResult, error) {
	p.action, p.edit = ref, edit
	return ServiceActionResult{Status: ProvisionSucceeded}, p.editErr
}

func TestServiceLicenseRPCRoundTrip(t *testing.T) {
	denied, next, stamp := false, int32(3), "2026-12-01T00:00:00Z"
	samples, failures := int32(5), int32(0)
	id, key, product, group := "license-id", "key/%", "Editor", "group"
	ref := ServiceActionInput{TenantID: "tenant", ServiceID: "service", ExternalRef: key, Config: map[string]string{"team_id": "team"}}
	p := &licenseProvider{details: LicenseDetails{
		ID: &id, Key: key, ProductID: "product", ProductName: &product, ProductGroupID: &group, Type: "timed", Status: "active", EffectiveStatus: "expired",
		ExpiresAt: &stamp, CreatedAt: &stamp, UpdatedAt: &stamp, Features: []string{"api"}, Releases: []string{"stable"},
		AllowedIPs: []string{"192.0.2.1"}, AllowedNetworks: []string{"192.0.2.0/24"}, AutoAllowedIP: true, AutoAllowedIPLimit: 2,
		EffectiveIPRestrictionsDisabled: &denied, CheckHealth: LicenseCheckHealth{State: "available", SampledChecks: &samples, IPRestrictionFailures: &failures},
		Entitlements: map[string]LicenseEntitlement{"support": {Active: true}, "updates": {ExpiresAt: &stamp}},
	}, checks: LicenseCheckPage{Logs: []LicenseCheck{
		{ID: &id, CreatedAt: stamp, IPAddress: "192.0.2.1", ReportedIP: &id, UserAgent: "app", StatusCode: 200, Valid: &denied, Reason: &id, Version: &id, Feature: &id},
		{CreatedAt: stamp, StatusCode: 200},
	}, NextPage: &next}}
	client := ProvisionerClient(dialProvisionerRPC(t, p))
	info, err := client.Describe(t.Context())
	if err != nil || !info.SupportsLicense || !info.SupportsLicenseAllowlists {
		t.Fatalf("describe %+v, error %v", info, err)
	}
	m := client.(LicenseManager)
	got, err := m.ServiceLicense(t.Context(), ref)
	if err != nil || !reflect.DeepEqual(got, p.details) || !reflect.DeepEqual(p.action, ref) {
		t.Fatalf("details %+v, ref %+v, error %v", got, p.action, err)
	}
	logs, err := m.ServiceLicenseChecks(t.Context(), ref, 2, 20)
	if err != nil || logs.Page != 2 || logs.Limit != 20 || !reflect.DeepEqual(logs, p.checks) {
		t.Fatalf("checks %+v, error %v", logs, err)
	}
	p.details.CheckHealth = LicenseCheckHealth{State: "unavailable"}
	got, err = m.ServiceLicense(t.Context(), ref)
	if err != nil || !reflect.DeepEqual(got.CheckHealth, p.details.CheckHealth) {
		t.Fatalf("unavailable check health %+v, error %v", got.CheckHealth, err)
	}
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, 0)
	peak, err := m.ServiceLicenseUsage(t.Context(), ref, from, to)
	if err != nil || peak != 7 || !p.from.Equal(from) || !p.to.Equal(to) {
		t.Fatalf("usage %v from %v to %v, error %v", peak, p.from, p.to, err)
	}
	if res, err := m.ResetLicenseIPs(t.Context(), ref); err != nil || res.Status != ProvisionSucceeded || !reflect.DeepEqual(p.action, ref) {
		t.Fatalf("reset %+v, error %v", res, err)
	}
	older := ProvisionerClient(dialProvisionerRPC(t, &lifecycleProvisioner{})).(LicenseManager)
	editor := client.(LicenseAllowlistEditor)
	old, replacement, empty := "192.0.2.1", "192.0.2.2", ""
	for _, edit := range []LicenseAllowlistEdit{
		{List: LicenseAllowlistIPs, Value: &old},
		{List: LicenseAllowlistIPs, Previous: &old, Value: &replacement},
		{List: LicenseAllowlistNetworks, Previous: &empty},
	} {
		res, err := editor.EditLicenseAllowlist(t.Context(), ref, edit)
		if err != nil || res.Status != ProvisionSucceeded || !reflect.DeepEqual(p.action, ref) || !reflect.DeepEqual(p.edit, edit) {
			t.Fatalf("allowlist result %+v, edit %+v, error %v", res, p.edit, err)
		}
	}
	p.editErr = Refused("Already present.")
	if _, err := editor.EditLicenseAllowlist(t.Context(), ref, p.edit); err == nil {
		t.Fatal("expected a refusal")
	} else if reason, ok := IsRefused(err); !ok || reason != "Already present." {
		t.Fatalf("allowlist refusal %v", err)
	}
	if _, err := older.(LicenseAllowlistEditor).EditLicenseAllowlist(t.Context(), ref, p.edit); status.Code(err) != codes.Unimplemented {
		t.Fatalf("legacy allowlist provider error %v", err)
	}
	if _, err := older.ServiceLicense(t.Context(), ref); status.Code(err) != codes.Unimplemented {
		t.Fatalf("unsupported provider: %v", err)
	}
}
