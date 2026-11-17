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
)

// fakePoller — поддельный сеанс опроса: запоминает запросы, ответ — функция fn.
type fakePoller struct {
	mu   sync.Mutex
	reqs []routeros.PollRequest
	fn   func(routeros.Target, routeros.PollRequest) (routeros.PollResult, error)
}

func (f *fakePoller) Poll(_ context.Context, t routeros.Target, r routeros.PollRequest) (routeros.PollResult, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, r)
	fn := f.fn
	f.mu.Unlock()
	return fn(t, r)
}

func (f *fakePoller) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func (f *fakePoller) last() routeros.PollRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[len(f.reqs)-1]
}

const pollConfigText = "/ip address\nadd address=192.0.2.1/24 interface=bridge1\n"

func okPoll(_ routeros.Target, r routeros.PollRequest) (routeros.PollResult, error) {
	res := routeros.PollResult{CollectResult: routeros.CollectResult{Result: okResult(), Raw: okRaw(), Sources: okSources()}}
	if r.Config {
		res.Config = &routeros.ConfigResult{Text: pollConfigText}
	}
	return res, nil
}

func newPollEnv(t *testing.T, mod func(*Options)) (*env, *fakePoller) {
	t.Helper()
	p := &fakePoller{fn: okPoll}
	e := newEnv(t, func(o *Options) {
		o.Poller = p
		o.Collector = &fakeCollector{fn: okCollect}
		o.StoreConfig = true
		o.StoreHostnames = true
		if mod != nil {
			mod(o)
		}
	})
	return e, p
}

// decideSpy запоминает итог, переданный планировщику до записи, и возвращает решение.
type decideSpy struct {
	n       int
	outcome domain.RouterCheckOutcome
	next    time.Time
}

func (d *decideSpy) req(prof domain.PollProfiles, next time.Time) PollRequest {
	return PollRequest{Profiles: prof, Decide: func(o domain.RouterCheckOutcome) PollDecision {
		d.n++
		d.outcome = o
		return PollDecision{NextDue: next, Failures: 0}
	}}
}

func hasAction(acts []string, prefix string) bool {
	for _, a := range acts {
		if strings.HasPrefix(a, prefix) {
			return true
		}
	}
	return false
}

func TestPollOKSavesEverythingInOneTransaction(t *testing.T) {
	e, p := newPollEnv(t, nil)
	id := e.add(pwOne)
	spy := &decideSpy{}
	next := e.clock().Add(15 * time.Minute)
	out, err := e.svc.Poll(context.Background(), who, id, spy.req(domain.PollProfiles{Sections: true, Config: true}, next))
	if err != nil {
		t.Fatal(err)
	}
	if spy.n != 1 || !spy.outcome.OK || !out.Outcome.OK || out.Profiles.Name() != domain.ProfileConfig {
		t.Fatalf("итог: решений %d, %+v", spy.n, out)
	}
	if !p.last().Config || !p.last().Sections {
		t.Fatalf("запрос сеанса: %+v", p.last())
	}
	r := e.get(id)
	if r.State != domain.RouterOK || r.ClientsCount != 2 || r.NextDueAt == nil || !r.NextDueAt.Equal(next) || r.LastPolledAt == nil || r.PollErrorCode != "" {
		t.Fatalf("роутер: %+v", r)
	}
	snaps, err := e.st.ListConfigSnapshots(context.Background(), id)
	if err != nil || len(snaps) != 1 || snaps[0].Reason != domain.ConfigReasonScheduled {
		t.Fatalf("снимок конфигурации: %+v %v", snaps, err)
	}
}

