package domain

import (
	"math"
	"testing"
)

func TestParseMoney_ExactMinorUnits(t *testing.T) {
	for _, tc := range []struct {
		amount   string
		currency string
		minor    int64
	}{
		{"0", "RUB", 0},
		{"-0.000", "RUB", 0},
		{"123.4500", "RUB", 12345},
		{"1.234e+2", "RUB", 12340},
		{"1250e-4", "BHD", 125},
		{"12e1", "JPY", 120},
		{"92233720368547758.07", "RUB", 9223372036854775807},
		{"-92233720368547758.08", "RUB", -9223372036854775808},
	} {
		got, err := ParseMoney(tc.amount, tc.currency)
		if err != nil || got.Minor != tc.minor || got.Currency != tc.currency {
			t.Errorf("ParseMoney(%q, %q): %+v, %v", tc.amount, tc.currency, got, err)
		}
	}
	for _, amount := range []string{"", "NaN", "1/2", "0.001", "1e-1000000", "1e1000000", "92233720368547758.08"} {
		if _, err := ParseMoney(amount, "RUB"); err == nil {
			t.Errorf("принята недопустимая сумма %q", amount)
		}
	}
}

func TestParseMoneyRounded(t *testing.T) {
	for _, tc := range []struct {
		name     string
		amount   string
		currency string
		want     int64
	}{
		{"exact", "123.4500", "RUB", 12345},
		{"below_half", "1.23499", "RUB", 123},
		{"negative_below_half", "-1.23499", "RUB", -123},
		{"above_half", "1.23501", "RUB", 124},
		{"negative_above_half", "-1.23501", "RUB", -124},
		{"positive_half", "1.235", "RUB", 124},
		{"negative_half", "-1.235", "RUB", -124},
		{"round_to_zero", "0.0049", "RUB", 0},
		{"negative_round_to_zero", "-0.0049", "RUB", 0},
		{"negative_half_near_zero", "-0.005", "RUB", -1},
		{"tiny_exponent", "9e-1000000", "RUB", 0},
		{"exponent", "1235E-3", "RUB", 124},
		{"zero_decimal_places", "12.5", "JPY", 13},
		{"three_decimal_places", "0.0015", "BHD", 2},
		{"round_to_max", "92233720368547758.065", "RUB", math.MaxInt64},
		{"round_to_min", "-92233720368547758.075", "RUB", math.MinInt64},
		{"above_max_rounds_to_max", "92233720368547758.0749", "RUB", math.MaxInt64},
		{"below_min_rounds_to_min", "-92233720368547758.0849", "RUB", math.MinInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseMoneyRounded(tc.amount, tc.currency)
			if err != nil || got.Minor != tc.want || got.Currency != tc.currency {
				t.Fatalf("ParseMoneyRounded(%q, %q) = %+v, %v, ожидалось %d", tc.amount, tc.currency, got, err, tc.want)
			}
		})
	}

	for _, amount := range []string{"92233720368547758.075", "-92233720368547758.085", "1e1000000"} {
		if _, err := ParseMoneyRounded(amount, "RUB"); err != errMoneyOverflow {
			t.Errorf("ParseMoneyRounded(%q, RUB): ожидалось переполнение, получено %v", amount, err)
		}
	}
	for _, amount := range []string{"", "NaN", "1/2", "1e+"} {
		if _, err := ParseMoneyRounded(amount, "RUB"); err == nil {
			t.Errorf("принята недопустимая сумма %q", amount)
		}
	}
}

func TestMoney_Decimal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		money Money
		want  string
	}{
		{"zero_is_known", Money{0, "RUB"}, "0.00"},
		{"negative_fraction", Money{-1, "RUB"}, "-0.01"},
		{"min_int64", Money{math.MinInt64, "RUB"}, "-92233720368547758.08"},
		{"max_int64", Money{math.MaxInt64, "RUB"}, "92233720368547758.07"},
		{"no_minor_digits", Money{123, "JPY"}, "123"},
		{"three_minor_digits", Money{5, "KWD"}, "0.005"},
		{"invalid_currency", Money{1, "rub"}, ""},
		{"unknown_currency", Money{1, "ZZZ"}, ""},
		{"no_currency", Money{1, "XXX"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.money.Decimal()
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("Decimal() = %q, %v, ожидалось %q", got, err, tc.want)
			}
		})
	}
}
