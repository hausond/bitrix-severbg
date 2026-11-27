package bitrix

import (
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"
)

type CabinetTerms struct {
	SessionRenewalHint string              `json:"session_renewal_hint,omitempty"`
	PortalPlan         CabinetProductTerms `json:"portal_plan"`
	Marketplace        CabinetProductTerms `json:"marketplace"`
}

type CabinetProductTerms struct {
	Name             string `json:"name,omitempty"`
	DisplayedEndDate string `json:"displayed_end_date,omitempty"`
	PaidThroughDate  string `json:"paid_through_date,omitempty"`
	NextChargeDate   string `json:"next_charge_date,omitempty"`
	Error            string `json:"error,omitempty"`
}

var cabinetDateLine = regexp.MustCompile(`(?i)^до ([0-9]{2}\.[0-9]{2}\.[0-9]{4})( включительно)?(?: \(доступ будет закрыт через [0-9]+ (?:день|дня|дней)\))?$`)
var cabinetCutoffLine = regexp.MustCompile(`(?i)^([0-9]{1,2} [а-яё]+) ваши приложения и интеграции станут недоступны\.?$`)

func parseCabinetHTML(src io.Reader) (CabinetTerms, error) {
	doc, err := html.Parse(src)
	if err != nil {
		return CabinetTerms{}, ErrCabinetResponse
	}
	roots := cabinetElements(doc, func(n *html.Node) bool {
		return n.Data == "main" && nodeAttr(n, "data-testid") == "license-page"
	})
	if len(roots) != 1 {
		if len(roots) == 0 && len(cabinetElements(doc, func(n *html.Node) bool {
			return n.Data == "input" && strings.EqualFold(nodeAttr(n, "type"), "password")
		})) != 0 {
			return CabinetTerms{}, ErrCabinetSessionExpired
		}
		return CabinetTerms{}, ErrCabinetResponse
	}
	return CabinetTerms{
		PortalPlan:  parseCabinetCard(roots[0], "bitrix24-license-current-plan-card", false),
		Marketplace: parseCabinetCard(roots[0], "bitrix24-license-market-card", true),
	}, nil
}

func parseCabinetCard(root *html.Node, id string, market bool) CabinetProductTerms {
	cards := cabinetElements(root, func(n *html.Node) bool { return nodeAttr(n, "data-testid") == id })
	if len(cards) == 0 {
		return CabinetProductTerms{Error: "product_missing"}
	}
	if len(cards) != 1 {
		return CabinetProductTerms{Error: "ambiguous_product_block"}
	}
	card := cards[0]
	titles := cabinetElements(card, func(n *html.Node) bool {
		return (n.Data == "h1" || n.Data == "h2") &&
			slices.Contains(strings.Fields(nodeAttr(n, "class")), "bitrix24-license__title")
	})
	if len(titles) != 1 {
		return CabinetProductTerms{Error: "ambiguous_product_block"}
	}
	name := cabinetText(titles[0])
	if name == "" || (market && name != "BitrixGPT + Маркетплейс") {
		return CabinetProductTerms{Error: "unknown_product"}
	}
	result := CabinetProductTerms{Name: name}
	fields := cabinetClass(card, "bitrix24-license__content-value")
	if len(fields) > 1 {
		result.Error = "ambiguous_end_date"
		return result
	}
	if len(fields) == 0 {
		result.Error = "end_date_missing"
		return result
	}
	match := cabinetDateLine.FindStringSubmatch(cabinetText(fields[0]))
	if match == nil {
		result.Error = "end_date_missing"
		return result
	}
	day, err := time.Parse("02.01.2006", match[1])
	if err != nil || day.Year() == 0 {
		result.Error = "invalid_end_date"
		return result
	}
	result.DisplayedEndDate = day.Format(time.DateOnly)
	if match[2] != "" {
		result.PaidThroughDate = result.DisplayedEndDate
	}
	if market {
		cutoffs := cabinetClass(card, "bitrix24-license__desc-alert-title")
		if len(cutoffs) != 0 {
			if len(cutoffs) != 1 || !cabinetMatchesCutoff(cutoffs[0], day.AddDate(0, 0, 1)) {
				result.Error = "conflicting_access_cutoff"
				result.PaidThroughDate = ""
				return result
			}
			result.PaidThroughDate = result.DisplayedEndDate
		}
	}
	// No verified field for the next charge exists in the observed document.
	return result
}

func cabinetMatchesCutoff(node *html.Node, next time.Time) bool {
	match := cabinetCutoffLine.FindStringSubmatch(cabinetText(node))
	months := [...]string{"января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"}
	return match != nil && strings.EqualFold(match[1], next.Format("2")+" "+months[next.Month()-1])
}

func cabinetClass(root *html.Node, class string) []*html.Node {
	return cabinetElements(root, func(n *html.Node) bool {
		return slices.Contains(strings.Fields(nodeAttr(n, "class")), class)
	})
}

func cabinetElements(root *html.Node, match func(*html.Node) bool) []*html.Node {
	var hits []*html.Node
	var visit func(*html.Node)
	visit = func(n *html.Node) {
		if cabinetIgnored(n) {
			return
		}
		if n.Type == html.ElementNode && match(n) {
			hits = append(hits, n)
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(root)
	return hits
}

func cabinetText(root *html.Node) string {
	var text strings.Builder
	var visit func(*html.Node)
	visit = func(n *html.Node) {
		if cabinetIgnored(n) {
			return
		}
		if n.Type == html.TextNode {
			text.WriteString(n.Data)
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(root)
	return strings.Join(strings.Fields(text.String()), " ")
}

func cabinetIgnored(n *html.Node) bool {
	switch n.Data {
	case "script", "style", "template", "noscript":
		return n.Type == html.ElementNode
	}
	for _, a := range n.Attr {
		if a.Key == "hidden" || (a.Key == "aria-hidden" && a.Val == "true") {
			return true
		}
	}
	return false
}

func nodeAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}
