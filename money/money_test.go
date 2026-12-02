package money

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"os"
	"testing"
)

func TestCurrencyContract(t *testing.T) {
	data, err := os.ReadFile("corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Currency string
		Minor    int64
		Decimal  string
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		if got := Decimal(tc.Minor, tc.Currency); got != tc.Decimal {
			t.Errorf("%+v: %s", tc, got)
		}
		if got, err := Parse(tc.Decimal, tc.Currency); err != nil || got != tc.Minor {
			t.Errorf("%+v: %d %v", tc, got, err)
		}
	}
	if got, err := Parse("  -.015 ", "KWD"); err != nil || got != -15 {
		t.Errorf("fractional KWD credit = %d, err %v", got, err)
	}
	if got := Format(math.MinInt64, "USD"); got != "-92233720368547758.08 USD" {
		t.Errorf("formatted MinInt64 = %q", got)
	}
	for _, bad := range []string{".", "1.2.3", "NaN", "Inf", "1e3", "1.001", "1.20junk", "90071992547409.92", "-90071992547409.92"} {
		if _, err := Parse(bad, "USD"); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestMoneyBounds(t *testing.T) {
	for _, amount := range []int64{math.MinInt64, math.MaxInt64, Max + 1, -Max - 1} {
		if _, err := Multiply(amount, 1); err == nil {
			t.Errorf("accepted %d", amount)
		}
	}
	if _, err := Multiply((1<<62)+1, 4); err == nil {
		t.Fatal("wrapped line accepted")
	}
	if _, err := Add(Max, 1); err == nil {
		t.Fatal("overflowed sum accepted")
	}
	if got, err := BasisPoints(math.MinInt64, 10000); err != nil || got != math.MinInt64 {
		t.Fatalf("MinInt64: %d %v", got, err)
	}
	if _, err := BasisPoints(math.MaxInt64, 10001); err == nil {
		t.Fatal("out-of-range tax accepted")
	}
	for _, share := range []struct{ part, total int64 }{{-1, 3}, {1, 0}, {1, -3}} {
		if _, err := Ratio(100, share.part, share.total); !errors.Is(err, ErrRange) {
			t.Errorf("allocation with share %d/%d returned %v", share.part, share.total, err)
		}
	}
}

func TestLineAndTotalMinorUnitLimits(t *testing.T) {
	// A charge and its matching credit have the same headroom for one final minor unit.
	for _, sign := range []int64{1, -1} {
		unit := sign * (Max / 2)
		line, err := Multiply(unit, 2)
		if err != nil || line != sign*(Max-1) {
			t.Fatalf("two units at %d = %d, err %v", unit, line, err)
		}
		total, err := Add(line, sign)
		if err != nil || total != sign*Max {
			t.Fatalf("adding %d to %d = %d, err %v", sign, line, total, err)
		}
		if _, err := Add(total, sign); !errors.Is(err, ErrRange) {
			t.Errorf("adding %d beyond %d returned %v", sign, total, err)
		}
		if _, err := Multiply(unit+sign, 2); !errors.Is(err, ErrRange) {
			t.Errorf("two units at %d returned %v", unit+sign, err)
		}
	}
	// An offsetting adjustment cannot legitimize an out-of-range operand.
	for _, amounts := range [][2]int64{{Max + 1, -1}, {1, -Max - 1}} {
		if _, err := Add(amounts[0], amounts[1]); !errors.Is(err, ErrRange) {
			t.Errorf("Add(%d, %d) returned %v", amounts[0], amounts[1], err)
		}
	}
}

func TestLineQuantityLimits(t *testing.T) {
	limit := math.MaxInt32
	if got, err := Multiply(-100, limit); err != nil || got != -214_748_364_700 {
		t.Fatalf("credit for %d units = %d, err %v", limit, got, err)
	}
	invalid := []int{0, -1}
	if limit < math.MaxInt {
		invalid = append(invalid, limit+1)
	}
	for _, quantity := range invalid {
		if _, err := Multiply(0, quantity); !errors.Is(err, ErrRange) {
			t.Errorf("free line with quantity %d returned %v", quantity, err)
		}
	}
}

func TestGatewayCurrencyContract(t *testing.T) {
	for _, tc := range []struct {
		gateway, currency string
		upgrade           bool
	}{
		{"paypal", "HUF", true}, {"paypal", "twd", true}, {"paypal", "JPY", false},
		{"2checkout", "kwd", true}, {"2checkout", "CLP", true}, {"2checkout", "JPY", false},
		{"2checkout", "KRW", false}, {"2checkout", "vnd", false},
		{"stripe", "JPY", false}, {"stripe", "ISK", false},
	} {
		if got := NeedsCurrencyUpgrade(tc.gateway, tc.currency, 0); got != tc.upgrade {
			t.Errorf("%+v: upgrade=%v", tc, got)
		}
		if NeedsCurrencyUpgrade(tc.gateway, tc.currency, 1) {
			t.Errorf("new adapter refused: %+v", tc)
		}
	}
	for _, tc := range []struct {
		gateway, currency string
		amount            int64
		want              error
	}{
		{"paypal", "HUF", 1500, nil}, {"paypal", "huf", 1501, ErrGatewayPrecision},
		{"paypal", "TWD", -1500, nil}, {"paypal", "twd", -1501, ErrGatewayPrecision},
		{"stripe", "ISK", 1500, nil}, {"stripe", "ISK", 1501, ErrGatewayPrecision},
		{"stripe", "UGX", -1500, nil}, {"stripe", "ugx", -1501, ErrGatewayPrecision},
		{"stripe", "TWD", -1501, nil}, {"paypal", "UGX", -1501, nil},
		{"stripe", "JPY", 1501, nil}, {"stripe", "KWD", 1501, nil},
		{"stripe", "ISK", -Max - 1, ErrRange},
	} {
		if err := GatewayAmount(tc.gateway, tc.amount, tc.currency); !errors.Is(err, tc.want) {
			t.Errorf("%s amount %d %s returned %v, want %v", tc.gateway, tc.amount, tc.currency, err, tc.want)
		}
	}
}

func FuzzBasisPoints(f *testing.F) {
	for _, amount := range []int64{0, 1, -1, 4999, 5000, 10001, 1 << 60, math.MinInt64, math.MaxInt64} {
		for _, rate := range []uint16{0, 1, 5000, 10000, 65535} {
			f.Add(amount, rate)
		}
	}
	f.Fuzz(func(t *testing.T, amount int64, rate uint16) {
		got, err := BasisPoints(amount, int(rate))
		checkRoundedRatio(t, amount, int64(rate), 10000, got, err)
	})
}

func FuzzRatio(f *testing.F) {
	for _, sample := range [][3]int64{
		{2, 1, 5}, {3, 1, 5}, {-2, 1, 5}, {-3, 1, 5}, {-3, 1, 2},
		{math.MaxInt64 - 1, math.MaxInt64, math.MaxInt64 - 1},
		{math.MinInt64, math.MaxInt64, math.MaxInt64},
		{math.MinInt64, math.MaxInt64, math.MaxInt64 - 1},
		{math.MaxInt64, 0, 1}, {0, -1, 3}, {1, 1, 0}, {1, 1, -2},
	} {
		f.Add(sample[0], sample[1], sample[2])
	}
	f.Fuzz(func(t *testing.T, amount, numerator, denominator int64) {
		got, err := Ratio(amount, numerator, denominator)
		checkRoundedRatio(t, amount, numerator, denominator, got, err)
	})
}

// Compare the exact remainder with one half to determine the nearest integer.
func checkRoundedRatio(t *testing.T, amount, numerator, denominator, got int64, err error) {
	t.Helper()
	if numerator < 0 || denominator <= 0 {
		if !errors.Is(err, ErrRange) {
			t.Fatalf("invalid share %d/%d returned %v", numerator, denominator, err)
		}
		return
	}
	exact := new(big.Rat).Mul(new(big.Rat).SetInt64(amount), new(big.Rat).SetFrac64(numerator, denominator))
	nearest, remainder := new(big.Int), new(big.Int)
	nearest.QuoRem(new(big.Int).Abs(exact.Num()), exact.Denom(), remainder)
	if remainder.Lsh(remainder, 1).Cmp(exact.Denom()) >= 0 {
		nearest.Add(nearest, big.NewInt(1))
	}
	if exact.Sign() < 0 {
		nearest.Neg(nearest)
	}
	if !nearest.IsInt64() {
		if !errors.Is(err, ErrRange) {
			t.Fatalf("%d * %d/%d overflows int64, got %d, %v", amount, numerator, denominator, got, err)
		}
		return
	}
	if err != nil || got != nearest.Int64() {
		t.Fatalf("%d * %d/%d = %d, %v, want %s", amount, numerator, denominator, got, err, nearest)
	}
}

func FuzzCurrencyRoundTrip(f *testing.F) {
	f.Add(int64(1500), uint8(0))
	f.Add(Max, uint8(2))
	f.Add(-Max, uint8(3))
	f.Fuzz(func(t *testing.T, amount int64, selector uint8) {
		if !Valid(amount) {
			return
		}
		currency := []string{"USD", "JPY", "KWD", "CLF"}[selector%4]
		got, err := Parse(Decimal(amount, currency), currency)
		if err != nil || got != amount {
			t.Fatalf("round trip: %d %s => %d %v", amount, currency, got, err)
		}
	})
}
