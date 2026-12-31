package plugin

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"rackbill.com/sdk/plugin/proto"
)

type refundGateway struct {
	PaymentGateway
	got         RefundInput
	checkInput  CheckChargeInput
	chargeInput ChargeInput
	checkout    ChargeResult
	err         error
}

func (g *refundGateway) Describe(context.Context) (GatewayInfo, error) {
	return GatewayInfo{Name: "test", SupportsRefunds: true, SupportsRefundChecks: true, SupportsRecurringPayments: true, RecurringPaymentsConfigKey: "vault_enabled", CurrencyUnitsVersion: 1, IdempotencyWindowSeconds: 86400}, g.err
}

func (g *refundGateway) Charge(_ context.Context, in ChargeInput) (ChargeResult, error) {
	g.chargeInput = in
	return g.checkout, g.err
}
func (g *refundGateway) Refund(_ context.Context, in RefundInput) (RefundResult, error) {
	g.got = in
	return RefundResult{Status: RefundPending, RefundID: "re_1"}, g.err
}
func (g *refundGateway) CheckRefund(_ context.Context, in CheckRefundInput) (RefundResult, error) {
	return RefundResult{Status: RefundRequiresAction, RefundID: in.RefundID, FailureReason: in.Config["reason"]}, g.err
}

func (g *refundGateway) CheckCharge(_ context.Context, in CheckChargeInput) (CheckChargeResult, error) {
	g.checkInput = in
	if in.TransactionID == "checkout-awaiting-settlement" {
		return CheckChargeResult{Status: ChargePending, CheckoutComplete: true}, nil
	}
	result := CheckChargeResult{Status: ChargeSucceeded, TransactionID: "pi_verified", AmountCents: 1500, Currency: "JPY"}
	if in.RetrievePaymentMethod {
		result.PaymentToken = "provider-private-token"
		result.Card = &CardDetails{Brand: "visa", Last4: "4242", ExpMonth: 8, ExpYear: 2031}
	}
	return result, g.err
}

