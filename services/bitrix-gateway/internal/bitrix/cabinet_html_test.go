package bitrix

import (
	"strings"
	"testing"
)

func TestParseCabinetIndependentCards(t *testing.T) {
	const open = `<main data-testid="license-page">`
	const plan = `<div data-testid="bitrix24-license-current-plan-card">
<h1 class="bitrix24-license__title">Профессиональный</h1>
<div class="bitrix24-license__content-value">до 21.05.2032</div>
<div hidden class="bitrix24-license__content-value">до 23.05.2032</div>
</div>`
	const market = `<div data-testid="bitrix24-license-market-card">
<h2 class="bitrix24-license__title">BitrixGPT + Маркетплейс</h2>
<div class="bitrix24-license__content-value">до 31.12.2030 <span>(доступ будет закрыт через 8 дней)</span></div>
<div class="bitrix24-license__desc-alert-title">1 января ваши приложения и интеграции станут недоступны</div>
</div>`
	for _, tt := range []struct {
		name, html, planError, marketDate string
	}{
		{"both", open + plan + market, "", "2030-12-31"},
		{"plan card missing", open + market, "product_missing", "2030-12-31"},
		{"plan card duplicated", open + plan + plan + market, "ambiguous_product_block", "2030-12-31"},
		{"plan has countdown", open + strings.Replace(plan, "до 21.05.2032", "осталось 5 дней", 1) + market, "end_date_missing", "2030-12-31"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCabinetHTML(strings.NewReader(tt.html + "</main>"))
			if err != nil {
				t.Fatal(err)
			}
			if got.PortalPlan.Error != tt.planError || got.Marketplace.PaidThroughDate != tt.marketDate ||
				got.Marketplace.NextChargeDate != "" || got.PortalPlan.NextChargeDate != "" {
				t.Error("unexpected terms for independent cabinet cards")
			}
			if tt.planError == "" &&
				(got.PortalPlan.Name != "Профессиональный" || got.PortalPlan.DisplayedEndDate != "2032-05-21" ||
					got.PortalPlan.PaidThroughDate != "") {
				t.Error("incorrect plan title or calendar date semantics")
			}
		})
	}
}
