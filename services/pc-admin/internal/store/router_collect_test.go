package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

func collectRec() domain.AuditRecord {
	return domain.AuditRecord{Actor: "tester", Caller: "test", RequestID: "req-example", Action: domain.ActionRouterCollect, Result: domain.ResultOK}
}

func okOutcome() domain.RouterCheckOutcome {
	return domain.RouterCheckOutcome{OK: true, Authenticated: true, Fingerprint: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		Identity: "router-example", Model: "hEX", ROSVersion: "7.14"}
}

func mac(i int) string { return fmt.Sprintf("AA:BB:CC:%02X:%02X:%02X", i>>16&0xff, i>>8&0xff, i&0xff) }

func client(i int, now time.Time) domain.RouterClient {
	return domain.RouterClient{MAC: mac(i), LeaseAddress: fmt.Sprintf("192.0.2.%d", i%250+1), ARPAddress: fmt.Sprintf("192.0.2.%d", i%250+1),
		Hostname: fmt.Sprintf("Host-Example-%d", i), DHCPStatus: "bound", Interface: "ether3", Sources: []string{"dhcp", "arp"},
		Active: i%2 == 0, FirstSeenAt: now, LastCollectedAt: now}
}

func snapshot(now time.Time, ids ...int) *domain.RouterSnapshot {
	s := &domain.RouterSnapshot{Neighbors: []domain.RouterNeighbor{{MAC: "AA:BB:CC:11:00:01", Interface: "ether1", Identity: "sw-example"}}}
	for _, i := range ids {
		s.Clients = append(s.Clients, client(i, now))
	}
	return s
}

func runOK(now time.Time) domain.CollectRun {
	return domain.CollectRun{Result: domain.CollectOK, StartedAt: now, FinishedAt: now,
		Sources: []domain.SourceReport{{Source: domain.SourceDHCP, Status: domain.SourceOK, Records: 3}}}
}

func saveCollect(t *testing.T, s *Store, id string, snap *domain.RouterSnapshot, run domain.CollectRun, now time.Time) (domain.Router, domain.CollectRun) {
	t.Helper()
	r, got, err := s.SaveRouterCollect(context.Background(), id, domain.RouterCollectSave{Outcome: okOutcome(), Run: run, Snapshot: snap}, now, collectRec())
	if err != nil {
		t.Fatal(err)
	}
	return r, got
}

func list(t *testing.T, s *Store, f ClientFilter) []ClientHit {
	t.Helper()
	if f.Limit == 0 {
		f.Limit = 1000
	}
	hits, err := s.ListRouterClients(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	return hits
}

func TestSaveRouterCollectReplacesSnapshotAndCountsExcludeLocal(t *testing.T) {
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	snap := snapshot(t0, 1, 2, 3)
	snap.Clients[2].IsRouterIface = true
	r, run := saveCollect(t, s, "r1", snap, runOK(t0), t0)
	if run.Clients != 2 || r.ClientsCount != 2 || r.NeighborsCount != 1 || r.CollectResult != domain.CollectOK || r.LastCollectedAt == nil ||
		run.SnapshotAt == nil {
		t.Fatalf("итог: %+v / %+v", run, r)
	}
	if n := len(list(t, s, ClientFilter{RouterID: "r1"})); n != 2 {
		t.Fatalf("без собственных интерфейсов: %d", n)
	}
	if n := len(list(t, s, ClientFilter{RouterID: "r1", IncludeLocal: true})); n != 3 {
		t.Fatalf("с собственными интерфейсами: %d", n)
	}
	// Замена: новый состав вытесняет прежний целиком.
	saveCollect(t, s, "r1", snapshot(t0.Add(time.Hour), 2, 4), runOK(t0.Add(time.Hour)), t0.Add(time.Hour))
	got := list(t, s, ClientFilter{RouterID: "r1"})
	if len(got) != 2 || got[0].MAC != mac(2) || got[1].MAC != mac(4) {
		t.Fatalf("после замены: %+v", got)
	}
}

func TestSaveRouterCollectKeepsFirstSeen(t *testing.T) {
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	saveCollect(t, s, "r1", snapshot(t0, 1, 2), runOK(t0), t0)
	later := t0.Add(48 * time.Hour)
	saveCollect(t, s, "r1", snapshot(later, 2, 3), runOK(later), later)
	byMAC := map[string]ClientHit{}
	for _, h := range list(t, s, ClientFilter{RouterID: "r1"}) {
		byMAC[h.MAC] = h
	}
	if !byMAC[mac(2)].FirstSeenAt.Equal(t0) || !byMAC[mac(2)].LastCollectedAt.Equal(later) {
		t.Fatalf("устройство 2: first=%v last=%v", byMAC[mac(2)].FirstSeenAt, byMAC[mac(2)].LastCollectedAt)
	}
	if !byMAC[mac(3)].FirstSeenAt.Equal(later) {
		t.Fatalf("новое устройство: first=%v", byMAC[mac(3)].FirstSeenAt)
	}
	if _, ok := byMAC[mac(1)]; ok {
		t.Fatal("пропавшее устройство осталось")
	}
}

// Ошибка посреди записи снимка откатывает всё: прежний снимок и состояние роутера целы.
func TestSaveRouterCollectAtomicRollback(t *testing.T) {
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	saveCollect(t, s, "r1", snapshot(t0, 1, 2), runOK(t0), t0)
	before, _ := s.GetRouter(context.Background(), "r1")
	bad := snapshot(t0.Add(time.Hour), 5, 6, 7)
	badVID := -1 // отрицательный VID нарушает CHECK на последней вставке
	bad.Clients[2].VID = &badVID
	_, _, err := s.SaveRouterCollect(context.Background(), "r1", domain.RouterCollectSave{Outcome: okOutcome(), Run: runOK(t0.Add(time.Hour)),
		Snapshot: bad}, t0.Add(time.Hour), collectRec())
	if err == nil {
		t.Fatal("ожидалась ошибка записи")
	}
	got := list(t, s, ClientFilter{RouterID: "r1"})
	if len(got) != 2 || got[0].MAC != mac(1) {
		t.Fatalf("прежний снимок повреждён: %+v", got)
	}
	after, _ := s.GetRouter(context.Background(), "r1")
	if after.ClientsCount != before.ClientsCount || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("состояние роутера изменилось: %+v → %+v", before, after)
	}
	if nb, _ := s.ListRouterNeighbors(context.Background(), "r1"); len(nb) != 1 {
		t.Fatalf("соседи: %+v", nb)
	}
}

