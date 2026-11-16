package routers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Выдуманные тексты: ни в журнале сервиса, ни в аудите, ни в метриках их быть не должно.
const (
	cfgLineOne = "/ip address add address=192.0.2.1/24 interface=ether2 comment=\"Иванов Иван Иванович\""
	cfgLineTwo = "/ip dhcp-server lease add address=192.0.2.50 mac-address=AA:BB:CC:00:00:09"
	logLine    = "12:00:00 system,info,account user ivanov-example logged in from 192.0.2.77 via ssh"
)

// fakeTools — поддельные экспорт, журнал и список своих правил NAT.
type fakeTools struct {
	mu         sync.Mutex
	exports    int
	logs       int
	natList    int
	filterList int
	addrList   int
	export     func() (routeros.ExportResult, error)
	logFn      func(domain.LogRequest) (routeros.LogResult, error)
	ownedFn    func() (routeros.OwnedNATResult, error)
	filterFn   func() (routeros.FilterRulesResult, error)
	addrFn     func(string) (routeros.AddrEntriesResult, error)
	lastReq    domain.LogRequest
}

func (f *fakeTools) Export(context.Context, routeros.Target) (routeros.ExportResult, error) {
	f.mu.Lock()
	f.exports++
	fn := f.export
	f.mu.Unlock()
	return fn()
}

func (f *fakeTools) Log(_ context.Context, _ routeros.Target, req domain.LogRequest) (routeros.LogResult, error) {
	f.mu.Lock()
	f.logs++
	f.lastReq = req
	fn := f.logFn
	f.mu.Unlock()
	return fn(req)
}

func (f *fakeTools) OwnedNAT(context.Context, routeros.Target) (routeros.OwnedNATResult, error) {
	f.mu.Lock()
	f.natList++
	fn := f.ownedFn
	f.mu.Unlock()
	if fn == nil {
		return routeros.OwnedNATResult{Result: okResult()}, nil
	}
	return fn()
}

func (f *fakeTools) FilterRules(context.Context, routeros.Target) (routeros.FilterRulesResult, error) {
	f.mu.Lock()
	f.filterList++
	fn := f.filterFn
	f.mu.Unlock()
	if fn == nil {
		return routeros.FilterRulesResult{Result: okResult()}, nil
	}
	return fn()
}

func (f *fakeTools) AddressEntries(_ context.Context, _ routeros.Target, list string) (routeros.AddrEntriesResult, error) {
	f.mu.Lock()
	f.addrList++
	fn := f.addrFn
	f.mu.Unlock()
	if fn == nil {
		return routeros.AddrEntriesResult{Result: okResult()}, nil
	}
	return fn(list)
}

func exportOf(text string) func() (routeros.ExportResult, error) {
	return func() (routeros.ExportResult, error) {
		res := okResult()
		return routeros.ExportResult{Result: res, Text: text}, nil
	}
}

func newToolsEnv(t *testing.T, mod func(*Options)) (*env, *fakeTools, *fakeCollector) {
	t.Helper()
	tools := &fakeTools{export: exportOf("# 2026-11-12 by RouterOS 7.14\n" + cfgLineOne + "\n"),
		logFn: func(domain.LogRequest) (routeros.LogResult, error) {
			return routeros.LogResult{Result: okResult(), Lines: []string{logLine}}, nil
		}}
	e, col := newCollectEnv(t, func(o *Options) {
		o.Tools = tools
		o.ConfigKeep = 3
		if mod != nil {
			mod(o)
		}
	})
	return e, tools, col
}

func secOK(name, data string) domain.RouterSectionSave {
	return domain.RouterSectionSave{Section: name, OK: true, Data: json.RawMessage(data)}
}

func secBad(name string) domain.RouterSectionSave {
	return domain.RouterSectionSave{Section: name, ErrorCode: "timeout"}
}

func sectionByName(t *testing.T, e *env, id, name string) domain.RouterSection {
	t.Helper()
	s, err := e.st.GetRouterSection(context.Background(), id, name)
	if err != nil {
		t.Fatalf("раздел %s: %v", name, err)
	}
	return s
}

