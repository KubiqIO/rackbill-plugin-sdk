package plugin

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type licenseProvider struct {
	lifecycleProvisioner
	details   LicenseDetails
	checks    LicenseCheckPage
	from, to  time.Time
	edit      LicenseAllowlistEdit
	editErr   error
	detailErr error
	checksErr error
	usageErr  error
	resetErr  error
}

func (p *licenseProvider) Describe(context.Context) (ProvisionerInfo, error) {
	return ProvisionerInfo{Name: "license", SupportsLicense: true, SupportsLicenseAllowlists: true}, nil
}
func (p *licenseProvider) ServiceLicense(_ context.Context, ref ServiceActionInput) (LicenseDetails, error) {
	p.action = ref
	if p.detailErr != nil {
		return LicenseDetails{}, p.detailErr
	}
	return p.details, nil
}
func (p *licenseProvider) ServiceLicenseChecks(_ context.Context, ref ServiceActionInput, page, limit int32) (LicenseCheckPage, error) {
	p.action = ref
	p.checks.Page, p.checks.Limit = page, limit
	if p.checksErr != nil {
		return LicenseCheckPage{}, p.checksErr
	}
	return p.checks, nil
}
func (p *licenseProvider) ServiceLicenseUsage(_ context.Context, ref ServiceActionInput, from, to time.Time) (float64, error) {
	p.action, p.from, p.to = ref, from, to
	if p.usageErr != nil {
		return 0, p.usageErr
	}
	return 7, nil
}
func (p *licenseProvider) ResetLicenseIPs(_ context.Context, ref ServiceActionInput) (ServiceActionResult, error) {
	p.action = ref
	if p.resetErr != nil {
		return ServiceActionResult{}, p.resetErr
	}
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
	if _, err := older.ServiceLicenseChecks(t.Context(), ref, 1, 10); status.Code(err) != codes.Unimplemented {
		t.Fatalf("unsupported provider checks: %v", err)
	}
	if _, err := older.ServiceLicenseUsage(t.Context(), ref, from, to); status.Code(err) != codes.Unimplemented {
		t.Fatalf("unsupported provider usage: %v", err)
	}
	if _, err := older.ResetLicenseIPs(t.Context(), ref); status.Code(err) != codes.Unimplemented {
		t.Fatalf("unsupported provider reset: %v", err)
	}

	// Refused and internal errors propagate through every LicenseManager RPC.
	p.detailErr = Refused("License is revoked.")
	if _, err := m.ServiceLicense(t.Context(), ref); err == nil {
		t.Fatal("expected ServiceLicense refusal")
	} else if reason, ok := IsRefused(err); !ok || reason != "License is revoked." {
		t.Fatalf("ServiceLicense refusal = %v", err)
	}
	p.checksErr = Refused("Check history unavailable.")
	if _, err := m.ServiceLicenseChecks(t.Context(), ref, 1, 10); err == nil {
		t.Fatal("expected ServiceLicenseChecks refusal")
	} else if reason, ok := IsRefused(err); !ok || reason != "Check history unavailable." {
		t.Fatalf("ServiceLicenseChecks refusal = %v", err)
	}
	p.usageErr = errors.New("upstream timeout")
	if _, err := m.ServiceLicenseUsage(t.Context(), ref, from, to); err == nil || !strings.Contains(err.Error(), "upstream timeout") {
		t.Fatalf("ServiceLicenseUsage error = %v", err)
	}
	p.resetErr = errors.New("reset failed")
	if _, err := m.ResetLicenseIPs(t.Context(), ref); err == nil || !strings.Contains(err.Error(), "reset failed") {
		t.Fatalf("ResetLicenseIPs error = %v", err)
	}

	// Nil proto decoders degrade cleanly without panicking.
	if got := decodeLicenseEntitlement(nil); got != (LicenseEntitlement{}) {
		t.Fatalf("decodeLicenseEntitlement(nil) = %+v", got)
	}
	if got := decodeLicenseCheckHealth(nil); got != (LicenseCheckHealth{}) {
		t.Fatalf("decodeLicenseCheckHealth(nil) = %+v", got)
	}
	if got := decodeLicenseDetails(nil); got.Key != "" || len(got.Entitlements) != 0 {
		t.Fatalf("decodeLicenseDetails(nil) = %+v", got)
	}
	if got := decodeLicenseCheck(nil); got != (LicenseCheck{}) {
		t.Fatalf("decodeLicenseCheck(nil) = %+v", got)
	}
	if got := decodeLicenseCheckPage(nil); got.Page != 0 || len(got.Logs) != 0 {
		t.Fatalf("decodeLicenseCheckPage(nil) = %+v", got)
	}
}

func TestLicenseAllowlistEditValidate(t *testing.T) {
	str := func(v string) *string { return &v }
	cases := []struct {
		name    string
		edit    LicenseAllowlistEdit
		wantErr string
	}{
		{
			name:    "unknown list rejected",
			edit:    LicenseAllowlistEdit{List: "domains", Value: str("192.0.2.1")},
			wantErr: "Choose the IP or network allowlist.",
		},
		{
			name:    "missing previous and value rejected",
			edit:    LicenseAllowlistEdit{List: LicenseAllowlistIPs},
			wantErr: "Supply an entry to add, edit or remove.",
		},
		{
			name: "removing legacy malformed entry is allowed",
			edit: LicenseAllowlistEdit{List: LicenseAllowlistIPs, Previous: str("legacy-non-ip")},
		},
		{
			name: "valid IPv4 with surrounding whitespace",
			edit: LicenseAllowlistEdit{List: LicenseAllowlistIPs, Value: str("  192.0.2.10  ")},
		},
		{
			name: "valid IPv6 address",
			edit: LicenseAllowlistEdit{List: LicenseAllowlistIPs, Value: str("2001:db8::1")},
		},
		{
			name:    "zoned IPv6 rejected",
			edit:    LicenseAllowlistEdit{List: LicenseAllowlistIPs, Value: str("fe80::1%eth0")},
			wantErr: "Enter an IPv4 or IPv6 address.",
		},
		{
			name:    "CIDR in IP allowlist rejected",
			edit:    LicenseAllowlistEdit{List: LicenseAllowlistIPs, Value: str("192.0.2.0/24")},
			wantErr: "Enter an IPv4 or IPv6 address.",
		},
		{
			name: "canonical IPv4 CIDR accepted",
			edit: LicenseAllowlistEdit{List: LicenseAllowlistNetworks, Value: str("192.0.2.0/24")},
		},
		{
			name: "canonical IPv6 CIDR accepted",
			edit: LicenseAllowlistEdit{List: LicenseAllowlistNetworks, Value: str("2001:db8::/32")},
		},
		{
			name:    "bare IP in network allowlist rejected",
			edit:    LicenseAllowlistEdit{List: LicenseAllowlistNetworks, Value: str("192.0.2.1")},
			wantErr: "Enter an IPv4 or IPv6 network in CIDR notation.",
		},
		{
			name:    "unmasked host-bits CIDR suggests network address",
			edit:    LicenseAllowlistEdit{List: LicenseAllowlistNetworks, Value: str("192.0.2.42/24")},
			wantErr: "Use the network address 192.0.2.0/24 for this prefix.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.edit.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate(%+v) = %v, want nil", tc.edit, err)
				}
				return
			}
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("Validate(%+v) = %v, want %q", tc.edit, err, tc.wantErr)
			}
		})
	}
}
