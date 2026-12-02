package plugin

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"rackbill.com/sdk/money"
	"rackbill.com/sdk/plugin/proto"
)

type taxAccounting struct {
	AccountingProvider
	taxes       []AccountingInvoiceTax
	invoices    int
	describeErr error
}

func (p *taxAccounting) Describe(context.Context) (AccountingInfo, error) {
	return AccountingInfo{Name: "tax"}, p.describeErr
}
func (p *taxAccounting) SyncInvoice(_ context.Context, in SyncInvoiceInput) (SyncResult, error) {
	p.invoices++
	p.taxes = in.Taxes
	return SyncResult{Status: SyncSynced}, nil
}

func TestAccountingRejectsInvalidOrUnconfirmedInvoiceTax(t *testing.T) {
	impl := &taxAccounting{}
	client := accountingClient(t, impl)
	ctx := t.Context()
	invoice := SyncInvoiceInput{InvoiceID: "invoice-24", Taxes: []AccountingInvoiceTax{{RateBps: 825}, {RateBps: 972.50001}}}
	if got, err := client.SyncInvoice(ctx, invoice); !errors.Is(err, money.ErrTaxRate) || !reflect.DeepEqual(got, SyncResult{}) || impl.invoices != 0 {
		t.Fatalf("invalid fractional tax returned %+v, err %v, exports %d", got, err, impl.invoices)
	}
	invoice.Taxes[1].RateBps = 972.5
	impl.describeErr = status.Error(codes.Unavailable, "accounting capabilities unavailable")
	if got, err := client.SyncInvoice(ctx, invoice); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, SyncResult{}) || impl.invoices != 0 {
		t.Fatalf("unconfirmed fractional tax capability returned %+v, err %v, exports %d", got, err, impl.invoices)
	}
	if info, err := client.Describe(ctx); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(info, AccountingInfo{}) {
		t.Fatalf("interrupted discovery returned %+v, err %v", info, err)
	}

	// Other-language hosts send the wire values directly. A nonzero rate_units is authoritative.
	wire := client.client
	for _, invalid := range []*proto.AccountingInvoiceTax{
		{RateBps: -1},
		{RateBps: 825, RateUnits: money.TaxRateDenominator + 1},
	} {
		_, err := wire.SyncInvoice(ctx, &proto.SyncInvoiceRequest{Taxes: []*proto.AccountingInvoiceTax{invalid}})
		if err == nil || impl.invoices != 0 {
			t.Fatalf("invalid wire tax %v returned %v, exports %d", invalid, err, impl.invoices)
		}
	}
	wireTax := &proto.AccountingInvoiceTax{RateBps: 825, RateUnits: 9_725_000}
	_, err := wire.SyncInvoice(ctx, &proto.SyncInvoiceRequest{Taxes: []*proto.AccountingInvoiceTax{wireTax}})
	if err != nil || impl.invoices != 1 || len(impl.taxes) != 1 || impl.taxes[0].RateBps != 972.5 {
		t.Fatalf("wire rate_units reached provider as %+v, err %v, exports %d", impl.taxes, err, impl.invoices)
	}
}

// A pre-upgrade server neither advertises nor reads the additive rate field.
type oldTaxServer struct{ *accountingGRPCServer }

func (*oldTaxServer) DescribeAccounting(context.Context, *proto.DescribeAccountingRequest) (*proto.DescribeAccountingResponse, error) {
	return &proto.DescribeAccountingResponse{Name: "old"}, nil
}

