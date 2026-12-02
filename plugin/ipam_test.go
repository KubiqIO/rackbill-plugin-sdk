package plugin

import (
	"context"
	"maps"
	"reflect"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"rackbill.com/sdk/plugin/proto"
)

func dialIPAM(t *testing.T, provider IPAMProvider) IPAMProvider {
	t.Helper()
	return pluginTestClient[IPAMProvider](t, &IPAMPlugin{Impl: provider}, &IPAMPlugin{})
}

func TestIPAMCachedPrefixInventoryPreservesPositions(t *testing.T) {
	// A client interceptor can serve a Go reply directly from a local cache.
	cached := func(_ context.Context, method string, _, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
		if method != proto.IPAMProvider_ListIPAMPrefixes_FullMethodName {
			return status.Errorf(codes.Unimplemented, "no cached response for %s", method)
		}
		reply.(*proto.ListIPAMPrefixesResponse).Prefixes = []*proto.IPAMPrefix{
			{Ref: "subnet", Cidr: "192.0.2.0/24", Importable: true},
			nil,
			{Ref: "aggregate", Cidr: "2001:db8::/32", Status: IPAMPrefixContainer},
		}
		return nil
	}
	conn, err := grpc.NewClient("passthrough:///ipam-cache", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithUnaryInterceptor(cached))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	raw, err := (&IPAMPlugin{}).GRPCClient(t.Context(), nil, conn)
	if err != nil {
		t.Fatal(err)
	}
	prefixes, err := raw.(IPAMProvider).ListPrefixes(t.Context(), "company-a", nil)
	want := []IPAMPrefix{
		{Ref: "subnet", CIDR: "192.0.2.0/24", Importable: true},
		{},
		{Ref: "aggregate", CIDR: "2001:db8::/32", Status: IPAMPrefixContainer},
	}
	if err != nil || !reflect.DeepEqual(prefixes, want) {
		t.Fatalf("cached prefixes = %+v, want %+v, err %v", prefixes, want, err)
	}
}

type ipamDirectory struct {
	IPAMProvider
	info      IPAMProviderInfo
	prefixes  []IPAMPrefix
	addresses []IPAMAddress
	tenant    string
	config    map[string]string
	query     IPAMPrefixQuery
	err       error
}

func (d *ipamDirectory) Describe(context.Context) (IPAMProviderInfo, error) { return d.info, d.err }

func (d *ipamDirectory) ListPrefixes(_ context.Context, tenant string, config map[string]string) ([]IPAMPrefix, error) {
	d.tenant, d.config = tenant, config
	return d.prefixes, d.err
}

func (d *ipamDirectory) ListAddresses(_ context.Context, query IPAMPrefixQuery) ([]IPAMAddress, error) {
	d.query = query
	return d.addresses, d.err
}

