package domain

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ManualSource обозначает данные, введённые оператором.
const ManualSource = "manual"

// Ошибки ручных записей используются в HTTP API без деталей SQLite.
var (
	ErrManualForbidden      = errors.New("запись недоступна для ручного изменения")
	ErrManualValidation     = errors.New("некорректные данные ручной записи")
	ErrManualKeyConflict    = errors.New("ключ создания уже использован с другими данными")
	ErrManualInvoiceAccount = errors.New("счёт принадлежит другому аккаунту")
)

// ManualNotFound обозначает отсутствующую сущность в ручном изменении.
type ManualNotFound string

func (e ManualNotFound) Error() string { return "запись не найдена" }

// ManualKey определяет область ключа создания по аутентифицированному вызывающему.
type ManualKey struct {
	Caller string
	Key    string
}

// ManualResult хранит результат записи и признак повтора сохранённого ответа.
type ManualResult[T any] struct {
	ID        int64
	AccountID int64
	Value     T
	Replayed  bool `json:"-"`
}

// Subscription хранит отдельный оплаченный период продукта Битрикс24.
type Subscription struct {
	ID              int64
	AccountID       int64
	Name            string
	PaidThroughDate string
	NextChargeDate  *string
	Observation     Observation
}

// Validate проверяет название и две независимые календарные даты.
func (s Subscription) Validate() error {
	if !validLabel(s.Name) {
		return errors.New("ожидается название подписки длиной от 1 до 200 символов")
	}
	return validateDates(&s.PaidThroughDate, s.NextChargeDate)
}

// ValidateManualAccount проверяет данные для создания ручного аккаунта.
func ValidateManualAccount(provider, name string) error {
	if provider != "ipeye" && provider != "bitrix24" {
		return errors.New("ручной аккаунт поддерживается для IPEYE и Битрикс24")
	}
	if !validLabel(name) {
		return errors.New("ожидается название аккаунта длиной от 1 до 200 символов")
	}
	return nil
}

// ValidateManual проверяет обязательные реквизиты ручного счёта.
func (i Invoice) ValidateManual() error {
	if i.Number == nil || !validLabel(*i.Number) || i.Money == nil || i.Status == nil {
		return errors.New("для счёта нужны номер длиной от 1 до 200 символов, сумма и статус")
	}
	switch *i.Status {
	case "draft", "issued", "paid", "cancelled":
		return i.Validate()
	default:
		return errors.New("неизвестный статус счёта")
	}
}

// ValidateManual проверяет обязательные реквизиты ручной операции.
func (o Operation) ValidateManual() error {
	if o.Money == nil || o.Kind == nil {
		return errors.New("для операции нужны тип и сумма")
	}
	switch *o.Kind {
	case "payment", "top_up", "charge", "refund":
	default:
		return errors.New("неизвестный тип операции")
	}
	if o.InvoiceID != nil && *o.InvoiceID < 1 {
		return errors.New("ожидается положительный ID счёта")
	}
	return o.Validate()
}

func validLabel(value string) bool {
	if strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > 200 {
		return false
	}
	return strings.IndexFunc(value, unicode.IsControl) < 0
}