func TestAccountingFractionalTaxTransport(t *testing.T) {
	for _, old := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "legacy"}[old], func(t *testing.T) {
			impl := &taxAccounting{}
			server := &accountingGRPCServer{impl: impl}
			srv := grpc.NewServer()
			if old {
				proto.RegisterAccountingServer(srv, &oldTaxServer{server})
			} else {
				proto.RegisterAccountingServer(srv, server)
			}
			wire := proto.NewAccountingClient(dialTestServer(t, srv))
			client := &accountingGRPCClient{client: wire}
			for _, rate := range []money.TaxRate{825, 972.5, 997.5, 1234.5678, 0.0001} {
				impl.taxes = nil
				_, err := client.SyncInvoice(t.Context(), SyncInvoiceInput{Taxes: []AccountingInvoiceTax{{RateBps: rate, AmountCents: 973}}})
				if old && rate != 825 {
					if err == nil || !strings.Contains(err.Error(), "upgraded") || impl.taxes != nil {
						t.Fatalf("legacy call sent fractional rate: %+v %v", impl.taxes, err)
					}
					continue
				}
				if err != nil || len(impl.taxes) != 1 || impl.taxes[0].RateBps != rate || impl.taxes[0].AmountCents != 973 {
					t.Fatalf("transport=%+v %v", impl.taxes, err)
				}
			}
			// Old agents only send integer basis points; updated plugins retain them.
			_, err := wire.SyncInvoice(t.Context(), &proto.SyncInvoiceRequest{Taxes: []*proto.AccountingInvoiceTax{{RateBps: 825}}})
			if err != nil || impl.taxes[0].RateBps != 825 {
				t.Fatalf("legacy host: %+v %v", impl.taxes, err)
			}
		})
	}
}

type mappingAccounting struct {
	AccountingProvider
	invoice SyncInvoiceInput
	refund  SyncRefundInput
	result  SyncResult
	err     error
}

func (*mappingAccounting) Describe(context.Context) (AccountingInfo, error) {
	return AccountingInfo{Name: "mapping"}, nil
}
func (p *mappingAccounting) SyncInvoice(_ context.Context, in SyncInvoiceInput) (SyncResult, error) {
	p.invoice = in
	return p.result, p.err
}
func (p *mappingAccounting) SyncRefund(_ context.Context, in SyncRefundInput) (SyncResult, error) {
	p.refund = in
	return p.result, p.err
}

type listingAccounting struct{ mappingAccounting }

func (p *listingAccounting) ListAccountingOptions(_ context.Context, tenantID, key string, config map[string]string) (AccountingOptions, error) {
	if key == "broken" {
		return AccountingOptions{FailureReason: "listing refused", ConfigUpdates: map[string]string{"refresh_token": "rotated"}}, nil
	}
	return AccountingOptions{
		Options:       []ConfigOption{{Value: "57", Label: key + " " + tenantID + " " + config["realm_id"], Description: "Income"}},
		ConfigUpdates: map[string]string{"refresh_token": "rotated"},
	}, p.err
}

// A plugin built against the plain lister still answers, without rotations.
type plainListingAccounting struct{ mappingAccounting }

func (p *plainListingAccounting) ListConfigOptions(context.Context, string, string, map[string]string) ([]ConfigOption, error) {
	return []ConfigOption{{Value: "1", Label: "One"}}, p.err
}

func accountingClient(t *testing.T, impl AccountingProvider) *accountingGRPCClient {
	t.Helper()
	return pluginTestClient[*accountingGRPCClient](t, &AccountingPlugin{Impl: impl}, &AccountingPlugin{})
}

