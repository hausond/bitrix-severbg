package domain

import (
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var decimalPattern = regexp.MustCompile(`^(-?)([0-9]+)(?:\.([0-9]+))?(?:[eE]([+-]?[0-9]+))?$`)
var errMoneyOverflow = errors.New("сумма вне диапазона int64")

// ParseMoney переводит десятичную сумму в минимальные единицы без округления.
func ParseMoney(amount, currency string) (Money, error) {
	return parseMoney(amount, currency, false)
}

// ParseMoneyRounded округляет до ближайшей минимальной единицы, половину — от нуля.
func ParseMoneyRounded(amount, currency string) (Money, error) {
	return parseMoney(amount, currency, true)
}

func parseMoney(amount, currency string, round bool) (Money, error) {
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
	if !round && shift < -int64(len(digits)-len(trimmed)) {
		return Money{}, errors.New("сумма точнее минимальной единицы валюты")
	}
	wholeDigits := int64(len(digits)) + shift
	if wholeDigits > 19 {
		return Money{}, errMoneyOverflow
	}
	if wholeDigits < 0 {
		return money, nil
	}
	roundUp := false
	if shift < 0 {
		roundUp = round && digits[wholeDigits] >= '5'
		digits = digits[:wholeDigits]
	} else {
		digits += strings.Repeat("0", int(shift))
	}
	if digits == "" {
		digits = "0"
	}
	money.Minor, err = strconv.ParseInt(parts[1]+digits, 10, 64)
	if err != nil {
		return Money{}, errMoneyOverflow
	}
	if roundUp {
		if money.Minor == math.MinInt64 || money.Minor == math.MaxInt64 {
			return Money{}, errMoneyOverflow
		}
		if parts[1] == "-" {
			money.Minor--
		} else {
			money.Minor++
		}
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