func TestGatewayRefundExtensionRoundTrip(t *testing.T) {
	impl := &refundGateway{checkout: ChargeResult{
		Status: ChargePending, TransactionID: "checkout-17", RedirectURL: "https://pay.example.test/hosted",
		RedirectParams: map[string]string{"session": "handoff-17", "merchant": "shop-6"},
	}}
	srv := grpc.NewServer()
	proto.RegisterPaymentGatewayServer(srv, GatewayServer(impl))
	gw := GatewayClient(proto.NewPaymentGatewayClient(dialTestServer(t, srv)))
	info, err := gw.Describe(t.Context())
	if err != nil || !info.SupportsRefundChecks || !info.SupportsRecurringPayments || info.IdempotencyWindowSeconds != 86400 || info.CurrencyUnitsVersion != 1 {
		t.Fatalf("info=%+v err=%v", info, err)
	}
	if info.RecurringPaymentsConfigKey != "vault_enabled" || info.RecurringPaymentsEnabled(nil) || !info.RecurringPaymentsEnabled(map[string]string{"vault_enabled": "1"}) || !info.RecurringPaymentsEnabled(map[string]string{"vault_enabled": "true"}) {
		t.Fatal("merchant vault prerequisite lost over RPC")
	}
	refund := RefundInput{TransactionID: "pi_1", AmountCents: 500, Currency: "USD", IdempotencyKey: "stable-key", Config: map[string]string{"key": "secret"}}
	res, err := gw.Refund(t.Context(), refund)
	if err != nil || res.Status != RefundPending || res.RefundID != "re_1" || !reflect.DeepEqual(impl.got, refund) {
		t.Fatalf("refund=%+v input=%+v err=%v", res, impl.got, err)
	}
	res, err = gw.(RefundChecker).CheckRefund(t.Context(), CheckRefundInput{RefundID: "re_1", Config: map[string]string{"reason": "needs customer action"}})
	if err != nil || res.Status != RefundRequiresAction || res.FailureReason != "needs customer action" {
		t.Fatalf("check=%+v err=%v", res, err)
	}
	checkout := ChargeInput{
		TenantID: "tenant-8", AccountID: "account-9", InvoiceID: "invoice-6", AmountCents: 1500, Currency: "JPY", SavePaymentMethod: true,
		Metadata: map[string]string{"idempotency_key": "charge-payment-42", "return_url": "https://shop.example.test/billing"},
		Config:   map[string]string{"merchant": "shop-6"},
	}
	handoff, err := gw.Charge(t.Context(), checkout)
	if err != nil || !reflect.DeepEqual(impl.chargeInput, checkout) || !reflect.DeepEqual(handoff, impl.checkout) {
		t.Fatalf("hosted checkout received %+v, returned %+v, err %v", impl.chargeInput, handoff, err)
	}
	check := CheckChargeInput{
		TransactionID: handoff.TransactionID, ExpectedAmountCents: checkout.AmountCents, ExpectedCurrency: checkout.Currency,
		Config: checkout.Config, RetrievePaymentMethod: true,
	}
	charge, err := gw.CheckCharge(t.Context(), check)
	if err != nil || charge.Status != ChargeSucceeded || charge.TransactionID != "pi_verified" || charge.AmountCents != 1500 || charge.Currency != "JPY" || !reflect.DeepEqual(impl.checkInput, check) {
		t.Fatalf("charge evidence lost over RPC: %+v %+v %v", charge, impl.checkInput, err)
	}
	if charge.PaymentToken != "provider-private-token" || charge.Card == nil || *charge.Card != (CardDetails{Brand: "visa", Last4: "4242", ExpMonth: 8, ExpYear: 2031}) {
		t.Fatal("vault retrieval lost over RPC")
	}
	// The host also needs the observed amount and currency when they differ from a one-time checkout.
	check = CheckChargeInput{TransactionID: "checkout-18", ExpectedAmountCents: 1650, ExpectedCurrency: "CAD", Config: checkout.Config}
	charge, err = gw.CheckCharge(t.Context(), check)
	if err != nil || charge.AmountCents != 1500 || charge.Currency != "JPY" || charge.PaymentToken != "" || charge.Card != nil || !reflect.DeepEqual(impl.checkInput, check) {
		t.Fatalf("mismatched settlement returned %+v for %+v, err %v", charge, impl.checkInput, err)
	}
	charge, err = gw.CheckCharge(t.Context(), CheckChargeInput{TransactionID: "checkout-awaiting-settlement"})
	if err != nil || charge.Status != ChargePending || !charge.CheckoutComplete {
		t.Fatalf("completed checkout lost over RPC: %+v, %v", charge, err)
	}
	_, err = gw.Charge(t.Context(), ChargeInput{PaymentToken: "provider-private-token"})
	if err != nil || impl.chargeInput.PaymentToken != "provider-private-token" {
		t.Fatalf("off-session token lost over RPC: %v", err)
	}
}

func TestGatewayRecurringPaymentsPrerequisite(t *testing.T) {
	enabled := map[string]string{"vault": "1"}
	if (GatewayInfo{RecurringPaymentsConfigKey: "vault"}).RecurringPaymentsEnabled(enabled) {
		t.Fatal("a merchant setting enabled an unsupported gateway")
	}
	if !(GatewayInfo{SupportsRecurringPayments: true}).RecurringPaymentsEnabled(nil) {
		t.Fatal("a gateway without a merchant prerequisite was disabled")
	}
	if (GatewayInfo{SupportsRecurringPayments: true, RecurringPaymentsConfigKey: "vault"}).RecurringPaymentsEnabled(map[string]string{"vault": "0"}) {
		t.Fatal("an unchecked merchant setting enabled recurring payments")
	}
}