// Contract 15: line mappings and refund allocations cross the wire intact,
// and option enumeration is optional.
func TestAccountingProductMappingTransport(t *testing.T) {
	impl := &listingAccounting{}
	client := accountingClient(t, impl)
	mapping := map[string]string{"revenue_account": "57"}
	company := map[string]string{"realm_id": "r9", "refresh_token": "current"}
	invoice := SyncInvoiceInput{
		TenantID: "tenant-5", InvoiceID: "invoice-16", Number: "INV-2027-81", Status: "paid", Currency: "CAD",
		SubtotalCents: 1500, TaxCents: 150, TotalCents: 1650, IssuedAtUnix: 2_220_000_000, DueAtUnix: 2_220_604_800,
		CustomerRef: "contact-4", ExternalRef: "previous-invoice", Config: company,
		Lines: []AccountingInvoiceLine{
			{Description: "VM hours", Kind: "usage", Quantity: 4, UnitCents: 250, AmountCents: 1000, Config: mapping},
			{Description: "Storage", Kind: "service", Quantity: 1, UnitCents: 500, AmountCents: 500},
		},
		Taxes: []AccountingInvoiceTax{{Name: "Sales tax", RateBps: 1000, AmountCents: 150}},
	}
	impl.result = SyncResult{Status: SyncSynced, ExternalRef: "adopted-invoice"}
	if got, err := client.SyncInvoice(t.Context(), invoice); err != nil || !reflect.DeepEqual(got, impl.result) || !reflect.DeepEqual(impl.invoice, invoice) {
		t.Fatalf("SyncInvoice received %+v, returned %+v, err %v", impl.invoice, got, err)
	}
	refund := SyncRefundInput{
		TenantID: invoice.TenantID, RefundID: "refund-22", PaymentRef: "receipt-9", CustomerRef: invoice.CustomerRef,
		AmountCents: 1650, Currency: invoice.Currency, RefundedAtUnix: 2_220_604_820, ExternalRef: "previous-credit", Config: company,
		Lines: []AccountingRefundLine{{AmountCents: 1100, Config: mapping}, {AmountCents: 550}},
	}
	impl.result = SyncResult{Status: SyncSynced, ExternalRef: "adopted-credit", ConfigUpdates: map[string]string{"refresh_token": "rotated"}}
	if got, err := client.SyncRefund(t.Context(), refund); err != nil || !reflect.DeepEqual(got, impl.result) || !reflect.DeepEqual(impl.refund, refund) {
		t.Fatalf("SyncRefund received %+v, returned %+v, err %v", impl.refund, got, err)
	}
	res, err := client.ListAccountingOptions(t.Context(), "t1", "revenue_account", map[string]string{"realm_id": "r9"})
	if err != nil || len(res.Options) != 1 || res.Options[0].Value != "57" || res.Options[0].Label != "revenue_account t1 r9" || res.Options[0].Description != "Income" || res.ConfigUpdates["refresh_token"] != "rotated" {
		t.Fatalf("options = %+v %v", res, err)
	}
	if res, err := client.ListAccountingOptions(t.Context(), "t1", "broken", nil); err != nil || res.FailureReason != "listing refused" || res.ConfigUpdates["refresh_token"] != "rotated" || len(res.Options) != 0 {
		t.Fatalf("declared failure = %+v %v", res, err)
	}
	if res, err := accountingClient(t, &plainListingAccounting{}).ListAccountingOptions(t.Context(), "t1", "k", nil); err != nil || len(res.Options) != 1 || len(res.ConfigUpdates) != 0 {
		t.Fatalf("plain lister = %+v %v", res, err)
	}
	if _, err := accountingClient(t, &mappingAccounting{}).ListAccountingOptions(t.Context(), "t1", "revenue_account", nil); status.Code(err) != codes.Unimplemented {
		t.Fatalf("plugin without a lister: %v", err)
	}
}

func TestAccountingInterruptedWritesAndOptionListings(t *testing.T) {
	outage := status.Error(codes.Unavailable, "accounting connection interrupted")
	ledger := &listingAccounting{mappingAccounting{
		result: SyncResult{Status: SyncSynced, ExternalRef: "unconfirmed-receipt", ConfigUpdates: map[string]string{"refresh_token": "partial"}},
		err:    outage,
	}}
	client := accountingClient(t, ledger)
	ctx := t.Context()
	if got, err := client.SyncInvoice(ctx, SyncInvoiceInput{InvoiceID: "invoice-16"}); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, SyncResult{}) {
		t.Fatalf("interrupted invoice export returned %+v, err %v", got, err)
	}
	if got, err := client.SyncRefund(ctx, SyncRefundInput{RefundID: "refund-22"}); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, SyncResult{}) {
		t.Fatalf("interrupted refund export returned %+v, err %v", got, err)
	}
	legacy := accountingClient(t, &plainListingAccounting{mappingAccounting{err: outage}})
	for _, lister := range []AccountingOptionLister{client, legacy} {
		if got, err := lister.ListAccountingOptions(ctx, "tenant-5", "revenue_account", nil); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, AccountingOptions{}) {
			t.Fatalf("interrupted mapping lookup returned %+v, err %v", got, err)
		}
	}
}

func TestAccountingInfoSplitsProductFields(t *testing.T) {
	info := AccountingInfo{ConfigFields: []ConfigField{{Key: "realm_id"}, {Key: "revenue_account", Scope: ScopeProduct}, {Key: "env", Scope: ScopeTenant}}}
	if p := info.ProductFields(); len(p) != 1 || p[0].Key != "revenue_account" {
		t.Fatalf("product fields = %+v", p)
	}
	if c := info.ConnectionFields(); len(c) != 2 || c[0].Key != "realm_id" || c[1].Key != "env" {
		t.Fatalf("connection fields = %+v", c)
	}
}
