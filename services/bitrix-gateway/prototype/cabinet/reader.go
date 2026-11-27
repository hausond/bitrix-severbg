package main

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

type renderedPage struct {
	Origin  string
	Expired bool
	Cards   []renderedCard
}

type renderedCard struct {
	Headings []string
	Actions  []string
	Lines    []string
}

type observation struct {
	PortalPlan  productObservation `json:"portal_plan"`
	Marketplace productObservation `json:"marketplace"`
}

type productObservation struct {
	Name             string `json:"name,omitempty"`
	DisplayedEndDate string `json:"displayed_end_date,omitempty"`
	PaidThroughDate  string `json:"paid_through_date,omitempty"`
	NextChargeDate   string `json:"next_charge_date,omitempty"`
	NextChargeError  string `json:"next_charge_error,omitempty"`
	Error            string `json:"error,omitempty"`
}

const marketplaceTitle = "BitrixGPT + Маркетплейс"
const planRenewalAction = "Продлить тариф"

var (
	endLine    = regexp.MustCompile(`(?i)^до (\d{2}\.\d{2}\.\d{4})( включительно)?$`)
	paidLine   = regexp.MustCompile(`(?i)^последний оплаченный день: *(\d{2}\.\d{2}\.\d{4})( включительно)?$`)
	chargeLine = regexp.MustCompile(`(?i)^следующее списание: *(\d{2}\.\d{2}\.\d{4})$`)
	cutoffLine = regexp.MustCompile(`(?i)^([0-9]{1,2} [а-яё]+) ваши приложения и интеграции станут недоступны\.?$`)
)

func readPage(page renderedPage, expectedOrigin string) observation {
	var errorCode string
	switch {
	case page.Origin != expectedOrigin:
		errorCode = "wrong_portal"
	case page.Expired:
		errorCode = "session_expired"
	}
	if errorCode != "" {
		result := productObservation{Error: errorCode}
		return observation{PortalPlan: result, Marketplace: result}
	}
	var plans, markets []renderedCard
	for _, card := range page.Cards {
		if slices.Contains(card.Actions, planRenewalAction) {
			plans = append(plans, card)
		}
		if slices.Contains(card.Headings, marketplaceTitle) {
			markets = append(markets, card)
		}
	}
	return observation{PortalPlan: readCard(plans, false), Marketplace: readCard(markets, true)}
}

func readCard(cards []renderedCard, market bool) productObservation {
	if len(cards) == 0 {
		return productObservation{Error: "product_missing"}
	}
	if len(cards) != 1 || len(cards[0].Headings) != 1 || cards[0].Headings[0] == "" {
		return productObservation{Error: "ambiguous_product_block"}
	}
	card := cards[0]
	if card.Headings[0] == marketplaceTitle && slices.Contains(card.Actions, planRenewalAction) {
		return productObservation{Error: "ambiguous_product_block"}
	}
	dates, paid := matches(card.Lines, endLine), matches(card.Lines, paidLine)
	if len(dates) == 0 && len(paid) == 0 {
		return productObservation{Error: "end_date_missing"}
	}
	if len(dates) > 1 || len(paid) > 1 || (len(dates) == 1 && len(paid) == 1 && dates[0][1] != paid[0][1]) {
		return productObservation{Error: "ambiguous_end_date"}
	}
	end := paid
	if len(dates) == 1 {
		end = dates
	}
	date, err := time.Parse("02.01.2006", end[0][1])
	if err != nil || date.Year() == 0 {
		return productObservation{Error: "invalid_end_date"}
	}
	result := productObservation{Name: card.Headings[0], DisplayedEndDate: date.Format(time.DateOnly)}
	if len(paid) == 1 || end[0][2] != "" {
		result.PaidThroughDate = result.DisplayedEndDate
	}
	if market {
		cutoff := matches(card.Lines, cutoffLine)
		if len(cutoff) > 0 {
			if len(cutoff) != 1 || !strings.EqualFold(cutoff[0][1], russianDayMonth(date.AddDate(0, 0, 1))) {
				result.Error = "conflicting_access_cutoff"
				result.PaidThroughDate = ""
				return result
			}
			result.PaidThroughDate = result.DisplayedEndDate
		}
	}
	charges := matches(card.Lines, chargeLine)
	switch len(charges) {
	case 0:
	case 1:
		charge, err := time.Parse("02.01.2006", charges[0][1])
		if err != nil || charge.Year() == 0 {
			result.NextChargeError = "invalid_charge_date"
		} else {
			result.NextChargeDate = charge.Format(time.DateOnly)
		}
	default:
		result.NextChargeError = "ambiguous_charge_date"
	}
	return result
}

func matches(lines []string, pattern *regexp.Regexp) [][]string {
	var results [][]string
	for _, line := range lines {
		if match := pattern.FindStringSubmatch(strings.Join(strings.Fields(line), " ")); match != nil {
			results = append(results, match)
		}
	}
	return results
}

func russianDayMonth(date time.Time) string {
	months := [...]string{"января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"}
	return date.Format("2") + " " + months[date.Month()-1]
}