func TestSaveRouterCollectWithoutSnapshotCarriesOldNumbers(t *testing.T) {
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	_, first := saveCollect(t, s, "r1", snapshot(t0, 1, 2, 3), runOK(t0), t0)
	later := t0.Add(time.Hour)
	run := domain.CollectRun{Result: domain.CollectPartial, StartedAt: later, FinishedAt: later,
		Sources: []domain.SourceReport{{Source: domain.SourceARP, Status: domain.SourceFailed, ErrorCode: "timeout"}}, ParseSkipped: 4}
	r, got := saveCollect(t, s, "r1", nil, run, later)
	if got.Result != domain.CollectPartial || got.Clients != 3 || got.SnapshotAt == nil || !got.SnapshotAt.Equal(*first.SnapshotAt) ||
		got.ParseSkipped != 4 || len(got.Sources) != 1 || got.Sources[0].ErrorCode != "timeout" {
		t.Fatalf("прогон: %+v", got)
	}
	if r.CollectResult != domain.CollectPartial || r.ClientsCount != 3 || r.LastCollectedAt == nil || !r.LastCollectedAt.Equal(later) {
		t.Fatalf("роутер: %+v", r)
	}
	again, err := s.GetCollectRun(context.Background(), "r1")
	if err != nil || again.Result != domain.CollectPartial || len(again.Sources) != 1 {
		t.Fatalf("чтение прогона: %+v %v", again, err)
	}
}

func TestGetCollectRunErrors(t *testing.T) {
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	if _, err := s.GetCollectRun(context.Background(), "r1"); !errors.Is(err, ErrNoCollectRun) {
		t.Fatalf("сборов не было: %v", err)
	}
	if _, err := s.GetCollectRun(context.Background(), "нет"); !errors.Is(err, ErrRouterNotFound) {
		t.Fatalf("нет роутера: %v", err)
	}
	if _, err := s.ListRouterClients(context.Background(), ClientFilter{RouterID: "нет"}); !errors.Is(err, ErrRouterNotFound) {
		t.Fatalf("список без роутера: %v", err)
	}
	if _, err := s.ListRouterNeighbors(context.Background(), "нет"); !errors.Is(err, ErrRouterNotFound) {
		t.Fatalf("соседи без роутера: %v", err)
	}
}

