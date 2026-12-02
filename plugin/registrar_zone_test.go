package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// zoneRegistrar implements the contract 12 zone calls and records what arrived.
type zoneRegistrar struct {
	Registrar
	ref DomainRef
	put []ZoneRecord
	err error
}

func (z *zoneRegistrar) Describe(context.Context) (RegistrarInfo, error) {
	return RegistrarInfo{Name: "t", SupportsDNSHosting: true, MaxRegistrationYears: 10}, z.err
}
func (z *zoneRegistrar) ListZoneRecords(_ context.Context, ref DomainRef) ([]ZoneRecord, bool, error) {
	z.ref = ref
	if ref.Domain != "shop.example" {
		return nil, false, z.err
	}
	return []ZoneRecord{{Name: "", Type: RecordMX, Value: "mail.shop.example", TTLSeconds: 3600, Priority: 10}}, true, z.err
}
func (z *zoneRegistrar) PutZone(_ context.Context, ref DomainRef, records []ZoneRecord) (ZoneOpResult, error) {
	z.ref, z.put = ref, records
	return ZoneOpResult{Status: DomainOpSucceeded, Nameservers: []string{"ns1.example", "ns2.example"}}, z.err
}
func (z *zoneRegistrar) DeleteZone(_ context.Context, ref DomainRef) (ZoneOpResult, error) {
	z.ref = ref
	return ZoneOpResult{Status: DomainOpFailed, FailureReason: "zone locked"}, z.err
}

func dialRegistrar(t *testing.T, impl Registrar) Registrar {
	t.Helper()
	return pluginTestClient[Registrar](t, &RegistrarPlugin{Impl: impl}, &RegistrarPlugin{})
}

func TestZoneHostingRoundTrip(t *testing.T) {
	impl := &zoneRegistrar{}
	c := dialRegistrar(t, impl)
	z := c.(ZoneHoster)
	ctx := t.Context()

	if info, err := c.Describe(ctx); err != nil || !info.SupportsDNSHosting || info.MaxRegistrationYears != 10 {
		t.Fatalf("describe lost supports_dns_hosting: %+v %v", info, err)
	}
	ref := DomainRef{TenantID: "tenant-8", ServiceID: "domain-42", Domain: "shop.example", Config: map[string]string{"reseller": "west"}}
	recs, found, err := z.ListZoneRecords(ctx, ref)
	want := []ZoneRecord{{Name: "", Type: RecordMX, Value: "mail.shop.example", TTLSeconds: 3600, Priority: 10}}
	if err != nil || !found || !reflect.DeepEqual(recs, want) || !reflect.DeepEqual(impl.ref, ref) {
		t.Fatalf("list for %+v = %+v %v %v", impl.ref, recs, found, err)
	}
	if _, found, _ := z.ListZoneRecords(ctx, DomainRef{Domain: "none.example"}); found {
		t.Fatal("absent zone reported found")
	}
	put := []ZoneRecord{{Name: "www", Type: RecordA, Value: "192.0.2.1", TTLSeconds: 300}, {Name: "_sip._tcp", Type: RecordSRV, Value: "5 5060 sip.example", Priority: 10}}
	res, err := z.PutZone(ctx, ref, put)
	if err != nil || res.Status != DomainOpSucceeded || len(res.Nameservers) != 2 || !reflect.DeepEqual(impl.put, put) || !reflect.DeepEqual(impl.ref, ref) {
		t.Fatalf("put for %+v = %+v %v, arrived %+v", impl.ref, res, err, impl.put)
	}
	if res, err := z.DeleteZone(ctx, ref); err != nil || res.Status != DomainOpFailed || res.FailureReason != "zone locked" || !reflect.DeepEqual(impl.ref, ref) {
		t.Fatalf("delete for %+v = %+v %v", impl.ref, res, err)
	}
}

func TestRegistrarZoneUnavailableAndUnsupported(t *testing.T) {
	for _, tc := range []struct {
		name string
		impl Registrar
		code codes.Code
	}{
		{"without zone hosting", struct{ Registrar }{}, codes.Unimplemented},
		{"zone service interrupted", &zoneRegistrar{err: status.Error(codes.Unavailable, "zone service unavailable")}, codes.Unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			zone := dialRegistrar(t, tc.impl).(ZoneHoster)
			ref := DomainRef{TenantID: "tenant-8", ServiceID: "domain-42", Domain: "shop.example"}
			ctx := t.Context()
			if records, found, err := zone.ListZoneRecords(ctx, ref); status.Code(err) != tc.code || records != nil || found {
				t.Fatalf("unconfirmed listing returned %+v, found=%t, err %v", records, found, err)
			}
			if got, err := zone.PutZone(ctx, ref, []ZoneRecord{{Type: RecordA, Value: "192.0.2.8"}}); status.Code(err) != tc.code || !reflect.DeepEqual(got, ZoneOpResult{}) {
				t.Fatalf("unconfirmed replacement returned %+v, err %v", got, err)
			}
			if got, err := zone.DeleteZone(ctx, ref); status.Code(err) != tc.code || !reflect.DeepEqual(got, ZoneOpResult{}) {
				t.Fatalf("unconfirmed removal returned %+v, err %v", got, err)
			}
		})
	}
}
