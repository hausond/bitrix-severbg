package routers

import (
	"context"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/store"
)

// После записи из панели сохраняются оба снимка: «до» (pre-change) и «после» (post-change). Автоопрос не считает
// ожидаемое изменение внешним: событие router_config_changed создаётся только по снимкам manual и scheduled.
func TestWriteSavesPostChangeSnapshot(t *testing.T) {
	e := newWEnv(t, nil)
	e.w.postText = "/ip address\nadd address=192.0.2.9/24\n"
	id := e.ready(pwOne)
	if _, err := e.svc.DHCPLease(context.Background(), who, id, leaseReq); err != nil {
		t.Fatal(err)
	}
	snaps, err := e.st.ListConfigSnapshots(context.Background(), id)
	if err != nil || len(snaps) != 2 {
		t.Fatalf("снимки: %d %v", len(snaps), err)
	}
	reasons := map[string]bool{}
	for _, s := range snaps {
		reasons[s.Reason] = true
	}
	if !reasons[domain.ConfigReasonPreChange] || !reasons[domain.ConfigReasonPostChange] {
		t.Fatalf("причины снимков: %v", reasons)
	}
	if evs, _ := e.st.ListEvents(context.Background(), store.EventFilter{RouterID: id}); len(evs) != 0 {
		t.Fatalf("запись из панели не создаёт событий: %+v", evs)
	}
}

// Без снимка после записи (старое поведение) работает как раньше: остаётся только снимок «до».
func TestWriteWithoutPostChangeKeepsPreChangeOnly(t *testing.T) {
	e := newWEnv(t, nil)
	id := e.ready(pwOne)
	if _, err := e.svc.DHCPLease(context.Background(), who, id, leaseReq); err != nil {
		t.Fatal(err)
	}
	snaps, _ := e.st.ListConfigSnapshots(context.Background(), id)
	if len(snaps) != 1 || snaps[0].Reason != domain.ConfigReasonPreChange {
		t.Fatalf("снимки: %+v", snaps)
	}
}
