package plugin

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"rackbill.com/sdk/plugin/proto"
)

type registryOrders struct {
	Registrar
	searched, delegated, polled DomainRef
	registered                  RegisterInput
	renewed                     RenewInput
	transferred                 TransferInput
	nameservers                 []string
	pollOrder                   string
	result                      DomainOpResult
	state                       DomainStatus
	err                         error
}

func (r *registryOrders) Describe(context.Context) (RegistrarInfo, error) {
	return RegistrarInfo{Name: "registry", SupportsTransfers: true}, r.err
}

func (r *registryOrders) CheckAvailability(_ context.Context, tenant, domain string, config map[string]string) (bool, string, error) {
	r.searched = DomainRef{TenantID: tenant, Domain: domain, Config: config}
	if domain == "reserved.example.test" {
		return false, "reserved by the registry", nil
	}
	return true, "", r.err
}

func (r *registryOrders) Register(_ context.Context, in RegisterInput) (DomainOpResult, error) {
	r.registered = in
	return r.result, r.err
}

func (r *registryOrders) Renew(_ context.Context, in RenewInput) (DomainOpResult, error) {
	r.renewed = in
	return r.result, r.err
}

func (r *registryOrders) Transfer(_ context.Context, in TransferInput) (DomainOpResult, error) {
	r.transferred = in
	return r.result, r.err
}

func (r *registryOrders) SetNameservers(_ context.Context, ref DomainRef, ns []string) (DomainOpResult, error) {
	r.delegated, r.nameservers = ref, ns
	return r.result, r.err
}

func (r *registryOrders) Status(_ context.Context, ref DomainRef, order string) (DomainStatus, error) {
	r.polled, r.pollOrder = ref, order
	return r.state, r.err
}

func TestRegistrarRegistrationAndRenewalRoundTrip(t *testing.T) {
	registry := &registryOrders{}
	client := dialRegistrar(t, registry)
	ctx := t.Context()
	ref := DomainRef{
		TenantID: "company-4", ServiceID: "domain-15", Domain: "bookshop.example.test",
		Config: map[string]string{"account": "retail", "contact_profile": "uk"},
	}
	for _, search := range []struct {
		domain    string
		available bool
		reason    string
	}{
		{ref.Domain, true, ""},
		{"reserved.example.test", false, "reserved by the registry"},
	} {
		available, reason, err := client.CheckAvailability(ctx, ref.TenantID, search.domain, ref.Config)
		want := DomainRef{TenantID: ref.TenantID, Domain: search.domain, Config: ref.Config}
		if err != nil || available != search.available || reason != search.reason || !reflect.DeepEqual(registry.searched, want) {
			t.Fatalf("search %+v returned available=%t, reason=%q, err=%v", registry.searched, available, reason, err)
		}
	}
	registry.err = status.Error(codes.Unavailable, "registry search is offline")
	if available, reason, err := client.CheckAvailability(ctx, ref.TenantID, ref.Domain, ref.Config); status.Code(err) != codes.Unavailable || available || reason != "" {
		t.Fatalf("offline search returned available=%t, reason=%q, err=%v", available, reason, err)
	}
	registry.err = nil

	local := time.FixedZone("registry", 2*60*60)
	// The registry's local March 1 falls on February 29 in UTC.
	expiry := time.Date(2040, time.March, 1, 0, 30, 42, 0, local)
	registry.result = DomainOpResult{Status: DomainOpSucceeded, OrderRef: "registrations/19", Expires: expiry}
	order := RegisterInput{
		DomainRef: ref, Years: 5, Nameservers: []string{"ns2.example.test", "ns1.example.test"},
		Contact: map[string]string{"name": "Bookshop", "email": "orders@example.test", "country": "GB"},
	}
	registered, err := client.Register(ctx, order)
	if err != nil || !reflect.DeepEqual(registry.registered, order) || registered.Status != DomainOpSucceeded ||
		registered.OrderRef != registry.result.OrderRef || registered.Expires != expiry.UTC() {
		t.Fatalf("registration received %+v, returned %+v, err=%v", registry.registered, registered, err)
	}

	renewal := RenewInput{DomainRef: ref, Years: 1, CurrentExpires: registered.Expires.In(local)}
	nextExpiry := expiry.AddDate(1, 0, 0)
	registry.result = DomainOpResult{Status: DomainOpSucceeded, Expires: nextExpiry}
	renewed, err := client.Renew(ctx, renewal)
	wantRenewal := renewal
	wantRenewal.CurrentExpires = expiry.UTC()
	if err != nil || renewed.Status != DomainOpSucceeded || renewed.Expires != nextExpiry.UTC() || !reflect.DeepEqual(registry.renewed, wantRenewal) {
		t.Fatalf("renewal received %+v, returned %+v, err=%v", registry.renewed, renewed, err)
	}

	// A lost acknowledgement on the following year's renewal leaves polling to confirm its expiry.
	renewal.CurrentExpires = renewed.Expires
	registry.err = status.Error(codes.Unavailable, "registry connection interrupted")
	if result, err := client.Renew(ctx, renewal); status.Code(err) != codes.Unavailable || result != (DomainOpResult{}) {
		t.Fatalf("interrupted renewal returned %+v, err=%v", result, err)
	}
	registry.err = nil
	registry.state = DomainStatus{Status: DomainActive, Expires: nextExpiry.AddDate(1, 0, 0), Nameservers: order.Nameservers}
	current, err := client.Status(ctx, ref, "")
	if err != nil || current.Status != DomainActive || current.Expires != registry.state.Expires.UTC() || !slices.Equal(current.Nameservers, order.Nameservers) ||
		!reflect.DeepEqual(registry.polled, ref) || registry.pollOrder != "" {
		t.Fatalf("renewal status for %+v, order %q = %+v, err=%v", registry.polled, registry.pollOrder, current, err)
	}

	delegation := []string{"ns-a.example.test", "ns-b.example.test"}
	registry.result = DomainOpResult{Status: DomainOpFailed, FailureReason: "nameserver change is on hold"}
	result, err := client.SetNameservers(ctx, ref, delegation)
	if err != nil || result != registry.result || !reflect.DeepEqual(registry.delegated, ref) || !slices.Equal(registry.nameservers, delegation) {
		t.Fatalf("delegation received %+v %v, returned %+v, err=%v", registry.delegated, registry.nameservers, result, err)
	}
}

