package money

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestFractionalTaxArithmetic(t *testing.T) {
	for _, tc := range []struct {
		percent      string
		amount, want int64
	}{
		{"9.725", 10000, 973}, // exactly 972.5 minor units: half away from zero
		{"9.725", -10000, -973},
		{"9.725", 9999, 972},
		{"9.975", 100000, 9975},
		{"0.000001", 50000000, 1},
		{"100", Max, Max},
		{"9.725", Max, 875950127523561},
	} {
		rate, err := ParseTaxPercent(tc.percent)
		if err != nil {
			t.Fatal(err)
		}
		got, err := rate.Apply(tc.amount)
		if err != nil || got != tc.want {
			t.Errorf("%s%% of %d = %d, %v; want %d", tc.percent, tc.amount, got, err, tc.want)
		}
	}
}

func FuzzFractionalTaxOnChargesAndCredits(f *testing.F) {
	for _, units := range []uint32{0, 1, 2, 9_725_001, 99_999_999, 100_000_000} {
		f.Add(units)
	}
	f.Fuzz(func(t *testing.T, sample uint32) {
		units := int64(sample) % (TaxRateDenominator + 1)
		// The configuration form takes percent. A plugin receives basis points in JSON.
		percent := fmt.Sprintf("%d.%06d", units/1_000_000, units%1_000_000)
		basisPoints := fmt.Sprintf("%d.%04d", units/10_000, units%10_000)
		rate, err := ParseTaxPercent(percent)
		if err != nil {
			t.Fatal(err)
		}
		var wire TaxRate
		if err := json.Unmarshal([]byte(basisPoints), &wire); err != nil || wire != rate {
			t.Fatalf("%s basis points = %v, want %s%% (%v), err %v", basisPoints, wire, percent, rate, err)
		}
		if got, err := wire.Units(); err != nil || got != units {
			t.Fatalf("decoded %d millionths of a percent, want %d, err %v", got, units, err)
		}

		// At half the denominator, each odd rate lands exactly between two minor units.
		for _, sign := range []int64{1, -1} {
			amount := sign * (TaxRateDenominator / 2)
			want := sign * ((units + 1) / 2)
			if got, err := wire.Apply(amount); err != nil || got != want {
				t.Fatalf("%s%% of %d = %d, want %d, err %v", percent, amount, got, want, err)
			}
		}
	})
}

func TestTaxRatePrecisionAndJSON(t *testing.T) {
	for _, input := range []string{"972.5", "997.5", "0.0001", "1234.5678", "0", "10000"} {
		var rate TaxRate
		if err := json.Unmarshal([]byte(input), &rate); err != nil {
			t.Fatal(input, err)
		}
		b, err := json.Marshal(rate)
		if err != nil || string(b) != input {
			t.Fatalf("round trip %s: %s %v", input, b, err)
		}
		value, err := rate.Value()
		var scanned TaxRate
		if err != nil {
			t.Fatal(err)
		}
		if err := scanned.Scan(value); err != nil || scanned != rate {
			t.Fatal(value, scanned, err)
		}
		fromPercent, err := ParseTaxPercent(rate.Percent())
		if err != nil || fromPercent != rate {
			t.Fatal(rate, fromPercent, err)
		}
	}
	for _, input := range []string{"null", `"972.5"`, "-1", "10000.0001", "972.50001", "972.50000000000001", "1e100000", "NaN"} {
		rate := TaxRate(825)
		if err := json.Unmarshal([]byte(input), &rate); err == nil {
			t.Errorf("accepted %s", input)
		}
		if rate != 825 {
			t.Errorf("decoding invalid %s replaced the existing rate with %v", input, rate)
		}
	}
	for _, rate := range []TaxRate{-1, 10001, 972.50001, TaxRate(math.NaN()), TaxRate(math.Inf(1))} {
		if _, err := rate.Apply(10000); err == nil {
			t.Errorf("calculated invalid rate %v", rate)
		}
		if got := rate.Percent(); got != "" {
			t.Errorf("invalid rate %v displayed as %q", rate, got)
		}
		if v, err := rate.Value(); !errors.Is(err, ErrTaxRate) || v != nil {
			t.Errorf("invalid rate %v produced SQL value %v, err %v", rate, v, err)
		}
	}
}

func TestParseTaxPercentAtPrecisionAndLengthLimits(t *testing.T) {
	padded := "9.725" + strings.Repeat("0", 59)
	for _, tc := range []struct {
		text string
		want int64 // millionths of a percent
	}{
		{".000001", 1},
		{"100.", TaxRateDenominator},
		{" \t" + padded + "\n", 9_725_000},
	} {
		rate, err := ParseTaxPercent(tc.text)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.text, err)
		}
		if units, err := rate.Units(); err != nil || units != tc.want {
			t.Errorf("rate %q = %d millionths of a percent, %v, want %d", tc.text, units, err, tc.want)
		}
	}
	for _, text := range []string{padded + "0", ".0000001", "100.000001"} {
		if _, err := ParseTaxPercent(text); !errors.Is(err, ErrTaxRate) {
			t.Errorf("parse %q returned %v, want ErrTaxRate", text, err)
		}
	}
}

func TestTaxRateSQLDriverInputs(t *testing.T) {
	for _, tc := range []struct {
		column           any
		percent, written string
	}{
		{int64(825), "8.25", "825"}, // integer basis points before the NUMERIC migration
		{[]byte("1234.5678"), "12.345678", "1234.5678"},
		{"972.5000", "9.725", "972.5"},
	} {
		var rate TaxRate
		if err := rate.Scan(tc.column); err != nil || rate.Percent() != tc.percent {
			t.Fatalf("scanning %T %v gave %q percent, err %v", tc.column, tc.column, rate.Percent(), err)
		}
		if got, err := rate.Value(); err != nil || got != tc.written {
			t.Errorf("writing %s percent produced %T %v, err %v", tc.percent, got, got, err)
		}
	}

	for _, invalid := range []any{nil, float64(825), int64(10001), []byte("972.50001"), "8..25"} {
		rate := TaxRate(972.5)
		if err := rate.Scan(invalid); !errors.Is(err, ErrTaxRate) || rate != 972.5 {
			t.Errorf("scanning invalid %T %v left rate %v, err %v", invalid, invalid, rate, err)
		}
	}
}
