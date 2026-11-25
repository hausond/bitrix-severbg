package main

import (
	"errors"
	"testing"
)

func TestParseBalanceRow(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  string
		want int64
	}{
		{"rubles", "Баланс: 42 руб.", 4200},
		{"zero", "Баланс\n0,00 ₽", 0},
		{"spaces and negative sign", "Баланс\n−12\u00a0345\u202f678,09 ₽", -1234567809},
		{"decimal dot", "Баланс 1 234.50 RUB", 123450},
		{"thousands dot", "Баланс 1.234,5 ₽", 123450},
		{"min int64", "Баланс -92 233 720 368 547 758,08 ₽", -9223372036854775808},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseBalanceRow(tc.row)
			if err != nil || got != tc.want {
				t.Fatalf("got %d, %v, want %d", got, err, tc.want)
			}
		})
	}
	for _, invalid := range []string{
		"Баланс бонусов: 0 ₽", "Баланс: 0 ₽\nЛимит: 5000 ₽", "Баланс\nЛимит\n5000 ₽",
		"Баланс: 0", "Баланс: 1,234 ₽", "Баланс: 12 34 ₽", "Баланс: 1.234.50 ₽",
		"Баланс: 92 233 720 368 547 758,08 ₽",
	} {
		if _, err := parseBalanceRow(invalid); !errors.Is(err, errBalance) {
			t.Errorf("expected balance_unavailable for %q, got %v", invalid, err)
		}
	}
}

func TestSnapshotBalance(t *testing.T) {
	for _, tc := range []struct {
		name string
		page snapshot
		err  error
	}{
		{"empty card", snapshot{FinancePage: true, AccountMatches: true}, errBalance},
		{"login page", snapshot{Login: true, FinancePage: true, AccountMatches: true, Row: "Баланс: 0 ₽"}, errSession},
		{"wrong account", snapshot{FinancePage: true, Row: "Баланс: 0 ₽"}, errAccount},
		{"wrong page", snapshot{AccountMatches: true, Row: "Баланс: 0 ₽"}, errPage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.page.balance(); !errors.Is(err, tc.err) {
				t.Fatalf("got %v, want %v", err, tc.err)
			}
		})
	}
}
