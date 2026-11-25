package main

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

var (
	errSession = errors.New("session_expired")
	errAccount = errors.New("account_unverified")
	errPage    = errors.New("finance_page_unverified")
	errBalance = errors.New("balance_unavailable")
	rubles     = regexp.MustCompile(`^([-−]?)([0-9]+|[0-9]{1,3}(?:[ .][0-9]{3})+)(?:[,.]([0-9]{1,2}))? *(?:₽|руб(?:ль|ля|лей|\.)?|RUB)$`)
)

type snapshot struct {
	Login          bool   `json:"login"`
	FinancePage    bool   `json:"financePage"`
	AccountMatches bool   `json:"accountMatches"`
	Row            string `json:"row"`
}

func (s snapshot) balance() (int64, error) {
	switch {
	case s.Login:
		return 0, errSession
	case !s.FinancePage:
		return 0, errPage
	case !s.AccountMatches:
		return 0, errAccount
	}
	return parseBalanceRow(s.Row)
}

func parseBalanceRow(row string) (int64, error) {
	row = strings.Join(strings.Fields(row), " ")
	amount, ok := strings.CutPrefix(row, "Баланс")
	if !ok || amount == "" || (amount[0] != ' ' && amount[0] != ':') {
		return 0, errBalance
	}
	amount = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(amount), ":"))
	match := rubles.FindStringSubmatch(amount)
	if match == nil {
		return 0, errBalance
	}
	// Один и тот же знак внутри суммы не может быть разделителем тысяч и копеек.
	if strings.Contains(match[2], ".") && strings.Contains(match[2], " ") ||
		strings.Contains(match[2], ".") && match[3] != "" && !strings.Contains(amount, ",") {
		return 0, errBalance
	}
	digits := strings.NewReplacer(" ", "", ".", "").Replace(match[2])
	fraction := match[3] + strings.Repeat("0", 2-len(match[3]))
	sign := ""
	if match[1] != "" {
		sign = "-"
	}
	minor, err := strconv.ParseInt(sign+digits+fraction, 10, 64)
	if err != nil {
		return 0, errBalance
	}
	return minor, nil
}
