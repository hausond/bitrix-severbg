package domain

import (
	"errors"
	"strings"
)

// Service — отдельная услуга Рег.ру со сроком истечения оплаченного периода.
type Service struct {
	ID             int64
	AccountID      int64
	ServiceID      string
	Type           string
	DomainName     *string
	ExpirationDate *string
	Observation    Observation
}

// Validate проверяет идентификатор, тип и календарную дату услуги.
func (s Service) Validate() error {
	if strings.TrimSpace(s.Type) == "" {
		return errors.New("пустой тип услуги")
	}
	if err := validateRecord(s.ServiceID, s.Observation, nil); err != nil {
		return err
	}
	return validateDates(s.ExpirationDate)
}
