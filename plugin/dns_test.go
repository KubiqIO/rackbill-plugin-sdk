package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type reverseDNSProvider struct {
	info     DNSProviderInfo
	upserted RecordInput
	deleted  RecordInput
	reply    DNSResult
	err      error
}

func (p *reverseDNSProvider) Describe(context.Context) (DNSProviderInfo, error) { return p.info, p.err }

func (p *reverseDNSProvider) UpsertRecord(_ context.Context, in RecordInput) (DNSResult, error) {
	p.upserted = in
	return p.reply, p.err
}

func (p *reverseDNSProvider) DeleteRecord(_ context.Context, in RecordInput) (DNSResult, error) {
	p.deleted = in
	return p.reply, p.err
}

func TestDNSReverseRecordRoundTrip(t *testing.T) {
	provider := &reverseDNSProvider{info: DNSProviderInfo{
		Name: "reverse", DisplayName: "Reverse DNS", Version: "1.2", Maturity: MaturityStable, SupportsPTR: true,
		ConfigFields: []ConfigField{{Key: "server", Label: "Authoritative server", Type: "select",
			Options: []ConfigOption{{Value: "east", Label: "East"}}}},
	}}
	client := pluginTestClient[DNSProvider](t, &DNSPlugin{Impl: provider}, &DNSPlugin{})
	ctx := t.Context()
	if info, err := client.Describe(ctx); err != nil || !reflect.DeepEqual(info, provider.info) {
		t.Fatalf("reverse DNS provider = %+v, err=%v", info, err)
	}
	record := RecordInput{
		TenantID: "company-16", Zone: "2.0.192.in-addr.arpa", Name: "34.2.0.192.in-addr.arpa",
		Type: RecordPTR, Value: "mail.example.test", TTLSeconds: 7200, Config: map[string]string{"server": "east"},
	}
	provider.reply = DNSResult{Status: DNSFailed, FailureReason: "zone is read-only"}
	if result, err := client.UpsertRecord(ctx, record); err != nil || result != provider.reply {
		t.Fatalf("declined PTR write returned %+v, err=%v", result, err)
	}
	provider.reply = DNSResult{Status: DNSSucceeded}
	provider.err = status.Error(codes.DeadlineExceeded, "authoritative server did not acknowledge the write")
	if result, err := client.UpsertRecord(ctx, record); status.Code(err) != codes.DeadlineExceeded || result != (DNSResult{}) {
		t.Fatalf("unconfirmed PTR write returned %+v, err=%v", result, err)
	}
	provider.err = nil
	applied, err := client.UpsertRecord(ctx, record)
	if err != nil || applied != provider.reply || !reflect.DeepEqual(provider.upserted, record) {
		t.Fatalf("upsert received %+v, returned %+v, err=%v", provider.upserted, applied, err)
	}

	// Releasing the address deletes the record set by identity, even if its value changed.
	provider.reply = DNSResult{Status: DNSFailed, FailureReason: "zone is read-only"}
	refused, err := client.DeleteRecord(ctx, record)
	if err != nil || refused != provider.reply {
		t.Fatalf("provider refusal = %+v, err=%v", refused, err)
	}
	identity := record
	identity.Value, identity.TTLSeconds = "", 0
	if !reflect.DeepEqual(provider.deleted, identity) {
		t.Fatalf("delete received %+v, want %+v", provider.deleted, identity)
	}
	provider.err = status.Error(codes.Unavailable, "authoritative server offline")
	if info, err := client.Describe(ctx); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(info, DNSProviderInfo{}) {
		t.Fatalf("unavailable DNS provider advertised %+v, err=%v", info, err)
	}
	if result, err := client.DeleteRecord(ctx, record); status.Code(err) != codes.Unavailable || result != (DNSResult{}) {
		t.Fatalf("DNS outage returned %+v, err=%v", result, err)
	}
	provider.err = nil
	provider.reply = DNSResult{Status: DNSSucceeded}
	if result, err := client.DeleteRecord(ctx, identity); err != nil || result != provider.reply {
		t.Fatalf("retried PTR deletion = %+v, err=%v", result, err)
	}
}
