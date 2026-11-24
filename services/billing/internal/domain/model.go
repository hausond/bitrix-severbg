package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/text/currency"
)

// Observation указывает источник и время получения значения.
type Observation struct {
	Source     string    `json:"source"`
	ObservedAt time.Time `json:"observed_at"`
}

// Money хранит знаковую сумму в минимальных единицах ISO 4217.
type Money struct {
	Minor    int64  `json:"amount_minor"`
	Currency string `json:"currency"`
}

// Balance — последнее наблюдение баланса, включая случай неизвестной суммы.
type Balance struct {
	EffectiveAt *time.Time  `json:"effective_at,omitempty"`
	Money       *Money      `json:"money"`
	Observation Observation `json:"observation"`
}

// Terms содержит две независимо известные календарные даты поставщика.
type Terms struct {
	PaidThroughDate *string     `json:"paid_through_date"`
	NextChargeDate  *string     `json:"next_charge_date"`
	Observation     Observation `json:"observation"`
}

// Account объединяет данные одного аккаунта поставщика.
type Account struct {
	ID          int64       `json:"-"`
	Provider    string      `json:"provider"`
	ExternalID  string      `json:"external_id"`
	Name        string      `json:"name"`
	Observation Observation `json:"observation"`
	Balance     *Balance    `json:"balance"`
	Terms       *Terms      `json:"terms"`
}

// Invoice представляет выставленный счёт поставщика.
type Invoice struct {
	ID          int64       `json:"-"`
	AccountID   int64       `json:"-"`
	ExternalID  string      `json:"external_id"`
	Money       *Money      `json:"money"`
	Number      *string     `json:"number,omitempty"`
	Status      *string     `json:"status,omitempty"`
	IssuedOn    *string     `json:"issued_on"`
	DueOn       *string     `json:"due_on"`
	Observation Observation `json:"observation"`
}

// Operation представляет движение денег. Знак суммы задаёт направление.
type Operation struct {
	ID          int64       `json:"-"`
	AccountID   int64       `json:"-"`
	ExternalID  string      `json:"external_id"`
	Money       *Money      `json:"money"`
	Kind        *string     `json:"kind,omitempty"`
	InvoiceID   *int64      `json:"invoice_id,omitempty"`
	OccurredAt  *time.Time  `json:"occurred_at"`
	Observation Observation `json:"observation"`
}

// Validate проверяет реквизиты аккаунта и вложенные наблюдения.
func (a Account) Validate() error {
	switch a.Provider {
	case "ipeye", "bitrix24", "regru", "mango_office", "uis":
	default:
		return errors.New("неизвестный поставщик")
	}
	if strings.TrimSpace(a.Name) == "" {
		return errors.New("пустое название аккаунта")
	}
	if err := validateRecord(a.ExternalID, a.Observation, nil); err != nil {
		return err
	}
	if a.Balance != nil {
		if err := a.Balance.Validate(); err != nil {
			return fmt.Errorf("баланс: %w", err)
		}
	}
	if a.Terms != nil {
		if err := validateRecord(a.ExternalID, a.Terms.Observation, nil); err != nil {
			return fmt.Errorf("сроки: %w", err)
		}
		if err := validateDates(a.Terms.PaidThroughDate, a.Terms.NextChargeDate); err != nil {
			return fmt.Errorf("сроки: %w", err)
		}
	}
	return nil
}

// Validate проверяет источник, сумму и время актуальности баланса.
func (b Balance) Validate() error {
	if t := b.EffectiveAt; t != nil && !validTime(*t) {
		return errors.New("некорректное время актуальности баланса")
	}
	return validateObservation(b.Observation, b.Money)
}

// Validate проверяет счёт и хронологию известных дат выставления и оплаты.
func (i Invoice) Validate() error {
	if err := validateRecord(i.ExternalID, i.Observation, i.Money); err != nil {
		return err
	}
	if i.Money != nil && i.Money.Minor < 0 {
		return errors.New("сумма счёта отрицательна")
	}
	if err := validateDates(i.IssuedOn, i.DueOn); err != nil {
		return err
	}
	if i.IssuedOn != nil && i.DueOn != nil && *i.DueOn < *i.IssuedOn {
		return errors.New("срок оплаты раньше даты выставления счёта")
	}
	return nil
}

// Validate проверяет реквизиты денежной операции.
func (o Operation) Validate() error {
	if err := validateRecord(o.ExternalID, o.Observation, o.Money); err != nil {
		return err
	}
	if o.OccurredAt != nil && !validTime(*o.OccurredAt) {
		return errors.New("некорректное время операции")
	}
	return nil
}

func validateRecord(externalID string, obs Observation, money *Money) error {
	if strings.TrimSpace(externalID) == "" {
		return errors.New("пустой внешний идентификатор")
	}
	return validateObservation(obs, money)
}

func validateObservation(obs Observation, money *Money) error {
	if strings.TrimSpace(obs.Source) == "" || !validTime(obs.ObservedAt) {
		return errors.New("требуются источник и корректное время наблюдения")
	}
	if money != nil {
		_, err := money.scale()
		return err
	}
	return nil
}

func validTime(t time.Time) bool {
	year := t.UTC().Year()
	return !t.IsZero() && year >= 1 && year <= 9999
}

func validateDates(dates ...*string) error {
	for _, date := range dates {
		if date == nil {
			continue
		}
		if t, err := time.Parse(time.DateOnly, *date); err != nil || t.Year() < 1 {
			return errors.New("ожидается календарная дата YYYY-MM-DD")
		}
	}
	return nil
}

func (m Money) scale() (int, error) {
	unit, err := currency.ParseISO(m.Currency)
	if err != nil || unit.String() == "XXX" || unit.String() != m.Currency {
		return 0, errors.New("ожидается известный код валюты ISO 4217 в верхнем регистре")
	}
	scale, _ := currency.Standard.Rounding(unit)
	return scale, nil
}