func TestGatewayOutageDoesNotReturnReceipts(t *testing.T) {
	impl := &refundGateway{
		checkout: ChargeResult{Status: ChargePending, TransactionID: "partial", RedirectURL: "https://pay.example.test/partial"},
		err:      status.Error(codes.Unavailable, "gateway response interrupted"),
	}
	client := pluginTestClient[PaymentGateway](t, &GatewayPlugin{Impl: impl}, &GatewayPlugin{})
	ctx := t.Context()
	if got, err := client.Describe(ctx); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, GatewayInfo{}) {
		t.Fatalf("interrupted discovery returned %+v, err %v", got, err)
	}
	if got, err := client.Charge(ctx, ChargeInput{InvoiceID: "invoice-6", AmountCents: 1650, Currency: "CAD"}); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, ChargeResult{}) {
		t.Fatalf("interrupted charge returned %+v, err %v", got, err)
	}
	if got, err := client.CheckCharge(ctx, CheckChargeInput{TransactionID: "checkout-17", RetrievePaymentMethod: true}); status.Code(err) != codes.Unavailable || got != (CheckChargeResult{}) {
		t.Fatalf("interrupted settlement check returned %+v, err %v", got, err)
	}
	if got, err := client.Refund(ctx, RefundInput{TransactionID: "pi_1", AmountCents: 500, Currency: "USD"}); status.Code(err) != codes.Unavailable || got != (RefundResult{}) {
		t.Fatalf("interrupted refund returned %+v, err %v", got, err)
	}
	if got, err := client.(RefundChecker).CheckRefund(ctx, CheckRefundInput{RefundID: "re_1"}); status.Code(err) != codes.Unavailable || got != (RefundResult{}) {
		t.Fatalf("interrupted refund check returned %+v, err %v", got, err)
	}
}

func TestPaymentTokensNeverMarshalToJSON(t *testing.T) {
	for _, value := range []any{
		ChargeInput{PaymentToken: "provider-private-token"},
		CheckChargeResult{PaymentToken: "provider-private-token"},
		CheckPaymentMethodSetupResult{PaymentToken: "provider-private-token"},
		StartPaymentMethodSetupResult{SessionID: "provider-private-token"},
		CheckPaymentMethodSetupInput{SessionID: "provider-private-token"},
		ReadSavedCardInput{PaymentToken: "provider-private-token"},
	} {
		data, err := json.Marshal(value)
		if err != nil || strings.Contains(string(data), "provider-private-token") || strings.Contains(string(data), "PaymentToken") {
			t.Fatal("private payment token reached JSON")
		}
	}
}

type setupGateway struct {
	PaymentGateway
	start StartPaymentMethodSetupInput
	check CheckPaymentMethodSetupInput
	read  ReadSavedCardInput
	err   error
}

func (g *setupGateway) Describe(context.Context) (GatewayInfo, error) {
	return GatewayInfo{Name: "test", SupportsRecurringPayments: true, SupportsPaymentMethodSetup: true, SupportsSavedCardLookup: true}, nil
}

func (g *setupGateway) ReadSavedCard(_ context.Context, in ReadSavedCardInput) (*CardDetails, error) {
	g.read = in
	if in.PaymentToken == "non-card" {
		return nil, nil
	}
	return &CardDetails{Brand: "visa", Last4: "0042", ExpMonth: 12, ExpYear: 2034}, g.err
}

func TestSavedCardLookupRoundTrip(t *testing.T) {
	g := &setupGateway{}
	client := pluginTestClient[PaymentGateway](t, &GatewayPlugin{Impl: g}, &GatewayPlugin{})
	ctx := t.Context()
	info, err := client.Describe(ctx)
	if err != nil || !info.SupportsSavedCardLookup {
		t.Fatalf("card lookup capability lost: %v", err)
	}
	reader := client.(SavedCardReader)
	in := ReadSavedCardInput{PaymentToken: "private", Config: map[string]string{"key": "one"}}
	card, err := reader.ReadSavedCard(ctx, in)
	if err != nil || !reflect.DeepEqual(g.read, in) || card == nil || *card != (CardDetails{Brand: "visa", Last4: "0042", ExpMonth: 12, ExpYear: 2034}) {
		t.Fatalf("card lookup lost details: %v", err)
	}
	if card, err := reader.ReadSavedCard(ctx, ReadSavedCardInput{PaymentToken: "non-card"}); err != nil || card != nil {
		t.Fatal("non-card gained card details")
	}
	g.err = status.Error(codes.Unavailable, "interrupted")
	legacy := pluginTestClient[PaymentGateway](t, &GatewayPlugin{Impl: legacyGateway{}}, &GatewayPlugin{}).(SavedCardReader)
	for code, gw := range map[codes.Code]SavedCardReader{codes.Unavailable: reader, codes.Unimplemented: legacy} {
		if card, err := gw.ReadSavedCard(ctx, in); status.Code(err) != code || card != nil {
			t.Fatalf("failed read returned details: %v", err)
		}
	}
}

