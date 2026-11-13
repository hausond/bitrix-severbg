package routers

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Выдуманные данные устройств: их быть не должно ни в журнале, ни в метриках, ни в аудите.
const (
	macOne   = "AA:BB:CC:00:00:01"
	macTwo   = "AA:BB:CC:00:00:02"
	hostOne  = "ivanov-kv15-example"
	ipOne    = "192.0.2.10"
	ipTwo    = "192.0.2.11"
	collects = "router_collect"
)

// fakeCollector — поддельный исполнитель сбора: запоминает цели, ответ — функция fn.
type fakeCollector struct {
	mu      sync.Mutex
	targets []routeros.Target
	fn      func(routeros.Target) (routeros.CollectResult, error)
	// sections — разделы, которые вернёт Refresh.
	sections []domain.RouterSectionSave
}

func (f *fakeCollector) Collect(_ context.Context, t routeros.Target) (routeros.CollectResult, error) {
	f.mu.Lock()
	f.targets = append(f.targets, t)
	fn := f.fn
	f.mu.Unlock()
	return fn(t)
}

// Refresh в тестах — тот же ответ, что у Collect (разделы подставляет refreshSections, если задан).
func (f *fakeCollector) Refresh(ctx context.Context, t routeros.Target) (routeros.CollectResult, error) {
	res, err := f.Collect(ctx, t)
	if err == nil && f.sections != nil {
		res.Sections = f.sections
	}
	return res, err
}

func (f *fakeCollector) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.targets)
}

func okSources() []domain.SourceReport {
	return []domain.SourceReport{
		{Source: domain.SourceDHCP, Status: domain.SourceOK, Records: 2},
		{Source: domain.SourceARP, Status: domain.SourceOK, Records: 1},
		{Source: domain.SourceBridge, Status: domain.SourceOK, Records: 1},
		{Source: domain.SourceNeighbor, Status: domain.SourceOK, Records: 1},
	}
}

func okRaw() domain.RawSnapshot {
	secs := int64(5)
	return domain.RawSnapshot{
		Leases: []domain.RawLease{
			{MAC: macOne, Address: ipOne, Hostname: hostOne, Status: "bound", LastSeenRaw: "5s", LastSeenSecs: &secs},
			{MAC: macTwo, Address: ipTwo, Status: "waiting"},
		},
		ARP:       []domain.RawARP{{MAC: macOne, Address: ipOne, Interface: "bridge1", Status: "reachable", Complete: true}},
		Bridge:    []domain.RawBridgeHost{{MAC: macOne, Interface: "ether3"}},
		Neighbors: []domain.RawNeighbor{{MAC: "AA:BB:CC:11:00:01", Address: "192.0.2.2", Identity: "switch-example"}},
	}
}

func okCollect(routeros.Target) (routeros.CollectResult, error) {
	return routeros.CollectResult{Result: okResult(), Raw: okRaw(), Sources: okSources()}, nil
}

func collectAuthFailed(routeros.Target) (routeros.CollectResult, error) {
	return routeros.CollectResult{Result: routeros.Result{Fingerprint: fpOld}},
		&routeros.Error{Code: routeros.CodeAuthFailed, Err: errors.New("ssh: unable to authenticate")}
}

func newCollectEnv(t *testing.T, mod func(*Options)) (*env, *fakeCollector) {
	t.Helper()
	col := &fakeCollector{fn: okCollect}
	e := newEnv(t, func(o *Options) {
		o.Collector = col
		o.StoreHostnames = true
		if mod != nil {
			mod(o)
		}
	})
	return e, col
}

func (e *env) clients(id string) []store.ClientHit {
	e.t.Helper()
	hits, err := e.st.ListRouterClients(context.Background(), store.ClientFilter{RouterID: id, IncludeLocal: true, Limit: 100})
	if err != nil {
		e.t.Fatal(err)
	}
	return hits
}