func TestRegistrarTransferOrderPollingRoundTrip(t *testing.T) {
	registry := &registryOrders{result: DomainOpResult{Status: DomainOpPending, OrderRef: "transfers/628"}}
	client := dialRegistrar(t, registry)
	ctx := t.Context()
	transfer := TransferInput{
		DomainRef: DomainRef{TenantID: "company-7", ServiceID: "domain-42", Domain: "garden.example.test", Config: map[string]string{"account": "wholesale"}},
		AuthCode:  "sample-transfer-code", Contact: map[string]string{"name": "Garden Club", "country": "CA"},
	}
	pending, err := client.Transfer(ctx, transfer)
	if err != nil || pending != registry.result || !reflect.DeepEqual(registry.transferred, transfer) {
		t.Fatalf("transfer received %+v, returned %+v, err=%v", registry.transferred, pending, err)
	}
	for _, state := range []DomainStatus{
		{Status: DomainPending},
		{Status: DomainFailed, FailureReason: "owner approval expired"},
	} {
		registry.state = state
		got, err := client.Status(ctx, transfer.DomainRef, pending.OrderRef)
		if err != nil || !reflect.DeepEqual(got, state) || !reflect.DeepEqual(registry.polled, transfer.DomainRef) || registry.pollOrder != pending.OrderRef {
			t.Fatalf("transfer status for %+v, order %q = %+v, want %+v, err=%v", registry.polled, registry.pollOrder, got, state, err)
		}
	}
}

func TestRegistrarOrderOutageLeavesOutcomeUnknown(t *testing.T) {
	registry := &registryOrders{
		result: DomainOpResult{Status: DomainOpSucceeded, OrderRef: "partial-order"},
		state:  DomainStatus{Status: DomainActive, Nameservers: []string{"ns1.example.test"}},
		err:    status.Error(codes.Unavailable, "registry connection interrupted"),
	}
	client := dialRegistrar(t, registry)
	ctx := t.Context()
	ref := DomainRef{TenantID: "company-4", ServiceID: "domain-15", Domain: "bookshop.example.test"}
	if info, err := client.Describe(ctx); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(info, RegistrarInfo{}) {
		t.Fatalf("interrupted discovery returned %+v, err %v", info, err)
	}
	if order, err := client.Register(ctx, RegisterInput{DomainRef: ref, Years: 2}); status.Code(err) != codes.Unavailable || order != (DomainOpResult{}) {
		t.Fatalf("unconfirmed registration returned %+v, err %v", order, err)
	}
	if order, err := client.Transfer(ctx, TransferInput{DomainRef: ref, AuthCode: "transfer-code"}); status.Code(err) != codes.Unavailable || order != (DomainOpResult{}) {
		t.Fatalf("unconfirmed transfer returned %+v, err %v", order, err)
	}
	if order, err := client.SetNameservers(ctx, ref, []string{"ns1.example.test"}); status.Code(err) != codes.Unavailable || order != (DomainOpResult{}) {
		t.Fatalf("unconfirmed delegation returned %+v, err %v", order, err)
	}
	if state, err := client.Status(ctx, ref, "order-15"); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(state, DomainStatus{}) {
		t.Fatalf("unconfirmed order status returned %+v, err %v", state, err)
	}
}

