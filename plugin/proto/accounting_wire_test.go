package proto_test

import (
	"testing"

	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"

	rpc "rackbill.com/sdk/plugin/proto"
)

func TestAccountingExchangeWithSourceOnlyHost(t *testing.T) {
	// The host knows only the published schema. The accounting plugin uses
	// the generated Go types and reuses a request from its previous export.
	files := compilePublishedProtos(t)
	file := files.FindFileByPath("plugin/proto/accounting.proto")
	if file == nil || file.Services().ByName("Accounting") == nil {
		t.Fatal("published schema is missing the Accounting service")
	}
	method := file.Services().ByName("Accounting").Methods().ByName("SyncInvoice")
	if method == nil {
		t.Fatal("published Accounting service is missing SyncInvoice")
	}
	request := dynamicpb.NewMessage(method.Input())
	err := prototext.Unmarshal([]byte(`
		tenant_id: "company-b" invoice_id: "inv-8" currency: "KWD"
		subtotal_cents: 5000000000 tax_cents: 486250000 total_cents: 5486250000
		issued_at_unix: 2200000017
		lines: { quantity: 2 unit_cents: 2500000125 amount_cents: 5000000250 config: { key: "account" value: "hosting" } }
		lines: { quantity: 1 unit_cents: -250 amount_cents: -250 }
		taxes: { name: "VAT" rate_units: 9725000 amount_cents: 486250000 }
	`), request)
	if err != nil {
		t.Fatal(err)
	}
	invoice := &rpc.SyncInvoiceRequest{
		TenantId: "company-a", ExternalRef: "books-a/previous", Config: map[string]string{"account": "old"},
		Lines: []*rpc.AccountingInvoiceLine{{Description: "previous item"}},
	}
	transferMessage(t, request, invoice)
	want := &rpc.SyncInvoiceRequest{
		TenantId: "company-b", InvoiceId: "inv-8", Currency: "KWD",
		SubtotalCents: 5_000_000_000, TaxCents: 486_250_000, TotalCents: 5_486_250_000, IssuedAtUnix: 2_200_000_017,
		Lines: []*rpc.AccountingInvoiceLine{
			{Quantity: 2, UnitCents: 2_500_000_125, AmountCents: 5_000_000_250, Config: map[string]string{"account": "hosting"}},
			{Quantity: 1, UnitCents: -250, AmountCents: -250},
		},
		Taxes: []*rpc.AccountingInvoiceTax{{Name: "VAT", RateUnits: 9_725_000, AmountCents: 486_250_000}},
	}
	if !proto.Equal(invoice, want) {
		t.Fatalf("Go plugin decoded invoice %v, want %v", invoice, want)
	}

	receipt := dynamicpb.NewMessage(method.Output())
	transferMessage(t, &rpc.AccountingSyncResponse{
		Status: "synced", ExternalRef: "books-b/inv-8", ConfigUpdates: map[string]string{"company_ref": "books-b"},
	}, receipt)
	wantReceipt := dynamicpb.NewMessage(method.Output())
	err = prototext.Unmarshal([]byte(`
		status: "synced" external_ref: "books-b/inv-8"
		config_updates: { key: "company_ref" value: "books-b" }
	`), wantReceipt)
	if err != nil || !proto.Equal(receipt, wantReceipt) {
		t.Fatalf("source-only host decoded receipt %v, want %v, err %v", receipt, wantReceipt, err)
	}
}
