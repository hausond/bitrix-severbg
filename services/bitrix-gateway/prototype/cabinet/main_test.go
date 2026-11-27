package main

import (
	"bitrix-auto/services/bitrix-gateway/internal/metrics"
	"testing"
)

func TestChromiumFixtures(t *testing.T) {
	plan := productObservation{Name: "Базовый", DisplayedEndDate: "2031-07-14"}
	market := productObservation{Name: marketplaceTitle, DisplayedEndDate: "2030-02-03", PaidThroughDate: "2030-02-03"}

	cases := []struct {
		fixture string
		plan    productObservation
		market  productObservation
	}{
		{"complete", plan, market},
		{"renamed", productObservation{Name: "Профессиональный", DisplayedEndDate: "2031-07-14"}, market},
		{"countdown", plan, productObservation{Error: "end_date_missing"}},
		{"missing", productObservation{Error: "product_missing"}, market},
		{"ambiguous", productObservation{Error: "ambiguous_end_date"}, market},
		{"invalid", productObservation{Error: "invalid_end_date"}, market},
		{"explicit-charge", productObservation{Name: "Базовый", DisplayedEndDate: "2031-07-14", NextChargeDate: "2031-07-13"}, market},
		{"foreign", productObservation{Error: "wrong_portal"}, productObservation{Error: "wrong_portal"}},
		{"expired", productObservation{Error: "session_expired"}, productObservation{Error: "session_expired"}},
		{"conflicting-cutoff", plan, productObservation{Name: marketplaceTitle, DisplayedEndDate: "2030-02-03", Error: "conflicting_access_cutoff"}},
		{"ambiguous-charge", plan, productObservation{Name: marketplaceTitle, DisplayedEndDate: "2030-02-03", PaidThroughDate: "2030-02-03", NextChargeError: "ambiguous_charge_date"}},
	}
	for _, c := range cases {
		t.Run(c.fixture, func(t *testing.T) {
			result, err := runFixture(c.fixture, metrics.New())
			if err != nil {
				t.Fatal(err)
			}
			if result.PortalPlan != c.plan {
				t.Errorf("portal plan: got %+v, want %+v", result.PortalPlan, c.plan)
			}
			if result.Marketplace != c.market {
				t.Errorf("marketplace: got %+v, want %+v", result.Marketplace, c.market)
			}
		})
	}
}

func TestFixtureDoesNotAcceptPortalURL(t *testing.T) {
	if _, err := runFixture("https://portal.example/settings/license.php", metrics.New()); err == nil {
		t.Fatal("fixture runner accepted a URL")
	}
}
