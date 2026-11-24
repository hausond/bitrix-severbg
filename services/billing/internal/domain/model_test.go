package domain

import (
	"testing"
	"time"
)

func TestAccount_Validate(t *testing.T) {
	obs := Observation{Source: "fixture", ObservedAt: time.Date(2026, 11, 18, 7, 30, 0, 0, time.UTC)}
	valid := Account{Provider: "ipeye", ExternalID: "example-account", Name: "IPEYE", Observation: obs}
	for _, tc := range []struct {
		name   string
		change func(*Account)
		wantOK bool
	}{
		{"account_only", func(*Account) {}, true},
		{"unknown_balance", func(a *Account) { a.Balance = &Balance{Observation: obs} }, true},
		{"balance_without_observation", func(a *Account) { a.Balance = &Balance{} }, false},
		{"negative_balance", func(a *Account) {
			a.Balance = &Balance{Money: &Money{Minor: -20, Currency: "RUB"}, Observation: obs}
		}, true},
		{"leap_day", func(a *Account) {
			a.Terms = &Terms{PaidThroughDate: stringPtr("2028-02-29"), Observation: obs}
		}, true},
		{"invalid_leap_day", func(a *Account) {
			a.Terms = &Terms{NextChargeDate: stringPtr("2026-02-29"), Observation: obs}
		}, false},
		{"not_a_calendar_date", func(a *Account) {
			a.Terms = &Terms{PaidThroughDate: stringPtr("2026-11-01T00:00:00Z"), Observation: obs}
		}, false},
		{"terms_source_missing", func(a *Account) { a.Terms = &Terms{} }, false},
		{"separate_term_dates", func(a *Account) {
			a.Terms = &Terms{PaidThroughDate: stringPtr("2026-12-31"), NextChargeDate: stringPtr("2026-12-29"), Observation: obs}
		}, true},
		{"unknown_provider", func(a *Account) { a.Provider = "example" }, false},
		{"missing_name", func(a *Account) { a.Name = " " }, false},
		{"missing_external_id", func(a *Account) { a.ExternalID = "" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := valid
			tc.change(&a)
			if err := a.Validate(); (err == nil) != tc.wantOK {
				t.Fatalf("Validate() = %v, ожидалось успешное выполнение: %t", err, tc.wantOK)
			}
		})
	}
}

func TestInvoice_Validate(t *testing.T) {
	obs := Observation{Source: "fixture", ObservedAt: time.Now()}
	i := Invoice{ExternalID: "example-invoice", Observation: obs, Money: &Money{Minor: -1, Currency: "RUB"}}
	if err := i.Validate(); err == nil {
		t.Fatal("отрицательная сумма счёта принята")
	}
	i.Money.Minor = 0
	i.IssuedOn = stringPtr("2026-11-02")
	i.DueOn = stringPtr("2026-11-01")
	if err := i.Validate(); err == nil {
		t.Fatal("срок оплаты до выставления счёта принят")
	}
	i.DueOn = stringPtr("2026-11-02")
	if err := i.Validate(); err != nil {
		t.Fatal(err)
	}
	i.IssuedOn = stringPtr("")
	if err := i.Validate(); err == nil {
		t.Fatal("пустая календарная дата принята")
	}
	i.Observation = Observation{}
	if err := i.Validate(); err == nil {
		t.Fatal("отсутствующее наблюдение принято")
	}
}

func TestOperation_Validate(t *testing.T) {
	obs := Observation{Source: "fixture", ObservedAt: time.Now()}
	o := Operation{ExternalID: "example-operation", Observation: obs, Money: &Money{Minor: -1, Currency: "RUB"}}
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	o.OccurredAt = &time.Time{}
	if err := o.Validate(); err == nil {
		t.Fatal("нулевое время вместо отсутствующего принято")
	}
	o.Money.Currency = "ZZZ"
	if err := o.Validate(); err == nil {
		t.Fatal("неизвестная валюта принята")
	}
}

func stringPtr(value string) *string { return &value }