func TestIPAMPrefixDiscoveryAndRecordedAddresses(t *testing.T) {
	directory := &ipamDirectory{
		info: IPAMProviderInfo{
			Name: "address-plan", DisplayName: "Address plan", Version: "2.1", Maturity: MaturityStable,
			ConfigFields: []ConfigField{{Key: "filter", Label: "Prefix filter", Type: "text", Scope: ScopeTenant}},
		},
		prefixes: []IPAMPrefix{
			{Ref: "aggregate-8", CIDR: "2001:db8:42::/48", Description: "Metro aggregate", Status: IPAMPrefixContainer},
			{Ref: "subnet-93", CIDR: "2001:db8:42:15::/64", Description: "Hosted services", Status: IPAMPrefixActive,
				Gateway: "2001:db8:42:15::1", VRF: "metro-east", Tags: []string{"hosting", "east"}, Importable: true},
		},
		addresses: []IPAMAddress{
			{Ref: "interface-49", Address: "2001:db8:42:15::1", Status: IPAMAddressActive, Hostname: "gw.example.test",
				Holder: "east-router / uplink", Tags: []string{"network"}},
			{Ref: "reservation-72", Address: "2001:db8:42:15::f00", Status: IPAMAddressReserved, RackBill: true,
				Description: "RackBill: reserved for migration", Tags: []string{"rackbill", "migration"}},
		},
	}
	client := dialIPAM(t, directory)
	ctx := t.Context()
	if info, err := client.Describe(ctx); err != nil || !reflect.DeepEqual(info, directory.info) {
		t.Fatalf("provider discovery = %+v, err=%v", info, err)
	}
	config := map[string]string{"filter": "tag=hosting&site=metro-east", "section": "customer networks"}
	prefixes, err := client.ListPrefixes(ctx, "company-14", config)
	if err != nil || !reflect.DeepEqual(prefixes, directory.prefixes) {
		t.Fatalf("prefix catalog = %+v, err=%v", prefixes, err)
	}
	if directory.tenant != "company-14" || !maps.Equal(directory.config, config) {
		t.Fatalf("prefix discovery received tenant %q, settings %v", directory.tenant, directory.config)
	}

	selected := prefixes[1]
	query := IPAMPrefixQuery{TenantID: "company-14", Config: config, PrefixRef: selected.Ref, CIDR: selected.CIDR}
	records, err := client.ListAddresses(ctx, query)
	if err != nil || !reflect.DeepEqual(records, directory.addresses) || !reflect.DeepEqual(directory.query, query) {
		t.Fatalf("inventory for %+v returned %+v, err=%v", directory.query, records, err)
	}
	directory.err = status.Error(codes.Unavailable, "inventory page unavailable")
	if info, err := client.Describe(ctx); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(info, IPAMProviderInfo{}) {
		t.Fatalf("unavailable IPAM provider advertised %+v, err=%v", info, err)
	}
	// An interrupted listing must not appear to free addresses missing from a partial page.
	if prefixes, err := client.ListPrefixes(ctx, "company-14", config); status.Code(err) != codes.Unavailable || len(prefixes) != 0 {
		t.Fatalf("interrupted prefix catalog returned %+v, err=%v", prefixes, err)
	}
	if records, err := client.ListAddresses(ctx, query); status.Code(err) != codes.Unavailable || len(records) != 0 {
		t.Fatalf("interrupted inventory returned %+v, err=%v", records, err)
	}
	directory.err, directory.addresses = nil, nil
	if records, err := client.ListAddresses(ctx, query); err != nil || len(records) != 0 {
		t.Fatalf("empty inventory returned %+v, err=%v", records, err)
	}
}

type ipamAddressWriter struct {
	IPAMProvider
	allocations []IPAMAllocation
	updated     IPAMUpdate
	releases    []IPAMRelease
	record      IPAMAddressResult
	release     IPAMReleaseResult
	err         error
}

func (p *ipamAddressWriter) AllocateAddress(_ context.Context, in IPAMAllocation) (IPAMAddressResult, error) {
	p.allocations = append(p.allocations, in)
	return p.record, p.err
}

func (p *ipamAddressWriter) UpdateAddress(_ context.Context, in IPAMUpdate) (IPAMAddressResult, error) {
	p.updated = in
	return p.record, p.err
}

func (p *ipamAddressWriter) ReleaseAddress(_ context.Context, in IPAMRelease) (IPAMReleaseResult, error) {
	p.releases = append(p.releases, in)
	return p.release, p.err
}