func TestCollectOKReplacesSnapshot(t *testing.T) {
	e, col := newCollectEnv(t, nil)
	id := e.add(pwOne)
	res, err := e.svc.Collect(context.Background(), who, id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Run.Result != domain.CollectOK || !res.SnapshotReplaced || res.Run.Clients != 2 || res.Run.ActiveClients != 1 || res.Run.Neighbors != 1 {
		t.Fatalf("итог: %+v replaced=%v", res.Run, res.SnapshotReplaced)
	}
	r := res.Router
	if r.State != domain.RouterOK || r.HostKeyFingerprint != fpOld || r.ClientsCount != 2 || r.ActiveClientsCount != 1 ||
		r.NeighborsCount != 1 || r.CollectResult != domain.CollectOK || r.LastCollectedAt == nil {
		t.Fatalf("роутер: %+v", r)
	}
	if col.calls() != 1 || e.chk.calls() != 0 {
		t.Fatalf("вызовов: сбор %d, проверка %d", col.calls(), e.chk.calls())
	}
	hits := e.clients(id)
	if len(hits) != 2 || hits[0].MAC != macOne || hits[0].Hostname != hostOne || !hits[0].Active || hits[1].Active {
		t.Fatalf("устройства: %+v", hits)
	}
	acts := strings.Join(e.auditActions(id), ",")
	if !strings.Contains(acts, collects+":ok") || !strings.Contains(acts, "router_host_key_pinned") {
		t.Fatalf("аудит: %s", acts)
	}
}

// Данные устройств не попадают в журнал, аудит и метрики.
func TestCollectNoDeviceDataInLogsAuditMetrics(t *testing.T) {
	e, _ := newCollectEnv(t, nil)
	id := e.add(pwOne)
	if _, err := e.svc.Collect(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	all.WriteString(e.logs.String())
	if err := e.reg.WriteText(&all); err != nil {
		t.Fatal(err)
	}
	items, err := e.st.ListAudit(context.Background(), store.AuditFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		all.WriteString(it.Action + " " + it.Detail + " " + it.MachineID + "\n")
	}
	text := all.String()
	for _, leak := range []string{macOne, macTwo, hostOne, ipOne, ipTwo, "AA:BB:CC", "192.0.2", pwOne, userValue, nameValue, "198.51.100"} {
		if strings.Contains(text, leak) {
			t.Fatalf("в журнале, аудите или метриках есть %q", leak)
		}
	}
	if !strings.Contains(text, id) {
		t.Fatal("идентификатор роутера в журнале нужен")
	}
}

func TestCollectStoreHostnamesOff(t *testing.T) {
	e, _ := newCollectEnv(t, func(o *Options) { o.StoreHostnames = false })
	id := e.add(pwOne)
	if _, err := e.svc.Collect(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	for _, h := range e.clients(id) {
		if h.Hostname != "" {
			t.Fatal("имя хоста сохранено при выключенном PC_ADMIN_ROUTER_STORE_HOSTNAMES")
		}
	}
}

func TestCollectGuards(t *testing.T) {
	ctx := context.Background()
	t.Run("без пароля", func(t *testing.T) {
		e, col := newCollectEnv(t, nil)
		id := e.add("")
		if _, err := e.svc.Collect(ctx, who, id); !errors.Is(err, ErrNoPassword) || col.calls() != 0 {
			t.Fatalf("ошибка %v, вызовов %d", err, col.calls())
		}
	})
	t.Run("пауза", func(t *testing.T) {
		e, col := newCollectEnv(t, nil)
		col.fn = collectAuthFailed
		id := e.add(pwOne)
		res, err := e.svc.Collect(ctx, who, id)
		if err != nil || res.Router.State != domain.RouterPaused || res.Run.Result != domain.CollectFailed ||
			res.Run.ErrorCode != domain.RouterErrAuthFailed {
			t.Fatalf("итог %+v %v", res.Run, err)
		}
		e.advance(24 * time.Hour)
		for i := 0; i < 3; i++ {
			if _, err := e.svc.Collect(ctx, who, id); !errors.Is(err, ErrPaused) {
				t.Fatalf("повтор %d: %v", i, err)
			}
			if _, err := e.svc.Check(ctx, who, id); !errors.Is(err, ErrPaused) {
				t.Fatalf("проверка %d: %v", i, err)
			}
		}
		if col.calls() != 1 || e.chk.calls() != 0 {
			t.Fatalf("после паузы подключались: сбор %d, проверка %d", col.calls(), e.chk.calls())
		}
	})
	t.Run("интервал общий с проверкой", func(t *testing.T) {
		e, col := newCollectEnv(t, nil)
		id := e.add(pwOne)
		if _, err := e.svc.Check(ctx, who, id); err != nil {
			t.Fatal(err)
		}
		var soon *TooSoonError
		if _, err := e.svc.Collect(ctx, who, id); !errors.As(err, &soon) || col.calls() != 0 {
			t.Fatalf("сбор сразу после проверки: %v", err)
		}
		e.advance(61 * time.Second)
		if _, err := e.svc.Collect(ctx, who, id); err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.Check(ctx, who, id); !errors.As(err, &soon) {
			t.Fatalf("проверка сразу после сбора: %v", err)
		}
		if _, err := e.svc.Collect(ctx, who, id); !errors.As(err, &soon) {
			t.Fatalf("повторный сбор: %v", err)
		}
	})
	t.Run("без исполнителя", func(t *testing.T) {
		e := newEnv(t, nil)
		id := e.add(pwOne)
		if _, err := e.svc.Collect(ctx, who, id); !errors.Is(err, ErrCollectDisabled) {
			t.Fatalf("ошибка %v", err)
		}
		if _, err := e.svc.StartCollectBatch(ctx, who, []string{id}); !errors.Is(err, ErrCollectDisabled) {
			t.Fatalf("пачка: %v", err)
		}
	})
	t.Run("нет роутера", func(t *testing.T) {
		e, _ := newCollectEnv(t, nil)
		if _, err := e.svc.Collect(ctx, who, "00000000-0000-7000-8000-000000000000"); !errors.Is(err, store.ErrRouterNotFound) {
			t.Fatalf("ошибка %v", err)
		}
	})
}

// Один сеанс на роутер: пока идёт сбор, ни второй сбор, ни проверка не подключаются.
func TestCollectOneSessionPerRouter(t *testing.T) {
	e, col := newCollectEnv(t, nil)
	id := e.add(pwOne)
	enter, release := make(chan struct{}), make(chan struct{})
	col.fn = func(routeros.Target) (routeros.CollectResult, error) {
		close(enter)
		<-release
		return okCollect(routeros.Target{})
	}
	done := make(chan error, 1)
	go func() { _, err := e.svc.Collect(context.Background(), who, id); done <- err }()
	<-enter
	if _, err := e.svc.Collect(context.Background(), who, id); !errors.Is(err, ErrCollectInProgress) {
		t.Fatalf("второй сбор: %v", err)
	}
	if _, err := e.svc.Check(context.Background(), who, id); !errors.Is(err, ErrCheckInProgress) {
		t.Fatalf("проверка во время сбора: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if col.calls() != 1 || e.chk.calls() != 0 {
		t.Fatalf("вызовов: сбор %d, проверка %d", col.calls(), e.chk.calls())
	}
}

// Частичный сбой: прежний снимок цел, итог partial.
func TestCollectPartialKeepsSnapshot(t *testing.T) {
	e, col := newCollectEnv(t, nil)
	id := e.add(pwOne)
	ctx := context.Background()
	if _, err := e.svc.Collect(ctx, who, id); err != nil {
		t.Fatal(err)
	}
	first := e.get(id)
	e.advance(2 * time.Minute)
	col.fn = func(routeros.Target) (routeros.CollectResult, error) {
		src := okSources()
		src[1] = domain.SourceReport{Source: domain.SourceARP, Status: domain.SourceFailed, ErrorCode: "timeout"}
		raw := okRaw()
		raw.Leases = raw.Leases[:1] // другой состав: в базу попадать не должен
		return routeros.CollectResult{Result: okResult(), Raw: raw, Sources: src}, nil
	}
	res, err := e.svc.Collect(ctx, who, id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Run.Result != domain.CollectPartial || res.SnapshotReplaced || res.Run.Clients != 2 || res.Run.SnapshotAt == nil ||
		!res.Run.SnapshotAt.Equal(*first.LastCollectedAt) {
		t.Fatalf("итог: %+v replaced=%v", res.Run, res.SnapshotReplaced)
	}
	if n := len(e.clients(id)); n != 2 {
		t.Fatalf("прежний снимок затёрт: %d устройств", n)
	}
	if st := res.Router; st.State != domain.RouterOK || st.CollectResult != domain.CollectPartial {
		t.Fatalf("роутер: %+v", st)
	}
	if acts := strings.Join(e.auditActions(id), ","); !strings.Contains(acts, collects+":error") {
		t.Fatalf("аудит: %s", acts)
	}
}

func TestCollectAllSourcesFailedKeepsSnapshot(t *testing.T) {
	e, col := newCollectEnv(t, nil)
	id := e.add(pwOne)
	ctx := context.Background()
	if _, err := e.svc.Collect(ctx, who, id); err != nil {
		t.Fatal(err)
	}
	e.advance(2 * time.Minute)
	col.fn = func(routeros.Target) (routeros.CollectResult, error) {
		var src []domain.SourceReport
		for _, s := range okSources() {
			src = append(src, domain.SourceReport{Source: s.Source, Status: domain.SourceFailed, ErrorCode: "command_failed"})
		}
		return routeros.CollectResult{Result: okResult(), Sources: src}, nil
	}
	res, err := e.svc.Collect(ctx, who, id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Run.Result != domain.CollectFailed || res.Run.ErrorCode != "command_failed" || res.SnapshotReplaced {
		t.Fatalf("итог: %+v", res.Run)
	}
	if n := len(e.clients(id)); n != 2 {
		t.Fatalf("снимок затёрт: %d", n)
	}
}

func TestCollectTimeoutIsRecorded(t *testing.T) {
	e, col := newCollectEnv(t, nil)
	col.fn = func(routeros.Target) (routeros.CollectResult, error) {
		return routeros.CollectResult{}, &routeros.Error{Code: routeros.CodeTimeout, Err: errors.New("i/o timeout")}
	}
	id := e.add(pwOne)
	res, err := e.svc.Collect(context.Background(), who, id)
	var te *TimeoutError
	if !errors.As(err, &te) {
		t.Fatalf("ошибка %v", err)
	}
	if res.Router.State != domain.RouterUnreachable || res.Run.Result != domain.CollectFailed || res.Run.ErrorCode != domain.RouterErrTimeout {
		t.Fatalf("итог: %+v / %+v", res.Run, res.Router)
	}
}

func waitCollectBatch(t *testing.T, s *Service) BatchStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st := s.CollectBatchStatus(); !st.Running {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("пачка не завершилась")
	return BatchStatus{}
}

func TestCollectBatchStopsAfterTwoAuthFailures(t *testing.T) {
	e, col := newCollectEnv(t, nil)
	col.fn = collectAuthFailed
	ids := []string{e.add(pwOne), e.add(pwOne), e.add(pwOne), e.add(pwOne)}
	acc, err := e.svc.StartCollectBatch(context.Background(), who, ids)
	if err != nil || acc.Accepted != 4 {
		t.Fatalf("приём: %+v %v", acc, err)
	}
	st := waitCollectBatch(t, e.svc)
	if st.Kind != BatchCollect || st.StoppedReason != StopAuthFailedTwice || st.Checked != 2 || st.Failed != 2 || st.Skipped != 2 {
		t.Fatalf("пачка: %+v", st)
	}
	if col.calls() != 2 {
		t.Fatalf("после двух ошибок входа подключались: %d", col.calls())
	}
	if k := e.svc.BatchStatus().Kind; k != BatchCheck {
		t.Fatalf("вид пачки проверок: %q", k)
	}
	if e.svc.BatchStatus().Total != 0 {
		t.Fatal("статус пачки проверок затёрт сбором")
	}
}

func TestCollectBatchCountsAndBlocksOtherBatch(t *testing.T) {
	e, col := newCollectEnv(t, nil)
	ok, noPw := e.add(pwOne), e.add("")
	enter, release := make(chan struct{}), make(chan struct{})
	col.fn = func(routeros.Target) (routeros.CollectResult, error) {
		close(enter)
		<-release
		return okCollect(routeros.Target{})
	}
	acc, err := e.svc.StartCollectBatch(context.Background(), who, []string{ok, noPw})
	if err != nil || acc.Accepted != 1 || acc.SkippedNoPassword != 1 {
		t.Fatalf("приём: %+v %v", acc, err)
	}
	<-enter
	if _, err := e.svc.StartBatch(context.Background(), who, []string{ok}); !errors.Is(err, ErrBatchRunning) {
		t.Fatalf("пачка проверок поверх пачки сбора: %v", err)
	}
	if _, err := e.svc.StartCollectBatch(context.Background(), who, []string{ok}); !errors.Is(err, ErrBatchRunning) {
		t.Fatalf("вторая пачка сбора: %v", err)
	}
	close(release)
	st := waitCollectBatch(t, e.svc)
	if st.OK != 1 || st.Failed != 0 || st.Checked != 1 || st.Total != 1 {
		t.Fatalf("пачка: %+v", st)
	}
	// После пачки сбора можно запустить пачку проверок.
	e.advance(2 * time.Minute)
	if _, err := e.svc.StartBatch(context.Background(), who, []string{ok}); err != nil {
		t.Fatalf("пачка проверок после сбора: %v", err)
	}
	waitBatch(t, e.svc)
}