type priceSheetRegistrar struct {
	Registrar
	info   RegistrarInfo
	prices []TLDPrice
	tenant string
	config map[string]string
	err    error
}

func (r *priceSheetRegistrar) Describe(context.Context) (RegistrarInfo, error) { return r.info, nil }

func (r *priceSheetRegistrar) ListTLDPrices(_ context.Context, tenant string, config map[string]string) ([]TLDPrice, error) {
	r.tenant, r.config = tenant, config
	return r.prices, r.err
}

func TestRegistrarCatalogAndCostSheetRoundTrip(t *testing.T) {
	registry := &priceSheetRegistrar{
		info: RegistrarInfo{
			Name: "wholesale", DisplayName: "Wholesale Registry", Version: "2.3", Maturity: MaturityStable,
			TLDs: []string{"co.uk", "net"}, MaxRegistrationYears: 5,
			SupportsTransfers: true, SupportsWhoisPrivacy: true, SupportsTLDPrices: true,
			ConfigFields: []ConfigField{{Key: "account", Label: "Registry account", Type: "select",
				Options: []ConfigOption{{Value: "reseller", Label: "Reseller account"}}}},
		},
		prices: []TLDPrice{
			{TLD: "co.uk", Currency: "GBP", RegisterCents: 649, RenewCents: 875}, // transfer cost undisclosed
			{TLD: "net", Currency: "EUR", RegisterCents: 1100, RenewCents: 1200, TransferCents: 1095},
		},
	}
	ctx := t.Context()
	client := dialRegistrar(t, registry)
	info, err := client.Describe(ctx)
	if err != nil || !reflect.DeepEqual(info, registry.info) {
		t.Fatalf("registrar catalog = %+v, err=%v", info, err)
	}
	config := map[string]string{"account": "reseller", "price_tier": "standard"}
	pricer := client.(TLDPricer)
	prices, err := pricer.ListTLDPrices(ctx, "company-3", config)
	if err != nil || !slices.Equal(prices, registry.prices) || registry.tenant != "company-3" || !maps.Equal(registry.config, config) {
		t.Fatalf("price sheet for %q, config %v = %+v, err=%v", registry.tenant, registry.config, prices, err)
	}
	registry.err = status.Error(codes.Unavailable, "price sheet interrupted")
	if prices, err := pricer.ListTLDPrices(ctx, "company-3", config); status.Code(err) != codes.Unavailable || len(prices) != 0 {
		t.Fatalf("interrupted sheet returned %+v, err=%v", prices, err)
	}
	withoutPricing := dialRegistrar(t, &zoneRegistrar{})
	if info, err := withoutPricing.Describe(ctx); err != nil || info.SupportsTLDPrices {
		t.Fatalf("registrar without a cost sheet advertised pricing=%t, err=%v", info.SupportsTLDPrices, err)
	}
	if _, err := withoutPricing.(TLDPricer).ListTLDPrices(ctx, "company-3", config); status.Code(err) != codes.Unimplemented {
		t.Fatalf("registrar without pricing returned %v, want Unimplemented", err)
	}
}

type managedRegistry struct {
	registryOrders
	ref        DomainRef
	resultCode TransferCodeResult
	private    bool
	failure    error
}

func (r *managedRegistry) Describe(context.Context) (RegistrarInfo, error) {
	return RegistrarInfo{Name: "managed", SupportsPrivacyChoice: true, ManagesWhoisPrivacy: true, SupportsTransferCode: true}, nil
}
func (r *managedRegistry) RequestTransferCode(_ context.Context, ref DomainRef) (TransferCodeResult, error) {
	r.ref = ref
	return r.resultCode, r.failure
}
func (r *managedRegistry) WhoisPrivacy(_ context.Context, ref DomainRef) (bool, error) {
	r.ref = ref
	return r.private, r.failure
}
func (r *managedRegistry) SetWhoisPrivacy(_ context.Context, ref DomainRef, enabled bool) error {
	r.ref = ref
	if r.failure != nil {
		return r.failure
	}
	r.private = enabled
	return nil
}

