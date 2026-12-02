package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type checkoutScreen struct {
	info   FraudScreenInfo
	order  ScoreInput
	result ScoreResult
	err    error
}

func (s *checkoutScreen) Describe(context.Context) (FraudScreenInfo, error) {
	return s.info, s.err
}

func (s *checkoutScreen) Score(_ context.Context, in ScoreInput) (ScoreResult, error) {
	s.order = in
	return s.result, s.err
}

func TestFraudScreenCheckoutVerdictAndOutage(t *testing.T) {
	screen := &checkoutScreen{
		info: FraudScreenInfo{
			Name: "checkout-risk", DisplayName: "Checkout review", Version: "1.4", Maturity: MaturityBeta,
			ConfigFields: []ConfigField{{Key: "review_score", Label: "Review at score", Type: "number"}},
		},
	}
	client := pluginTestClient[FraudScreen](t, &FraudPlugin{Impl: screen}, &FraudPlugin{})
	ctx := t.Context()
	if info, err := client.Describe(ctx); err != nil || !reflect.DeepEqual(info, screen.info) {
		t.Fatalf("fraud screen = %+v, err %v", info, err)
	}
	order := ScoreInput{
		TenantID: "tenant-5", AccountID: "account-91", Email: "shop@example.test", IP: "2001:db8::56",
		Country: "CA", Region: "QC", ProductName: "Datacenter lease", AmountCents: 4_500_000_125, Currency: "CAD",
		Domain: "shop.example.test", AccountAgeDays: 17, Config: map[string]string{"review_score": "60"},
	}
	for _, want := range []ScoreResult{
		{Verdict: VerdictAllow, Score: 0},
		{Verdict: VerdictReview, Score: 81, Reasons: []string{"New account", "Invoice exceeds review threshold"}},
		{Verdict: VerdictDeny, Score: 100, Reasons: []string{"Blocked domain"}},
	} {
		screen.result = want
		got, err := client.Score(ctx, order)
		if err != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(screen.order, order) {
			t.Fatalf("Score (%s) received %+v and returned %+v, err %v", want.Verdict, screen.order, got, err)
		}
	}

	// An unavailable screen leaves the host to apply the configured outage policy.
	screen.err = status.Error(codes.Unavailable, "risk assessment service unavailable")
	if got, err := client.Score(ctx, order); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, ScoreResult{}) {
		t.Fatalf("unavailable screen returned %+v, err %v", got, err)
	}
	if info, err := client.Describe(ctx); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(info, FraudScreenInfo{}) {
		t.Fatalf("unavailable description returned %+v, err %v", info, err)
	}
}
