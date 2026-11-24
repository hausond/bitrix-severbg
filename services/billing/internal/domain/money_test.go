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