func TestIPAMAddressAllocationUpdateAndRelease(t *testing.T) {
	provider := &ipamAddressWriter{}
	client := dialIPAM(t, provider)
	ctx := t.Context()
	allocation := IPAMAllocation{
		TenantID: "company-23", Config: map[string]string{"section": "colo", "site": "west"},
		PrefixRef: "subnet-28", CIDR: "2001:db8:200:1::/64", Address: "2001:db8:200:1::b",
		Status: IPAMAddressReserved, Hostname: "staging.example.test", Description: "RackBill: spare for migration",
	}
	provider.record = IPAMAddressResult{Status: IPAMSucceeded, Address: IPAMAddress{
		Ref: "ip-729", Address: allocation.Address, Status: allocation.Status, Hostname: allocation.Hostname,
		Description: allocation.Description, Holder: "RackBill", RackBill: true, Tags: []string{"colo", "rackbill"},
	}}
	// The caller can repeat a claim after losing the acknowledgement and recover the existing object's ref.
	provider.err = status.Error(codes.Unavailable, "allocation acknowledgement lost")
	if result, err := client.AllocateAddress(ctx, allocation); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(result, IPAMAddressResult{}) {
		t.Fatalf("interrupted allocation returned %+v, err=%v", result, err)
	}
	provider.err = nil
	confirmed, err := client.AllocateAddress(ctx, allocation)
	if err != nil || !reflect.DeepEqual(confirmed, provider.record) {
		t.Fatalf("retried allocation = %+v, err=%v", confirmed, err)
	}
	if !reflect.DeepEqual(provider.allocations, []IPAMAllocation{allocation, allocation}) {
		t.Fatalf("provider received allocation requests %+v", provider.allocations)
	}

	update := IPAMUpdate{
		TenantID: allocation.TenantID, Config: allocation.Config, Ref: confirmed.Address.Ref, Address: confirmed.Address.Address,
		Status: IPAMAddressActive, Hostname: "mail.example.test", Description: "RackBill: mail service",
	}
	provider.record.Address.Status = update.Status
	provider.record.Address.Hostname = update.Hostname
	provider.record.Address.Description = update.Description
	provider.err = status.Error(codes.DeadlineExceeded, "address update acknowledgement timed out")
	if result, err := client.UpdateAddress(ctx, update); status.Code(err) != codes.DeadlineExceeded || !reflect.DeepEqual(result, IPAMAddressResult{}) {
		t.Fatalf("unconfirmed address update returned %+v, err=%v", result, err)
	}
	provider.err = nil
	updated, err := client.UpdateAddress(ctx, update)
	if err != nil || !reflect.DeepEqual(updated, provider.record) || !reflect.DeepEqual(provider.updated, update) {
		t.Fatalf("update received %+v, returned %+v, err=%v", provider.updated, updated, err)
	}
	release := IPAMRelease{
		TenantID: allocation.TenantID, Config: allocation.Config, PrefixRef: allocation.PrefixRef,
		Ref: updated.Address.Ref, Address: updated.Address.Address,
	}
	provider.release = IPAMReleaseResult{Status: IPAMSucceeded}
	for range 2 {
		if result, err := client.ReleaseAddress(ctx, release); err != nil || result != provider.release {
			t.Fatalf("release returned %+v, err=%v", result, err)
		}
	}
	if !reflect.DeepEqual(provider.releases, []IPAMRelease{release, release}) {
		t.Fatalf("provider received release requests %+v", provider.releases)
	}
}

func TestIPAMAddressConflictAndReadOnlyRefusal(t *testing.T) {
	provider := &ipamAddressWriter{}
	client := dialIPAM(t, provider)
	ctx := t.Context()
	allocation := IPAMAllocation{
		TenantID: "company-9", Config: map[string]string{"section": "edge"}, PrefixRef: "subnet-4",
		CIDR: "192.0.2.0/24", Address: "192.0.2.5", Status: IPAMAddressActive, Description: "RackBill: web service",
	}
	// The provider can identify the conflicting record, but only a confirmed allocation supplies an address ref.
	holder := "edge-router / port 2"
	provider.record = IPAMAddressResult{Status: IPAMConflict, Holder: holder, Address: IPAMAddress{Ref: "router-87", Address: allocation.Address}}
	result, err := client.AllocateAddress(ctx, allocation)
	wantConflict := IPAMAddressResult{Status: IPAMConflict, Holder: holder}
	if err != nil || !reflect.DeepEqual(result, wantConflict) {
		t.Fatalf("allocation conflict = %+v, err=%v", result, err)
	}
	const maintenance = "prefix is read-only during maintenance"
	update := IPAMUpdate{TenantID: allocation.TenantID, Config: allocation.Config, Ref: "ip-68", Address: "192.0.2.12", Status: IPAMAddressReserved}
	provider.record = IPAMAddressResult{Status: IPAMFailed, FailureReason: maintenance}
	if refused, err := client.UpdateAddress(ctx, update); err != nil || !reflect.DeepEqual(refused, provider.record) {
		t.Fatalf("read-only update = %+v, err=%v", refused, err)
	}
	provider.release = IPAMReleaseResult{Status: IPAMFailed, FailureReason: maintenance}
	release := IPAMRelease{TenantID: update.TenantID, Config: update.Config, PrefixRef: allocation.PrefixRef, Ref: update.Ref, Address: update.Address}
	if refused, err := client.ReleaseAddress(ctx, release); err != nil || refused != provider.release {
		t.Fatalf("read-only release = %+v, err=%v", refused, err)
	}
	provider.err = status.Error(codes.Unavailable, "inventory offline")
	if result, err := client.ReleaseAddress(ctx, release); status.Code(err) != codes.Unavailable || result != (IPAMReleaseResult{}) {
		t.Fatalf("interrupted release returned %+v, err=%v", result, err)
	}
}
