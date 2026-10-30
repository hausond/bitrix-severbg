package workflow

import (
	"bitrix-auto/services/video-access/internal/domain/requests"
	"context"
	"strings"
	"testing"
)

// Email жильца на Gmail: сервис ничего не делает в IPEYE и письмом жильцу — только
// передаёт сотруднику (комментарий, дело «связаться с жильцом», стадия проверки).
func TestUnsupportedEmailDomainGoesToStaff(t *testing.T) {
	for name, addr := range map[string]string{"gmail": "noreply@Gmail.com", "googlemail": "noreply@googlemail.com"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.portal.email = addr
			h.portal.addDeal(1, "C5:NEW", nil)                                                 // документы в порядке, повторная заявка (PASS без Gmail)
			h.portal.addDeal(2, "C5:NEW", map[string]any{fEGRN: nil, fLogin: "TEST10_kv9001"}) // причина жильца
			e, st := h.engine()
			h.cycle(e)
			for _, id := range []int64{1, 2} {
				r := get(t, st, id)
				if r.Status != requests.StatusDone || r.Verdict != "REVIEW" || r.Route != requests.RouteStaff ||
					!contains(r.Reasons, ReasonEmailDomainUnsupported) {
					t.Fatalf("сделка %d: %+v", id, r)
				}
			}
			if len(h.rec.emails) != 0 || len(h.rec.passwords) != 0 || len(h.ip.Patches) != 0 {
				t.Fatalf("письма %d, пароли %d, PATCH IPEYE %d — должно быть 0", len(h.rec.emails), len(h.rec.passwords), len(h.ip.Patches))
			}
			if h.ip.Count("GET /users/members") != 0 {
				t.Fatal("IPEYE не нужен заявке, которая уходит сотруднику")
			}
			if len(h.rec.comments) != 2 || len(h.rec.todos) != 2 || len(h.rec.moves) != 2 {
				t.Fatalf("комментарии %d, дела %d, стадии %d", len(h.rec.comments), len(h.rec.todos), len(h.rec.moves))
			}
			if !strings.Contains(h.rec.todos[0].Title, "письма на Gmail не доходят") || !strings.Contains(h.rec.comments[0], "Gmail") {
				t.Fatalf("дело/комментарий: %q / %q", h.rec.todos[0].Title, h.rec.comments[0])
			}
		})
	}
}

// Email сменился на Gmail после проверки — письмо жильцу не уходит, заявка — сотруднику.
func TestUnsupportedEmailAfterCheck(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", map[string]any{fEGRN: nil})
	e, st := h.engine()
	r, _ := st.Create(context.Background(), 1, "live", "ipeye_access")
	r.Status, r.Verdict, r.Reasons, r.Route = requests.StatusEmailingResident, "REVIEW", []string{ReasonEGRNMissing}, requests.RouteResident
	if err := st.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	h.portal.email = "noreply@gmail.com"
	h.cycle(e)
	got := get(t, st, 1)
	if len(h.rec.emails) != 0 || got.Route != requests.RouteStaff || !contains(got.Reasons, ReasonEmailDomainUnsupported) {
		t.Fatalf("писем %d, заявка %+v", len(h.rec.emails), got)
	}
}