func TestRouterDeleteCascadesCollectData(t *testing.T) {
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	mustCreateRouter(t, s, newRouter("r2", "203.0.113.2", 22), rtPwOne)
	saveCollect(t, s, "r1", snapshot(t0, 1, 2), runOK(t0), t0)
	saveCollect(t, s, "r2", snapshot(t0, 1), runOK(t0), t0)
	if err := s.DeleteRouter(context.Background(), "r1", t0, routerRec(domain.ActionRouterDelete)); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"router_clients", "router_neighbors", "router_collect_runs"} {
		var n int
		if err := s.db.QueryRow("SELECT count(*) FROM " + table + " WHERE router_id = 'r1'").Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s: осталось %d строк (%v)", table, n, err)
		}
	}
	if n := len(list(t, s, ClientFilter{RouterID: "r2"})); n != 1 {
		t.Fatalf("данные другого роутера: %d", n)
	}
}

func TestSearchRouterClients(t *testing.T) {
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	mustCreateRouter(t, s, newRouter("r2", "203.0.113.2", 22), rtPwOne)
	a, b := snapshot(t0, 1, 2, 3), snapshot(t0, 3, 20)
	a.Clients[0].Hostname = "ИВАНОВ-КВ15"
	a.Clients[0].ARPAddress, a.Clients[0].LeaseAddress = "10.20.30.40", "10.20.30.41"
	a.Clients[2].IsRouterIface = true
	saveCollect(t, s, "r1", a, runOK(t0), t0)
	saveCollect(t, s, "r2", b, runOK(t0), t0)

	search := func(q string, f ClientFilter) []ClientHit {
		sr, err := domain.ParseClientSearch(q)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		f.Search = sr
		return list(t, s, f)
	}
	if hits := search("bb:cc:00:00:03", ClientFilter{}); len(hits) != 1 || hits[0].RouterID != "r2" {
		t.Fatalf("MAC целиком (устройство r1 — собственный интерфейс, не ищется): %+v", hits)
	}
	if hits := search("aabbcc", ClientFilter{}); len(hits) != 4 {
		t.Fatalf("фрагмент MAC aabbcc: %d", len(hits))
	}
	if hits := search("10.20.30.", ClientFilter{}); len(hits) != 1 || hits[0].MAC != mac(1) {
		t.Fatalf("начало IP: %+v", hits)
	}
	if hits := search("10.20.30.41", ClientFilter{}); len(hits) != 1 {
		t.Fatalf("IP из аренды: %+v", hits)
	}
	if hits := search("10.20.30.5", ClientFilter{}); len(hits) != 0 {
		t.Fatalf("чужой IP: %+v", hits)
	}
	if hits := search("иванов", ClientFilter{}); len(hits) != 1 || hits[0].RouterName == "" {
		t.Fatalf("имя без учёта регистра (кириллица): %+v", hits)
	}
	if hits := search("host-example-20", ClientFilter{}); len(hits) != 1 || hits[0].RouterID != "r2" {
		t.Fatalf("имя: %+v", hits)
	}
	if hits := search("bbcc", ClientFilter{RouterID: "r2"}); len(hits) != 2 {
		t.Fatalf("только r2: %d", len(hits))
	}
	if hits := search("bbcc", ClientFilter{Source: "bridge"}); len(hits) != 0 {
		t.Fatalf("источник bridge: %d", len(hits))
	}
	if hits := search("bbcc", ClientFilter{Source: "dhcp"}); len(hits) != 4 {
		t.Fatalf("источник dhcp: %d", len(hits))
	}
	yes := true
	if hits := search("bbcc", ClientFilter{Active: &yes}); len(hits) != 2 {
		t.Fatalf("активные (чётные индексы): %d", len(hits))
	}
	// Страницы по курсору идут без повторов и пропусков.
	var seen []string
	cur := domain.ClientCursor{}
	for i := 0; i < 10; i++ {
		page := search("bbcc", ClientFilter{After: cur, Limit: 2})
		for _, h := range page {
			seen = append(seen, h.RouterID+"/"+h.MAC)
		}
		if len(page) < 2 {
			break
		}
		cur = domain.ClientCursor{RouterID: page[1].RouterID, MAC: page[1].MAC}
	}
	if len(seen) != 4 || seen[0] >= seen[1] || seen[1] >= seen[2] || seen[2] >= seen[3] {
		t.Fatalf("страницы: %v", seen)
	}
}

// Без имён хостов (PC_ADMIN_ROUTER_STORE_HOSTNAMES=false) в базе нет ни имени, ни его копии для поиска.
func TestSnapshotWithoutHostnamesStoresNoNames(t *testing.T) {
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	snap := snapshot(t0, 1, 2)
	for i := range snap.Clients {
		snap.Clients[i].Hostname = ""
	}
	saveCollect(t, s, "r1", snap, runOK(t0), t0)
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM router_clients WHERE hostname IS NOT NULL OR hostname_lc IS NOT NULL").Scan(&n); err != nil || n != 0 {
		t.Fatalf("имён в базе: %d %v", n, err)
	}
}