func (g *setupGateway) StartPaymentMethodSetup(_ context.Context, in StartPaymentMethodSetupInput) (StartPaymentMethodSetupResult, error) {
	g.start = in
	return StartPaymentMethodSetupResult{SessionID: "cs_1", RedirectURL: "https://example.test/setup"}, g.err
}

func (g *setupGateway) CheckPaymentMethodSetup(_ context.Context, in CheckPaymentMethodSetupInput) (CheckPaymentMethodSetupResult, error) {
	g.check = in
	return CheckPaymentMethodSetupResult{Status: ChargeSucceeded, PaymentToken: "provider-private-token", Card: &CardDetails{Brand: "visa", Last4: "0042", ExpMonth: 9, ExpYear: 2031}}, g.err
}

func TestPaymentMethodSetupRoundTrip(t *testing.T) {
	g := &setupGateway{}
	client := pluginTestClient[PaymentGateway](t, &GatewayPlugin{Impl: g}, &GatewayPlugin{})
	ctx := t.Context()
	info, err := client.Describe(ctx)
	if err != nil || !info.SupportsPaymentMethodSetup {
		t.Fatalf("setup capability lost: %+v %v", info, err)
	}
	setup := client.(PaymentMethodSetupGateway)
	in := StartPaymentMethodSetupInput{
		TenantID: "tenant", AccountID: "account", SetupID: "setup1", Currency: "USD",
		SuccessURL: "https://example.test/success", CancelURL: "https://example.test/cancel",
		Config: map[string]string{"key": "one"},
	}
	start, err := setup.StartPaymentMethodSetup(ctx, in)
	if err != nil || !reflect.DeepEqual(g.start, in) || start.SessionID != "cs_1" || start.RedirectURL != "https://example.test/setup" {
		t.Fatalf("start setup %v %v", start, err)
	}
	check := CheckPaymentMethodSetupInput{SessionID: start.SessionID, SetupID: in.SetupID, Config: in.Config}
	got, err := setup.CheckPaymentMethodSetup(ctx, check)
	if err != nil || !reflect.DeepEqual(g.check, check) || got.Status != ChargeSucceeded || got.PaymentToken != "provider-private-token" || got.Card == nil || *got.Card != (CardDetails{Brand: "visa", Last4: "0042", ExpMonth: 9, ExpYear: 2031}) {
		t.Fatalf("check setup lost provider evidence: %v", err)
	}
	g.err = status.Error(codes.Unavailable, "interrupted")
	legacy := pluginTestClient[PaymentGateway](t, &GatewayPlugin{Impl: legacyGateway{}}, &GatewayPlugin{}).(PaymentMethodSetupGateway)
	for code, gw := range map[codes.Code]PaymentMethodSetupGateway{codes.Unavailable: setup, codes.Unimplemented: legacy} {
		if result, err := gw.StartPaymentMethodSetup(ctx, in); status.Code(err) != code || result != (StartPaymentMethodSetupResult{}) {
			t.Fatalf("failed start returned a handoff: %v", err)
		}
		if result, err := gw.CheckPaymentMethodSetup(ctx, check); status.Code(err) != code || result != (CheckPaymentMethodSetupResult{}) {
			t.Fatalf("failed check returned evidence: %v", err)
		}
	}
}

type legacyGateway struct{ PaymentGateway }

func TestLegacyGatewayRefundCheckIsUnimplemented(t *testing.T) {
	_, err := GatewayServer(legacyGateway{}).CheckRefund(t.Context(), &proto.CheckRefundRequest{RefundId: "re_old"})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("legacy extension error=%v", err)
	}
}
