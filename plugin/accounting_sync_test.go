package plugin

import (
	"context"
	"maps"
	"reflect"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type exportLedger struct {
	AccountingProvider
	info            AccountingInfo
	connection      TestConnectionInput
	connectionReply TestConnectionResult
	customer        SyncCustomerInput
	payment         SyncPaymentInput
	syncReply       SyncResult
	err             error
}

func (p *exportLedger) Describe(context.Context) (AccountingInfo, error) {
	return p.info, p.err
}

func (p *exportLedger) TestConnection(_ context.Context, in TestConnectionInput) (TestConnectionResult, error) {
	p.connection = in
	return p.connectionReply, p.err
}

func (p *exportLedger) SyncCustomer(_ context.Context, in SyncCustomerInput) (SyncResult, error) {
	p.customer = in
	return p.syncReply, p.err
}

func (p *exportLedger) SyncPayment(_ context.Context, in SyncPaymentInput) (SyncResult, error) {
	p.payment = in
	return p.syncReply, p.err
}

func TestAccountingConnectionAndCredentialRotation(t *testing.T) {
	ledger := &exportLedger{info: AccountingInfo{
		Name: "books", DisplayName: "Company books", Version: "1.2", Maturity: MaturityStable, SupportsRefunds: true,
		ConfigFields: []ConfigField{
			{Key: "company", Label: "Company", Type: "text", Scope: ScopeTenant, Destination: true},
			{Key: "refresh_token", Label: "Refresh token", Type: "secret"},
		},
	}}
	client := pluginTestClient[AccountingProvider](t, &AccountingPlugin{Impl: ledger}, &AccountingPlugin{})
	ctx := t.Context()
	if got, err := client.Describe(ctx); err != nil || !reflect.DeepEqual(got, ledger.info) {
		t.Fatalf("Describe returned %+v, err %v", got, err)
	}
	connection := TestConnectionInput{TenantID: "tenant-12", Config: map[string]string{"company": "west", "refresh_token": "old"}}
	for _, want := range []TestConnectionResult{
		{Status: TestOK, Detail: "West Books", ConfigUpdates: map[string]string{"refresh_token": "renewed"}},
		{Status: TestFailed, Detail: "Company access was revoked.", ConfigUpdates: map[string]string{"refresh_token": "rotated-before-rejection"}},
	} {
		ledger.connectionReply = want
		got, err := client.TestConnection(ctx, connection)
		if err != nil || !reflect.DeepEqual(ledger.connection, connection) || !reflect.DeepEqual(got, want) {
			t.Fatalf("TestConnection received %+v, returned %+v, err %v", ledger.connection, got, err)
		}
	}
	ledger.err = status.Error(codes.Unavailable, "ledger offline")
	if got, err := client.TestConnection(ctx, connection); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, TestConnectionResult{}) {
		t.Fatalf("offline connection returned %+v, err %v", got, err)
	}
}

func TestAccountingCustomerAndPaymentSync(t *testing.T) {
	ledger := &exportLedger{}
	client := pluginTestClient[AccountingProvider](t, &AccountingPlugin{Impl: ledger}, &AccountingPlugin{})
	ctx := t.Context()
	config := map[string]string{"company": "books-east", "refresh_token": "current"}
	customer := SyncCustomerInput{
		TenantID: "tenant-7", Config: config, ExternalRef: "old-contact-81",
		Customer: AccountingCustomer{ID: "account-4", Name: "North Hosting", Email: "billing@example.test", Currency: "CAD", Country: "CA", Region: "QC"},
	}
	ledger.syncReply = SyncResult{Status: SyncSynced, ExternalRef: "contact-82", ConfigUpdates: map[string]string{"refresh_token": "rotated-at-sync"}}
	contact, err := client.SyncCustomer(ctx, customer)
	if err != nil || !reflect.DeepEqual(ledger.customer, customer) || !reflect.DeepEqual(contact, ledger.syncReply) {
		t.Fatalf("SyncCustomer received %+v, returned %+v, err %v", ledger.customer, contact, err)
	}
	paymentConfig := maps.Clone(config)
	maps.Copy(paymentConfig, contact.ConfigUpdates)
	invoicePayment := SyncPaymentInput{
		TenantID: customer.TenantID, PaymentID: "payment-31", CustomerRef: contact.ExternalRef, InvoiceRef: "invoice-27",
		AmountCents: 4_500_000_025, Currency: "CAD", PaidAtUnix: 2_220_000_000, Gateway: "bank", TransactionID: "transfer-9",
		ExternalRef: "receipt-5", Config: paymentConfig,
	}
	topup := SyncPaymentInput{
		TenantID: customer.TenantID, PaymentID: "payment-32", CustomerRef: contact.ExternalRef,
		AmountCents: 2500, Currency: "CAD", PaidAtUnix: 2_220_000_900, Gateway: "card", TransactionID: "charge-15", Config: paymentConfig,
	}
	for _, payment := range []SyncPaymentInput{invoicePayment, topup} {
		ledger.syncReply = SyncResult{Status: SyncSynced, ExternalRef: "posted-" + payment.PaymentID}
		got, err := client.SyncPayment(ctx, payment)
		if err != nil || !reflect.DeepEqual(ledger.payment, payment) || !reflect.DeepEqual(got, ledger.syncReply) {
			t.Fatalf("SyncPayment received %+v, returned %+v, err %v", ledger.payment, got, err)
		}
	}
	ledger.syncReply = SyncResult{Status: SyncFailed, FailureReason: "The accounting period is closed.", ConfigUpdates: map[string]string{"refresh_token": "renewed"}}
	if got, err := client.SyncPayment(ctx, invoicePayment); err != nil || !reflect.DeepEqual(got, ledger.syncReply) {
		t.Fatalf("rejected payment returned %+v, err %v", got, err)
	}
	ledger.err = status.Error(codes.Unavailable, "ledger offline")
	if got, err := client.SyncPayment(ctx, invoicePayment); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, SyncResult{}) {
		t.Fatalf("payment during outage returned %+v, err %v", got, err)
	}
	if got, err := client.SyncCustomer(ctx, customer); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, SyncResult{}) {
		t.Fatalf("customer during outage returned %+v, err %v", got, err)
	}
}