// 28 роутеров по 3000 устройств: замена снимка и сквозной поиск укладываются в разумное время.
func TestCollectPerformance28x3000(t *testing.T) {
	if testing.Short() {
		t.Skip("долгий тест")
	}
	s := open(t)
	const routers, perRouter = 28, 3000
	start := time.Now()
	for r := 0; r < routers; r++ {
		id := fmt.Sprintf("r%02d", r)
		mustCreateRouter(t, s, newRouter(id, fmt.Sprintf("203.0.113.%d", r+1), 22), rtPwOne)
		ids := make([]int, perRouter)
		for i := range ids {
			ids[i] = r*perRouter + i
		}
		saveCollect(t, s, id, snapshot(t0, ids...), runOK(t0), t0)
	}
	fill := time.Since(start)
	// Повторная замена одного роутера (со сверкой first_seen).
	t1 := time.Now()
	ids := make([]int, perRouter)
	for i := range ids {
		ids[i] = i
	}
	saveCollect(t, s, "r00", snapshot(t0.Add(time.Hour), ids...), runOK(t0.Add(time.Hour)), t0.Add(time.Hour))
	replace := time.Since(t1)
	t2 := time.Now()
	for _, q := range []string{"aabbcc0100", "192.0.2.1", "host-example-4242"} {
		sr, err := domain.ParseClientSearch(q)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.ListRouterClients(context.Background(), ClientFilter{Search: sr, Limit: 101}); err != nil {
			t.Fatal(err)
		}
	}
	search := time.Since(t2)
	rs, err := s.ListRouters(context.Background(), RouterFilter{Limit: 100})
	if err != nil || len(rs) != routers || rs[0].ClientsCount != perRouter {
		t.Fatalf("список роутеров: %d %v", len(rs), err)
	}
	t.Logf("28×3000: заполнение %v, замена одного снимка %v, три поиска %v", fill, replace, search)
	if raceEnabled {
		return // под -race пороги по времени не проверяются (замедление в разы)
	}
	if replace > 5*time.Second || search > 5*time.Second {
		t.Fatalf("слишком медленно: замена %v, поиск %v", replace, search)
	}
}

// Миграция 0014 поверх базы 10.18a: роутеры и их данные целы, новые таблицы пусты.
func TestMigration0014KeepsRouters(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pc-admin.db")
	s := openAt(t, path, testBox(t))
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	if _, err := s.SaveRouterCheck(ctx, "r1", okOutcome(), t0, routerRec(domain.ActionRouterCheck)); err != nil {
		t.Fatal(err)
	}
	before, _ := s.GetRouter(ctx, "r1")
	rawBefore, _ := rawRouterPassword(t, s, "r1")
	for _, q := range []string{"DROP TABLE router_clients", "DROP TABLE router_neighbors", "DROP TABLE router_collect_runs",
		"DROP TABLE router_events", "DROP TABLE router_poll_state", "DROP TABLE router_poller_state",
		"ALTER TABLE routers DROP COLUMN poll_enabled",
		"DELETE FROM schema_migrations WHERE version IN ('0014_router_collect', '0017_router_poll')"} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Close()

	s2 := openAt(t, path, testBox(t))
	after, err := s2.GetRouter(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if after.Identity != before.Identity || after.HostKeyFingerprint != before.HostKeyFingerprint || after.State != before.State ||
		after.ClientsCount != 0 || after.LastCollectedAt != nil || after.CollectResult != "" {
		t.Fatalf("роутер после миграции: %+v (было %+v)", after, before)
	}
	if rawAfter, _ := rawRouterPassword(t, s2, "r1"); rawAfter != rawBefore {
		t.Fatal("миграция изменила пароль роутера")
	}
	saveCollect(t, s2, "r1", snapshot(t0, 1), runOK(t0), t0)
	if n := len(list(t, s2, ClientFilter{RouterID: "r1"})); n != 1 {
		t.Fatalf("устройства после миграции: %d", n)
	}
	// Повторное открытие — миграции идемпотентны.
	_ = s2.Close()
	s3 := openAt(t, path, testBox(t))
	if n := len(list(t, s3, ClientFilter{RouterID: "r1"})); n != 1 {
		t.Fatalf("после повторного открытия: %d", n)
	}
	if !strings.HasPrefix(rawBefore, "v1:") {
		t.Fatal("пароль не зашифрован")
	}
}