// Разделы заменяются независимо: упавший остаётся с прежними данными (stale), остальные обновляются.
func TestRefreshSectionsIndependent(t *testing.T) {
	e, _, col := newToolsEnv(t, nil)
	id := e.add(pwOne)
	col.sections = []domain.RouterSectionSave{secOK("interfaces", `{"interfaces":[{"name":"ether1"}]}`), secOK("routes", `{"routes":[]}`)}
	res, err := e.svc.Refresh(context.Background(), who, id)
	if err != nil || res.Run.Result != domain.CollectOK || len(res.Sections) != 2 {
		t.Fatalf("итог: %+v err=%v", res, err)
	}
	if s := sectionByName(t, e, id, "interfaces"); s.State != domain.SectionOK || !strings.Contains(string(s.Data), "ether1") {
		t.Fatalf("interfaces: %+v", s)
	}

	e.advance(2 * time.Minute)
	col.sections = []domain.RouterSectionSave{secBad("interfaces"), secOK("routes", `{"routes":[{"dst-address":"0.0.0.0/0"}]}`)}
	if _, err := e.svc.Refresh(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	ifc := sectionByName(t, e, id, "interfaces")
	if ifc.State != domain.SectionStale || ifc.ErrorCode != "timeout" || !strings.Contains(string(ifc.Data), "ether1") || ifc.DataAt == nil {
		t.Fatalf("упавший раздел должен остаться stale с прежними данными: %+v", ifc)
	}
	if rt := sectionByName(t, e, id, "routes"); rt.State != domain.SectionOK || !strings.Contains(string(rt.Data), "0.0.0.0/0") {
		t.Fatalf("routes: %+v", rt)
	}
	list, err := e.st.ListRouterSections(context.Background(), id)
	if err != nil || len(list) != 2 || list[0].Section != "interfaces" || list[0].Data != nil {
		t.Fatalf("список разделов без данных: %+v err=%v", list, err)
	}
}

// Раздел, которого ещё не было и который упал сразу, — failed без данных.
func TestRefreshFailedSectionWithoutData(t *testing.T) {
	e, _, col := newToolsEnv(t, nil)
	id := e.add(pwOne)
	col.sections = []domain.RouterSectionSave{secBad("dns")}
	if _, err := e.svc.Refresh(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	if s := sectionByName(t, e, id, "dns"); s.State != domain.SectionFailed || s.Data != nil || s.DataAt != nil {
		t.Fatalf("dns: %+v", s)
	}
	if _, err := e.st.GetRouterSection(context.Background(), id, "queues"); !errors.Is(err, store.ErrSectionNotFound) {
		t.Fatalf("раздела нет: %v", err)
	}
}

// Обновление данных — те же защиты, что у сбора: пауза, нет пароля, слишком рано; к роутеру ничего не уходит.
func TestRefreshGuards(t *testing.T) {
	e, tools, col := newToolsEnv(t, nil)
	noPw := e.add("")
	if _, err := e.svc.Refresh(context.Background(), who, noPw); !errors.Is(err, ErrNoPassword) {
		t.Fatalf("без пароля: %v", err)
	}
	id := e.add(pwOne)
	col.fn = collectAuthFailed
	if _, err := e.svc.Refresh(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Refresh(context.Background(), who, id); !errors.Is(err, ErrPaused) {
		t.Fatalf("пауза: %v", err)
	}
	ok := e.add(pwOne)
	col.fn = okCollect
	if _, err := e.svc.Refresh(context.Background(), who, ok); err != nil {
		t.Fatal(err)
	}
	var soon *TooSoonError
	if _, err := e.svc.Refresh(context.Background(), who, ok); !errors.As(err, &soon) {
		t.Fatalf("слишком рано: %v", err)
	}
	if _, err := e.svc.SnapshotConfig(context.Background(), who, ok, domain.ConfigReasonManual); !errors.As(err, &soon) {
		t.Fatalf("конфигурация делит окно с обновлением: %v", err)
	}
	if tools.exports != 0 || col.calls() != 2 {
		t.Fatalf("лишние подключения: экспорт %d, сбор %d", tools.exports, col.calls())
	}
}

// Один сеанс на роутер: во время обновления конфигурацию и журнал не снять.
func TestSessionExclusiveAcrossActions(t *testing.T) {
	e, tools, col := newToolsEnv(t, nil)
	id := e.add(pwOne)
	inside, release := make(chan struct{}), make(chan struct{})
	col.fn = func(routeros.Target) (routeros.CollectResult, error) {
		close(inside)
		<-release
		return okCollect(routeros.Target{})
	}
	done := make(chan error, 1)
	go func() { _, err := e.svc.Refresh(context.Background(), who, id); done <- err }()
	<-inside
	if _, err := e.svc.SnapshotConfig(context.Background(), who, id, domain.ConfigReasonManual); !errors.Is(err, ErrRefreshInProgress) {
		t.Fatalf("конфигурация: %v", err)
	}
	if _, err := e.svc.ViewLog(context.Background(), who, id, domain.LogRequest{Lines: 10}); !errors.Is(err, ErrRefreshInProgress) {
		t.Fatalf("журнал: %v", err)
	}
	if _, err := e.svc.Refresh(context.Background(), who, id); !errors.Is(err, ErrRefreshInProgress) {
		t.Fatalf("второе обновление: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if tools.exports != 0 || tools.logs != 0 {
		t.Fatal("к роутеру ушли лишние команды")
	}
}

func snapshot(t *testing.T, e *env, id string) ConfigOutcome {
	t.Helper()
	e.advance(2 * time.Minute)
	out, err := e.svc.SnapshotConfig(context.Background(), who, id, domain.ConfigReasonManual)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Конфигурация: дедупликация по хешу нормализованного текста, смена строки-заголовка не даёт новую версию, хранится
// не больше ConfigKeep версий, содержимое читается обратно.
func TestConfigDedupKeepAndRead(t *testing.T) {
	e, tools, _ := newToolsEnv(t, nil)
	id := e.add(pwOne)
	first := snapshot(t, e, id)
	if !first.Changed || first.Snapshot == nil || first.Router.State != domain.RouterOK {
		t.Fatalf("первая версия: %+v", first)
	}
	tools.export = exportOf("# 2026-11-12 10:05:00 by RouterOS 7.14.3\r\n# model = hEX\n" + cfgLineOne + "  \n")
	same := snapshot(t, e, id)
	if same.Changed || same.Snapshot.ID != first.Snapshot.ID || !same.Snapshot.LastCheckedAt.After(first.Snapshot.LastCheckedAt) {
		t.Fatalf("тот же конфиг — не новая версия: %+v", same)
	}
	for i, text := range []string{cfgLineOne + "\n" + cfgLineTwo, cfgLineTwo, cfgLineOne + "\n" + cfgLineTwo + "\n/system identity set name=x"} {
		tools.export = exportOf("# h\n" + text)
		if out := snapshot(t, e, id); !out.Changed {
			t.Fatalf("версия %d должна быть новой", i)
		}
	}
	list, err := e.st.ListConfigSnapshots(context.Background(), id)
	if err != nil || len(list) != 3 {
		t.Fatalf("хранится не больше ConfigKeep=3: %d err=%v", len(list), err)
	}
	if list[0].ID <= list[1].ID {
		t.Fatalf("порядок — от новых к старым: %+v", list)
	}
	got, err := e.st.GetConfigSnapshot(context.Background(), id, list[0].ID)
	if err != nil || !strings.Contains(got.Content, "system identity set") || got.Content == "" {
		t.Fatalf("содержимое: %q err=%v", got.Content, err)
	}
	if _, err := e.st.GetConfigSnapshot(context.Background(), id, first.Snapshot.ID); !errors.Is(err, store.ErrConfigNotFound) {
		t.Fatalf("старая версия должна быть вытеснена: %v", err)
	}
	if acts := strings.Join(e.auditActions(id), ","); !strings.Contains(acts, "router_config_snapshot:ok") {
		t.Fatalf("аудит: %s", acts)
	}
}

// Отказ самой команды экспорта не делает роутер недоступным и не создаёт версию.
func TestConfigCommandFailureKeepsRouterOK(t *testing.T) {
	e, tools, _ := newToolsEnv(t, nil)
	id := e.add(pwOne)
	tools.export = func() (routeros.ExportResult, error) {
		return routeros.ExportResult{Result: okResult()}, &routeros.Error{Code: routeros.CodeOutputTooLarge}
	}
	out := snapshot(t, e, id)
	if out.Snapshot != nil || out.ErrorCode != "output_too_large" || out.Router.State != domain.RouterOK {
		t.Fatalf("итог: %+v", out)
	}
	if list, _ := e.st.ListConfigSnapshots(context.Background(), id); len(list) != 0 {
		t.Fatal("версия не должна создаваться")
	}
}

func TestConfigAuthFailedPauses(t *testing.T) {
	e, tools, _ := newToolsEnv(t, nil)
	id := e.add(pwOne)
	tools.export = func() (routeros.ExportResult, error) {
		return routeros.ExportResult{Result: routeros.Result{Fingerprint: fpOld}}, &routeros.Error{Code: routeros.CodeAuthFailed, Err: errors.New("ssh: unable to authenticate")}
	}
	out := snapshot(t, e, id)
	if out.Router.State != domain.RouterPaused || out.ErrorCode != "" {
		t.Fatalf("ошибка входа должна ставить паузу: %+v", out)
	}
}

func TestConfigRejectsUnknownReason(t *testing.T) {
	e, tools, _ := newToolsEnv(t, nil)
	id := e.add(pwOne)
	if _, err := e.svc.SnapshotConfig(context.Background(), who, id, "weekly"); err == nil {
		t.Fatal("неизвестная причина должна отклоняться")
	}
	if tools.exports != 0 {
		t.Fatal("подключения быть не должно")
	}
}

// Журнал возвращается вызывающему и нигде не сохраняется; в аудите — только число строк.
func TestLogNotStored(t *testing.T) {
	e, tools, _ := newToolsEnv(t, nil)
	id := e.add(pwOne)
	out, err := e.svc.ViewLog(context.Background(), who, id, domain.LogRequest{Lines: 50, Topic: "system"})
	if err != nil || len(out.Lines) != 1 || out.Lines[0] != logLine {
		t.Fatalf("итог: %+v err=%v", out, err)
	}
	if tools.lastReq.Topic != "system" || tools.lastReq.Lines != 50 {
		t.Fatalf("запрос: %+v", tools.lastReq)
	}
	items, _ := e.st.ListAudit(context.Background(), store.AuditFilter{MachineID: id, Limit: 100})
	var dump strings.Builder
	for _, it := range items {
		dump.WriteString(it.Action + "|" + it.Detail + "|" + it.Actor + ";")
	}
	if !strings.Contains(dump.String(), "router_log_view|ok; lines=1") {
		t.Fatalf("аудит: %s", dump.String())
	}
	for _, leak := range []string{"ivanov-example", "192.0.2.77", "logged in"} {
		for name, text := range map[string]string{"аудит": dump.String(), "журнал сервиса": e.logs.String(), "метрики": metricsText(e)} {
			if strings.Contains(text, leak) {
				t.Fatalf("%q попало в %s", leak, name)
			}
		}
	}
}

// Содержимое конфигурации, адреса и комментарии не попадают в журнал сервиса, аудит и метрики.
func TestConfigNothingLeaks(t *testing.T) {
	e, _, _ := newToolsEnv(t, nil)
	id := e.add(pwOne)
	snapshot(t, e, id)
	items, _ := e.st.ListAudit(context.Background(), store.AuditFilter{MachineID: id, Limit: 100})
	var dump strings.Builder
	for _, it := range items {
		dump.WriteString(it.Action + "|" + it.Detail + ";")
	}
	for _, leak := range []string{"Иванов", "192.0.2.1", "ether2", "address=", nameValue, userValue, pwOne} {
		for name, text := range map[string]string{"аудит": dump.String(), "журнал сервиса": e.logs.String(), "метрики": metricsText(e)} {
			if strings.Contains(text, leak) {
				t.Fatalf("%q попало в %s", leak, name)
			}
		}
	}
}

func metricsText(e *env) string {
	var b strings.Builder
	_ = e.reg.WriteText(&b)
	return b.String()
}

func TestToolsDisabled(t *testing.T) {
	e := newEnv(t, nil)
	id := e.add(pwOne)
	if _, err := e.svc.SnapshotConfig(context.Background(), who, id, domain.ConfigReasonManual); !errors.Is(err, ErrCollectDisabled) {
		t.Fatalf("конфигурация без исполнителя: %v", err)
	}
	if _, err := e.svc.ViewLog(context.Background(), who, id, domain.LogRequest{Lines: 5}); !errors.Is(err, ErrCollectDisabled) {
		t.Fatalf("журнал без исполнителя: %v", err)
	}
}

// Пачка обновления: до 2 отказов входа подряд, роутер собирается вместе с разделами.
func TestRefreshBatchStopsAfterTwoAuthFailures(t *testing.T) {
	e, _, col := newToolsEnv(t, nil)
	col.fn = collectAuthFailed
	ids := []string{e.add(pwOne), e.add(pwOne), e.add(pwOne)}
	acc, err := e.svc.StartRefreshBatch(context.Background(), who, ids)
	if err != nil || acc.Accepted != 3 {
		t.Fatalf("приём: %+v err=%v", acc, err)
	}
	var st BatchStatus
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if st = e.svc.RefreshBatchStatus(); !st.Running && st.FinishedAt != nil {
			break
		}
	}
	if st.StoppedReason != StopAuthFailedTwice || st.Kind != BatchRefresh {
		t.Fatalf("пачка: %+v", st)
	}
	if col.calls() != 2 {
		t.Fatalf("после второго отказа входа остальные не опрашиваются: %d", col.calls())
	}
}
