package domain

import (
	"fmt"
	"math/big"
	"regexp"
	"strings"
)

var (
	decimalRe  = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?$`)
	currencyRe = regexp.MustCompile(`^[A-Z]{3}$`)
)

// FormatMoney приводит цену портала (текст числа: "1500", "1500.5", "1.5e3") к
// строке с двумя знаками после точки ("1500.00", стандарт §6.3). Считается
// точно, без float; округление — до ближайшего, половина — от нуля.
func FormatMoney(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "0.00", nil
	}
	if !decimalRe.MatchString(s) {
		return "", fmt.Errorf("цена %q: ожидается число", raw)
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return "", fmt.Errorf("цена %q: ожидается число", raw)
	}
	return r.FloatString(2), nil
}

// NormalizeCurrency — код валюты ISO 4217 в верхнем регистре; не код — ошибка.
func NormalizeCurrency(code string) (string, error) {
	c := strings.ToUpper(strings.TrimSpace(code))
	if !currencyRe.MatchString(c) {
		return "", fmt.Errorf("валюта %q: ожидается код ISO 4217", code)
	}
	return c, nil
}