func TestPollDropsConfigProfileWithoutEncryptionKey(t *testing.T) {
	e, p := newPollEnv(t, func(o *Options) { o.StoreConfig = false })
	id := e.add(pwOne)
	spy := &decideSpy{}
	out, err := e.svc.Poll(context.Background(), who, id, spy.req(domain.PollProfiles{Sections: true, Config: true}, e.clock().Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if p.last().Config || out.Profiles.Config || !out.Profiles.Sections {
		t.Fatalf("конфигурацию негде хранить — профиль отключён: %+v / %+v", p.last(), out.Profiles)
	}
	if snaps, _ := e.st.ListConfigSnapshots(context.Background(), id); len(snaps) != 0 {
		t.Fatalf("снимков быть не должно: %d", len(snaps))
	}
}

func TestPollConfigExportFailureKeepsOtherResults(t *testing.T) {
	e, p := newPollEnv(t, nil)
	p.fn = func(_ routeros.Target, r routeros.PollRequest) (routeros.PollResult, error) {
		res, _ := okPoll(routeros.Target{}, r)
		res.Config = &routeros.ConfigResult{ErrorCode: string(routeros.CodeCommandFailed)}
		return res, nil
	}
	id := e.add(pwOne)
	spy := &decideSpy{}
	if _, err := e.svc.Poll(context.Background(), who, id, spy.req(domain.PollProfiles{Config: true}, e.clock().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if r := e.get(id); r.State != domain.RouterOK || r.ClientsCount != 2 {
		t.Fatalf("сбор должен быть сохранён: %+v", r)
	}
	if snaps, _ := e.st.ListConfigSnapshots(context.Background(), id); len(snaps) != 0 {
		t.Fatal("при отказе экспорта снимка нет")
	}
}

// Опрос планировщика (Who.Quiet) в аудит не пишется ни при удаче, ни при неудаче (как у опроса шага 10.18c): остаётся
// только первое запоминание ключа хоста. Ручной опрос (не Quiet) пишется.
func TestPollQuietWritesNoPollAudit(t *testing.T) {
	e, p := newPollEnv(t, nil)
	id := e.add(pwOne)
	ctx := context.Background()
	spy := &decideSpy{}
	quiet := Who{Actor: domain.ActorSystem, Caller: domain.CallerSystem, RequestID: "scheduler", Quiet: true}
	poll := func(w Who) error {
		_, err := e.svc.Poll(ctx, w, id, spy.req(domain.PollProfiles{}, e.clock().Add(time.Hour)))
		e.advance(5 * time.Minute)
		return err
	}
	for i := 0; i < 3; i++ {
		if err := poll(quiet); err != nil {
			t.Fatal(err)
		}
	}
	if hasAction(e.auditActions(id), "router_poll") {
		t.Fatalf("опрос планировщика попал в аудит: %v", e.auditActions(id))
	}
	if !hasAction(e.auditActions(id), "router_host_key_pinned") {
		t.Fatalf("первое запоминание ключа хоста должно быть в аудите: %v", e.auditActions(id))
	}
	p.fn = func(routeros.Target, routeros.PollRequest) (routeros.PollResult, error) {
		return routeros.PollResult{}, &routeros.Error{Code: routeros.CodeTimeout, Err: errors.New("i/o timeout")}
	}
	if err := poll(quiet); err != nil {
		t.Fatalf("неудача сеанса — не ошибка вызова: %v", err)
	}
	if spy.outcome.OK || spy.outcome.ErrorCode != domain.RouterErrTimeout {
		t.Fatalf("итог неудачи: %+v", spy.outcome)
	}
	if r := e.get(id); r.State != domain.RouterUnreachable || r.PollErrorCode != domain.RouterErrTimeout {
		t.Fatalf("роутер: %+v", r)
	}
	if hasAction(e.auditActions(id), "router_poll") {
		t.Fatalf("неудача опроса планировщика не пишется в аудит: %v", e.auditActions(id))
	}
	p.fn = okPoll
	if err := poll(who); err != nil {
		t.Fatal(err)
	}
	if !hasAction(e.auditActions(id), "router_poll:ok") {
		t.Fatalf("не тихий опрос пишется: %v", e.auditActions(id))
	}
}

func count(acts []string, want string) int {
	n := 0
	for _, a := range acts {
		if a == want {
			n++
		}
	}
	return n
}

func TestPollAuthFailedPausesAndReportsOutcome(t *testing.T) {
	e, p := newPollEnv(t, nil)
	p.fn = func(routeros.Target, routeros.PollRequest) (routeros.PollResult, error) {
		return routeros.PollResult{CollectResult: routeros.CollectResult{Result: routeros.Result{Fingerprint: fpOld}}},
			&routeros.Error{Code: routeros.CodeAuthFailed, Err: errors.New("ssh: unable to authenticate")}
	}
	id := e.add(pwOne)
	spy := &decideSpy{}
	if _, err := e.svc.Poll(context.Background(), who, id, spy.req(domain.PollProfiles{}, e.clock().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if spy.outcome.ErrorCode != domain.RouterErrAuthFailed {
		t.Fatalf("решение получает итог: %+v", spy.outcome)
	}
	if r := e.get(id); r.State != domain.RouterPaused {
		t.Fatalf("после отказа входа роутер на паузе: %s", r.State)
	}
	// Дальше опрашивать нельзя: пауза, к роутеру ничего не отправляется.
	before := p.calls()
	e.advance(time.Hour)
	if _, err := e.svc.Poll(context.Background(), who, id, spy.req(domain.PollProfiles{}, e.clock())); !errors.Is(err, ErrPaused) {
		t.Fatalf("пауза: %v", err)
	}
	if p.calls() != before {
		t.Fatal("на паузе подключений нет")
	}
}

func TestPollGuardsRefuseBeforeConnecting(t *testing.T) {
	e, p := newPollEnv(t, nil)
	ctx := context.Background()
	spy := &decideSpy{}
	req := spy.req(domain.PollProfiles{}, e.clock().Add(time.Hour))
	noPw := e.add("")
	if _, err := e.svc.Poll(ctx, who, noPw, req); !errors.Is(err, ErrNoPassword) {
		t.Fatalf("без пароля: %v", err)
	}
	if _, err := e.svc.Poll(ctx, who, "00000000-0000-4000-8000-000000000000", req); err == nil {
		t.Fatal("неизвестный роутер")
	}
	id := e.add(pwOne)
	if _, err := e.svc.Poll(ctx, who, id, req); err != nil {
		t.Fatal(err)
	}
	// Слишком рано после предыдущей попытки.
	var soon *TooSoonError
	if _, err := e.svc.Poll(ctx, who, id, req); !errors.As(err, &soon) {
		t.Fatalf("минимальный интервал: %v", err)
	}
	if p.calls() != 1 || spy.n != 1 {
		t.Fatalf("подключений %d, решений %d: при отказе защиты ничего не отправляется и ничего не решается", p.calls(), spy.n)
	}
	// Без Decide и без исполнителя опрос недоступен.
	e.advance(time.Hour)
	if _, err := e.svc.Poll(ctx, who, id, PollRequest{}); !errors.Is(err, ErrCollectDisabled) {
		t.Fatalf("без Decide: %v", err)
	}
	e2 := newEnv(t, nil)
	if _, err := e2.svc.Poll(ctx, who, e2.add(pwOne), req); !errors.Is(err, ErrCollectDisabled) {
		t.Fatalf("без исполнителя: %v", err)
	}
}

// Опрос и ручная операция не идут одновременно: занятый роутер возвращает ErrCollectInProgress, не дожидаясь.
func TestPollBusyRouterIsNotWaitedFor(t *testing.T) {
	e, p := newPollEnv(t, nil)
	id := e.add(pwOne)
	gate := make(chan struct{})
	started := make(chan struct{})
	p.fn = func(t routeros.Target, r routeros.PollRequest) (routeros.PollResult, error) {
		close(started)
		<-gate
		return okPoll(t, r)
	}
	spy := &decideSpy{}
	done := make(chan error, 1)
	go func() {
		_, err := e.svc.Poll(context.Background(), who, id, spy.req(domain.PollProfiles{}, e.clock().Add(time.Hour)))
		done <- err
	}()
	<-started
	if _, err := e.svc.Poll(context.Background(), who, id, spy.req(domain.PollProfiles{}, e.clock())); !errors.Is(err, ErrCollectInProgress) {
		t.Fatalf("второй опрос: %v", err)
	}
	if _, err := e.svc.Collect(context.Background(), who, id); !errors.Is(err, ErrCollectInProgress) {
		t.Fatalf("ручной сбор во время опроса: %v", err)
	}
	close(gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPollNoDeviceDataInLogsAuditMetrics(t *testing.T) {
	e, _ := newPollEnv(t, nil)
	id := e.add(pwOne)
	spy := &decideSpy{}
	if _, err := e.svc.Poll(context.Background(), who, id, spy.req(domain.PollProfiles{Sections: true, Config: true}, e.clock().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	sb.WriteString(e.logs.String())
	sb.WriteString(strings.Join(e.auditActions(id), "\n"))
	for _, secret := range []string{macOne, macTwo, hostOne, ipOne, ipTwo, pwOne, nameValue, "198.51.100."} {
		if strings.Contains(sb.String(), secret) {
			t.Fatalf("в журнале или аудите значение %q", secret)
		}
	}
	var m strings.Builder
	_ = e.reg.WriteText(&m)
	for _, secret := range []string{macOne, hostOne, ipOne, pwOne, nameValue} {
		if strings.Contains(m.String(), secret) {
			t.Fatalf("в метриках значение %q", secret)
		}
	}
	if !strings.Contains(m.String(), "pc_admin_router_polls_total") {
		t.Fatal("метрика опросов не записана")
	}
}

// TestQuietCheckWritesNoAudit — фоновый автоопрос не забивает аудит: остаётся только первое запоминание ключа хоста.
func TestQuietCheckWritesNoAudit(t *testing.T) {
	e := newWEnv(t, nil)
	id := e.add(pwOne)
	who := Who{Actor: domain.ActorSystem, Caller: domain.CallerSystem, Quiet: true}
	if _, err := e.svc.Check(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	if st := e.get(id).State; st != domain.RouterOK {
		t.Fatalf("проверка не прошла: %s", st)
	}
	for _, a := range e.auditActions(id) {
		if strings.HasPrefix(a, domain.ActionRouterCheck) {
			t.Fatalf("автоопрос записал аудит: %s", a)
		}
	}
}

// CheckOnly — тот же сеанс, что у проверки связи: устройства не собираются, исполнитель опроса не вызывается, в аудит
// (при Quiet) ничего не пишется, расписание записывается.
func TestPollCheckOnlyUsesCheckerNotPoller(t *testing.T) {
	e, p := newPollEnv(t, nil)
	id := e.add(pwOne)
	spy := &decideSpy{}
	next := e.clock().Add(30 * time.Minute)
	req := spy.req(domain.PollProfiles{Sections: true, Config: true}, next)
	req.CheckOnly = true
	quiet := Who{Actor: domain.ActorSystem, Caller: domain.CallerSystem, RequestID: "scheduler", Quiet: true}
	out, err := e.svc.Poll(context.Background(), quiet, id, req)
	if err != nil {
		t.Fatal(err)
	}
	if p.calls() != 0 {
		t.Fatal("в режиме CheckOnly сеанс сбора не запускается")
	}
	if !out.Outcome.OK || out.Profiles.Sections || out.Profiles.Config || spy.n != 1 {
		t.Fatalf("итог: %+v", out)
	}
	r := e.get(id)
	if r.State != domain.RouterOK || r.ClientsCount != 0 || r.NextDueAt == nil || !r.NextDueAt.Equal(next) || r.LastPolledAt == nil {
		t.Fatalf("роутер: %+v", r)
	}
	if hasAction(e.auditActions(id), "router_poll") || hasAction(e.auditActions(id), "router_check") {
		t.Fatalf("тихий опрос не пишется в аудит: %v", e.auditActions(id))
	}
	// Неудача проверки: роутер недоступен, расписание — по решению.
	e.chk.fn = func(routeros.Target) (routeros.Result, error) {
		return routeros.Result{}, &routeros.Error{Code: routeros.CodeTimeout, Err: errors.New("i/o timeout")}
	}
	e.advance(2 * time.Minute)
	if _, err := e.svc.Poll(context.Background(), quiet, id, req); err != nil {
		t.Fatal(err)
	}
	if r = e.get(id); r.State != domain.RouterUnreachable || r.PollErrorCode != domain.RouterErrTimeout {
		t.Fatalf("после неудачи: %+v", r)
	}
	if strings.Contains(e.logs.String(), hostOne) || strings.Contains(e.logs.String(), "198.51.100.") {
		t.Fatalf("в журнале адреса или имена: %s", e.logs.String())
	}
}