func TestRegistrarManagementPropagatesProviderFailure(t *testing.T) {
	impl := &managedRegistry{private: true, resultCode: TransferCodeResult{Code: "unconfirmed"}, failure: status.Error(codes.Unavailable, "registry offline")}
	client := dialRegistrar(t, impl)
	ref := DomainRef{Domain: "site.example"}
	ctx := t.Context()
	if answer, err := client.(TransferCodeProvider).RequestTransferCode(ctx, ref); status.Code(err) != codes.Unavailable || answer != (TransferCodeResult{}) {
		t.Fatalf("transfer code on failure = %+v, %v", answer, err)
	}
	privacy := client.(WhoisPrivacyManager)
	if enabled, err := privacy.WhoisPrivacy(ctx, ref); status.Code(err) != codes.Unavailable || enabled {
		t.Fatalf("privacy on failure = %t, %v", enabled, err)
	}
	if err := privacy.SetWhoisPrivacy(ctx, ref, false); status.Code(err) != codes.Unavailable || !impl.private {
		t.Fatalf("privacy after failed update = %t, %v", impl.private, err)
	}
}

type conflictingPrivacyReply struct{ proto.RegistrarClient }

func (conflictingPrivacyReply) SetWhoisPrivacy(_ context.Context, req *proto.SetWhoisPrivacyRequest, _ ...grpc.CallOption) (*proto.WhoisPrivacyResponse, error) {
	return &proto.WhoisPrivacyResponse{Enabled: !req.Enabled}, nil
}

func TestRegistrarRejectsConflictingPrivacyConfirmation(t *testing.T) {
	client := registrarGRPCClient{client: conflictingPrivacyReply{}}
	for _, requested := range []bool{true, false} {
		if err := client.SetWhoisPrivacy(t.Context(), DomainRef{Domain: "site.example"}, requested); status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("opposite confirmation for privacy=%t: %v", requested, err)
		}
	}
}

func TestRegistrarManagementOptionalContract(t *testing.T) {
	impl := &managedRegistry{}
	client := dialRegistrar(t, impl)
	ctx := t.Context()
	ref := DomainRef{TenantID: "t", ServiceID: "s", Domain: "site.example", Config: map[string]string{"contact": "holder"}}
	caps, err := client.Describe(ctx)
	if err != nil || !caps.ManagesWhoisPrivacy || !caps.SupportsTransferCode || !caps.SupportsPrivacyChoice {
		t.Fatalf("flags: %+v %v", caps, err)
	}
	privacy := client.(WhoisPrivacyManager)
	codesProvider := client.(TransferCodeProvider)
	for _, state := range []bool{true, false} {
		if err := privacy.SetWhoisPrivacy(ctx, ref, state); err != nil {
			t.Fatal(err)
		}
		if got, err := privacy.WhoisPrivacy(ctx, ref); err != nil || got != state || !reflect.DeepEqual(impl.ref, ref) {
			t.Fatalf("privacy %v %v %+v", got, err, impl.ref)
		}
		if _, err := client.Register(ctx, RegisterInput{DomainRef: ref, WhoisPrivacy: &state}); err != nil || impl.registered.WhoisPrivacy == nil || *impl.registered.WhoisPrivacy != state {
			t.Fatalf("registration privacy: %+v %v", impl.registered, err)
		}
		if _, err := client.Transfer(ctx, TransferInput{DomainRef: ref, WhoisPrivacy: &state}); err != nil || impl.transferred.WhoisPrivacy == nil || *impl.transferred.WhoisPrivacy != state {
			t.Fatalf("transfer privacy: %+v %v", impl.transferred, err)
		}
	}
	for _, answer := range []TransferCodeResult{{Code: "direct"}, {SentToContact: true}, {Code: "ambiguous", SentToContact: true}, {}} {
		impl.resultCode = answer
		got, err := codesProvider.RequestTransferCode(ctx, ref)
		if (answer.Code != "") == answer.SentToContact {
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatal("invalid delivery appeared successful", err)
			}
		} else if err != nil || got != answer || !reflect.DeepEqual(impl.ref, ref) {
			t.Fatalf("code response %+v %v", got, err)
		}
	}
	legacy := dialRegistrar(t, &registryOrders{})
	caps, err = legacy.Describe(ctx)
	if err != nil || caps.ManagesWhoisPrivacy || caps.SupportsTransferCode || caps.SupportsPrivacyChoice {
		t.Fatalf("legacy registrar flags: %+v %v", caps, err)
	}
	if _, err := legacy.(TransferCodeProvider).RequestTransferCode(ctx, ref); status.Code(err) != codes.Unimplemented {
		t.Fatal(err)
	}
	if _, err := legacy.(WhoisPrivacyManager).WhoisPrivacy(ctx, ref); status.Code(err) != codes.Unimplemented {
		t.Fatal(err)
	}
	if err := legacy.(WhoisPrivacyManager).SetWhoisPrivacy(ctx, ref, true); status.Code(err) != codes.Unimplemented {
		t.Fatal(err)
	}
}
