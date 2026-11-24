package domain

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

var decimalPattern = regexp.MustCompile(`^(-?)([0-9]+)(?:\.([0-9]+))?(?:[eE]([+-]?[0-9]+))?$`)

// ParseMoney переводит десятичную сумму в минимальные единицы без округления.
func ParseMoney(amount, currency string) (Money, error) {
	money := Money{Currency: currency}
	scale, err := money.scale()
	if err != nil {
		return Money{}, err
	}
	parts := decimalPattern.FindStringSubmatch(amount)
	if parts == nil {
		return Money{}, errors.New("ожидается десятичная сумма")
	}
	digits := strings.TrimLeft(parts[2]+parts[3], "0")
	if digits == "" {
		return money, nil
	}
	var exponent int64
	if parts[4] != "" {
		exponent, err = strconv.ParseInt(parts[4], 10, 32)
		if err != nil {
			return Money{}, errors.New("показатель степени суммы вне диапазона")
		}
	}
	shift := int64(scale) + exponent - int64(len(parts[3]))
	trimmed := strings.TrimRight(digits, "0")
	if shift < -int64(len(digits)-len(trimmed)) {
		return Money{}, errors.New("сумма точнее минимальной единицы валюты")
	}
	if int64(len(digits))+shift > 19 {
		return Money{}, errors.New("сумма вне диапазона int64")
	}
	if shift < 0 {
		digits = digits[:int64(len(digits))+shift]
	} else {
		digits += strings.Repeat("0", int(shift))
	}
	money.Minor, err = strconv.ParseInt(parts[1]+digits, 10, 64)
	if err != nil {
		return Money{}, errors.New("сумма вне диапазона int64")
	}
	return money, nil
}

// Decimal возвращает сумму в основных единицах валюты без округления.
func (m Money) Decimal() (string, error) {
	scale, err := m.scale()
	if err != nil {
		return "", err
	}
	amount := strconv.FormatInt(m.Minor, 10)
	if scale == 0 {
		return amount, nil
	}
	digits := strings.TrimPrefix(amount, "-")
	if len(digits) <= scale {
		digits = strings.Repeat("0", scale+1-len(digits)) + digits
	}
	split := len(digits) - scale
	return amount[:len(amount)-len(strings.TrimPrefix(amount, "-"))] + digits[:split] + "." + digits[split:], nil
}
