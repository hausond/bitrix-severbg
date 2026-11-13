package routers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/secretbox"
	"bitrix-auto/services/pc-admin/internal/store"
)

var t0 = time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)

// Выдуманные значения: их быть не должно ни в журнале, ни в метриках, ни в аудите.
const (
	pwOne     = "pw-example-first-1"
	pwTwo     = "pw-example-second-2"
	nameValue = "Объект example 7"
	userValue = "admin-example"
	fpOld     = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	fpNew     = "SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fakeChecker — поддельный SSH-исполнитель: запоминает цели, ответ — функция fn.
type fakeChecker struct {
	mu      sync.Mutex
	targets []routeros.Target
	fn      func(routeros.Target) (routeros.Result, error)
}

func (f *fakeChecker) Check(_ context.Context, t routeros.Target) (routeros.Result, error) {
	f.mu.Lock()
	f.targets = append(f.targets, t)
	fn := f.fn
	f.mu.Unlock()
	return fn(t)
}

func (f *fakeChecker) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.targets)
}

func (f *fakeChecker) last() routeros.Target {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.targets[len(f.targets)-1]
}

func okResult() routeros.Result {
	return routeros.Result{Authenticated: true, Fingerprint: fpOld, Info: routeros.Info{
		Identity: "router-example", BoardName: "hEX", Model: "RB750Gr3", Version: "7.14.3 (stable)", Uptime: 90, HasUptime: true}}
}

func secretPtr(s string) *domain.Secret { v := domain.Secret(s); return &v }

func okChecker(routeros.Target) (routeros.Result, error) { return okResult(), nil }

func authFailed(routeros.Target) (routeros.Result, error) {
	return routeros.Result{Fingerprint: fpOld}, &routeros.Error{Code: routeros.CodeAuthFailed, Err: errors.New("ssh: unable to authenticate")}
}

type env struct {
	t     *testing.T
	st    *store.Store
	svc   *Service
	chk   *fakeChecker
	logs  *syncBuf
	reg   *metrics.Registry
	now   atomic.Int64
	path  string
	count int
}

func (e *env) clock() time.Time { return time.Unix(0, e.now.Load()).UTC() }

func (e *env) advance(d time.Duration) { e.now.Add(int64(d)) }

func testBox(t *testing.T, seed byte) *secretbox.Box {
	t.Helper()
	key := make([]byte, secretbox.KeySize)
	for i := range key {
		key[i] = seed
	}
	b, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newEnv(t *testing.T, mod func(*Options)) *env {
	t.Helper()
	e := &env{t: t, chk: &fakeChecker{fn: okChecker}, logs: &syncBuf{}, reg: metrics.New(),
		path: filepath.Join(t.TempDir(), "pc-admin.db")}
	e.now.Store(t0.UnixNano())
	e.open(testBox(t, 1))
	opts := Options{Store: e.st, Checker: e.chk, MinInterval: time.Minute, Concurrency: 3, Metrics: e.reg,
		Logger: slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})), Now: e.clock}
	if mod != nil {
		mod(&opts)
	}
	svc, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	e.svc = svc
	t.Cleanup(svc.Close)
	return e
}

// open открывает базу (box == nil — без ключа шифрования).
func (e *env) open(box *secretbox.Box) {
	e.t.Helper()
	var opts []store.Option
	if box != nil {
		opts = append(opts, store.WithSecretBox(box))
	}
	st, err := store.Open(context.Background(), e.path, e.clock, opts...)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = st.Close() })
	e.st = st
}

func (e *env) add(pw string) string {
	e.t.Helper()
	e.count++
	id := reqid.New()
	r := domain.Router{ID: id, Name: nameValue, Host: fmt.Sprintf("198.51.100.%d", e.count), Port: 22, Username: userValue,
		CreatedAt: e.clock(), UpdatedAt: e.clock()}
	a := domain.AuditRecord{Actor: "tester", Caller: "test", Action: domain.ActionRouterCreate, Result: domain.ResultOK}
	if err := e.st.CreateRouter(context.Background(), r, domain.Secret(pw), a); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) get(id string) domain.Router {
	e.t.Helper()
	r, err := e.st.GetRouter(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

var who = Who{Actor: "tester", Caller: "test", RequestID: "req-example"}

// auditActions — действия аудита по роутеру.
func (e *env) auditActions(id string) []string {
	e.t.Helper()
	items, err := e.st.ListAudit(context.Background(), store.AuditFilter{MachineID: id, Limit: 100})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, it := range items {
		out = append(out, it.Action+":"+it.Result)
	}
	return out
}

func TestCheckOKPinsFingerprint(t *testing.T) {
	e := newEnv(t, nil)
	id := e.add(pwOne)
	res, err := e.svc.Check(context.Background(), who, id)
	if err != nil {
		t.Fatal(err)
	}
	r := res.Router
	if !res.Outcome.OK || r.State != domain.RouterOK || r.Identity != "router-example" || r.Model != "RB750Gr3" ||
		r.ROSVersion != "7.14.3 (stable)" || r.UptimeSeconds == nil || *r.UptimeSeconds != 90 || r.HostKeyFingerprint != fpOld ||
		r.LastOKAt == nil || r.LastAttemptAt == nil {
		t.Fatalf("роутер после проверки: %+v", r)
	}
	if e.chk.calls() != 1 || e.chk.last().Password != pwOne || e.chk.last().Username != userValue || e.chk.last().HostKeySHA256 != "" {
		t.Fatalf("цель проверки: %d вызовов", e.chk.calls())
	}
	acts := strings.Join(e.auditActions(id), ",")
	if !strings.Contains(acts, "router_check:ok") || !strings.Contains(acts, "router_host_key_pinned") {
		t.Fatalf("аудит: %s", acts)
	}
	// Вторая проверка сверяется с запомненным отпечатком.
	e.advance(2 * time.Minute)
	if _, err := e.svc.Check(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	if e.chk.last().HostKeySHA256 != fpOld {
		t.Fatalf("отпечаток не передан в проверку: %q", e.chk.last().HostKeySHA256)
	}
}

func TestNoPasswordNeverConnects(t *testing.T) {
	e := newEnv(t, nil)
	for _, pw := range []string{"", "a", "abc"} {
		id := e.add(pw)
		if r := e.get(id); r.State != domain.RouterNoPass || r.PasswordSet {
			t.Fatalf("пароль %q: состояние %s, задан %v", pw, r.State, r.PasswordSet)
		}
		if _, err := e.svc.Check(context.Background(), who, id); !errors.Is(err, ErrNoPassword) {
			t.Fatalf("пароль %q: ошибка %v", pw, err)
		}
	}
	if e.chk.calls() != 0 {
		t.Fatalf("к роутерам без пароля подключались: %d", e.chk.calls())
	}
}

func TestAuthFailedPausesWithoutRetry(t *testing.T) {
	e := newEnv(t, nil)
	e.chk.fn = authFailed
	id := e.add(pwOne)
	res, err := e.svc.Check(context.Background(), who, id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome.OK || res.Outcome.ErrorCode != domain.RouterErrAuthFailed || res.Router.State != domain.RouterPaused ||
		res.Router.PausedReason != domain.RouterPauseAuthFailed {
		t.Fatalf("итог: %+v / %+v", res.Outcome, res.Router)
	}
	if res.Router.HostKeyFingerprint != "" {
		t.Fatal("отпечаток нельзя запоминать без успешного входа")
	}
	// Дальше — без подключений, сколько бы ни прошло времени.
	e.advance(24 * time.Hour)
	for i := 0; i < 3; i++ {
		if _, err := e.svc.Check(context.Background(), who, id); !errors.Is(err, ErrPaused) {
			t.Fatalf("повтор %d: %v", i, err)
		}
	}
	if e.chk.calls() != 1 {
		t.Fatalf("подключений %d, ожидалось 1", e.chk.calls())
	}
	// Смена учётных данных снимает паузу; проверка идёт уже с новым паролем.
	if _, err := e.st.SetRouterCredentials(context.Background(), id, nil, secretPtr(pwTwo), e.clock(),
		domain.AuditRecord{Actor: "tester", Action: domain.ActionRouterCredentials, Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	if r := e.get(id); r.State != domain.RouterUnchecked || r.PausedReason != "" {
		t.Fatalf("после смены пароля: %s/%s", r.State, r.PausedReason)
	}
	e.chk.fn = okChecker
	if _, err := e.svc.Check(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	if e.chk.last().Password != pwTwo {
		t.Fatal("проверка идёт со старым паролем")
	}
}

func TestHostKeyMismatchPausesAndAccept(t *testing.T) {
	e := newEnv(t, nil)
	id := e.add(pwOne)
	if _, err := e.svc.Check(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	// Роутер предъявил другой ключ.
	e.chk.fn = func(routeros.Target) (routeros.Result, error) {
		return routeros.Result{Fingerprint: fpNew}, &routeros.Error{Code: routeros.CodeHostKeyMismatch}
	}
	e.advance(2 * time.Minute)
	res, err := e.svc.Check(context.Background(), who, id)
	if err != nil {
		t.Fatal(err)
	}
	r := res.Router
	if r.State != domain.RouterPaused || r.PausedReason != domain.RouterPauseHostKeyMismatch || r.HostKeyPending != fpNew ||
		r.HostKeyFingerprint != fpOld {
		t.Fatalf("после несовпадения: %+v", r)
	}
	e.advance(2 * time.Minute)
	if _, err := e.svc.Check(context.Background(), who, id); !errors.Is(err, ErrPaused) {
		t.Fatalf("повтор на паузе: %v", err)
	}
	// Не тот отпечаток — отказ и ничего не меняется; тот — пауза снята, новый запомнен.
	ctx := context.Background()
	acc := domain.AuditRecord{Actor: "tester", Action: domain.ActionRouterHostKeyAccept, Result: domain.ResultOK}
	if _, err := e.st.AcceptRouterHostKey(ctx, id, fpOld, e.clock(), acc); !errors.Is(err, store.ErrFingerprintMismatch) {
		t.Fatalf("чужой отпечаток: %v", err)
	}
	if r := e.get(id); r.State != domain.RouterPaused {
		t.Fatal("пауза снята без принятия")
	}
	if _, err := e.st.AcceptRouterHostKey(ctx, id, fpNew, e.clock(), acc); err != nil {
		t.Fatal(err)
	}
	if r := e.get(id); r.State == domain.RouterPaused || r.HostKeyFingerprint != fpNew || r.HostKeyPending != "" {
		t.Fatalf("после принятия: %+v", r)
	}
	if _, err := e.st.AcceptRouterHostKey(ctx, id, fpNew, e.clock(), acc); !errors.Is(err, store.ErrNoPendingHostKey) {
		t.Fatalf("повторное принятие: %v", err)
	}
	e.chk.fn = okChecker
	if _, err := e.svc.Check(ctx, who, id); err != nil {
		t.Fatal(err)
	}
	if e.chk.last().HostKeySHA256 != fpNew {
		t.Fatal("проверка не использует принятый отпечаток")
	}
}

func TestMinInterval(t *testing.T) {
	e := newEnv(t, nil)
	id := e.add(pwOne)
	if _, err := e.svc.Check(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	e.advance(20 * time.Second)
	_, err := e.svc.Check(context.Background(), who, id)
	var soon *TooSoonError
	if !errors.As(err, &soon) || soon.RetryAfter != 40*time.Second {
		t.Fatalf("ошибка %v", err)
	}
	if e.chk.calls() != 1 {
		t.Fatal("подключение было, хотя интервал не вышел")
	}
	e.advance(41 * time.Second)
	if _, err := e.svc.Check(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
}

func TestMinIntervalCountsUnfinishedAttempt(t *testing.T) {
	// Попытка, которая оборвалась (ошибка не от роутера), всё равно учитывается интервалом: время записано до подключения.
	e := newEnv(t, nil)
	id := e.add(pwOne)
	e.chk.fn = func(routeros.Target) (routeros.Result, error) { return routeros.Result{}, errors.New("обрыв") }
	if _, err := e.svc.Check(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	if r := e.get(id); r.State != domain.RouterUnreachable || r.LastAttemptAt == nil {
		t.Fatalf("после обрыва: %+v", r)
	}
	var soon *TooSoonError
	if _, err := e.svc.Check(context.Background(), who, id); !errors.As(err, &soon) {
		t.Fatalf("ожидался too_soon: %v", err)
	}
}

func TestOneSessionPerRouter(t *testing.T) {
	e := newEnv(t, nil)
	id := e.add(pwOne)
	started, release := make(chan struct{}), make(chan struct{})
	e.chk.fn = func(routeros.Target) (routeros.Result, error) {
		close(started)
		<-release
		return okResult(), nil
	}
	done := make(chan error, 1)
	go func() { _, err := e.svc.Check(context.Background(), who, id); done <- err }()
	<-started
	if _, err := e.svc.Check(context.Background(), who, id); !errors.Is(err, ErrCheckInProgress) {
		t.Fatalf("параллельная проверка: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if e.chk.calls() != 1 {
		t.Fatalf("подключений %d", e.chk.calls())
	}
}

func TestConcurrencyLimit(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.Concurrency = 2 })
	var cur, peak atomic.Int32
	e.chk.fn = func(routeros.Target) (routeros.Result, error) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		cur.Add(-1)
		return okResult(), nil
	}
	var ids []string
	for i := 0; i < 6; i++ {
		ids = append(ids, e.add(pwOne))
	}
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.svc.Check(context.Background(), who, id); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if peak.Load() != 2 || e.chk.calls() != 6 {
		t.Fatalf("пик параллельности %d, вызовов %d", peak.Load(), e.chk.calls())
	}
}

func TestTimeoutRecorded(t *testing.T) {
	e := newEnv(t, nil)
	id := e.add(pwOne)
	e.chk.fn = func(routeros.Target) (routeros.Result, error) {
		return routeros.Result{}, &routeros.Error{Code: routeros.CodeTimeout, Err: context.DeadlineExceeded}
	}
	res, err := e.svc.Check(context.Background(), who, id)
	var te *TimeoutError
	if !errors.As(err, &te) {
		t.Fatalf("ошибка %v", err)
	}
	if r := e.get(id); r.State != domain.RouterUnreachable || r.LastErrorCode != domain.RouterErrTimeout || res.Router.State != domain.RouterUnreachable {
		t.Fatalf("состояние %s / %s", r.State, r.LastErrorCode)
	}
	if got := strings.Join(e.auditActions(id), ","); !strings.Contains(got, "router_check:error") {
		t.Fatalf("аудит: %s", got)
	}
}

func TestErrorCodesStored(t *testing.T) {
	for _, code := range []routeros.Code{routeros.CodeRefused, routeros.CodeHandshake, routeros.CodeCommandFailed, routeros.CodeOutputTooLarge} {
		t.Run(string(code), func(t *testing.T) {
			e := newEnv(t, nil)
			id := e.add(pwOne)
			e.chk.fn = func(routeros.Target) (routeros.Result, error) {
				return routeros.Result{}, &routeros.Error{Code: code, Detail: "причина без адресов"}
			}
			res, err := e.svc.Check(context.Background(), who, id)
			if err != nil {
				t.Fatal(err)
			}
			r := e.get(id)
			if res.Outcome.ErrorCode != string(code) || r.LastErrorCode != string(code) || r.State != domain.RouterUnreachable {
				t.Fatalf("код %s: %+v", code, r)
			}
			// Ни одна из этих ошибок не ставит роутер на паузу: к адресу не было неверного входа.
			if r.PausedReason != "" {
				t.Fatalf("пауза после %s", code)
			}
		})
	}
}

func TestSecretsUnavailable(t *testing.T) {
	for name, box := range map[string]*secretbox.Box{"другой ключ": testBox(t, 9), "без ключа": nil} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			id := e.add(pwOne)
			e.st.Close()
			e.open(box)
			svc, err := New(Options{Store: e.st, Checker: e.chk, MinInterval: time.Minute, Concurrency: 1, Metrics: metrics.New(),
				Logger: slog.New(slog.NewTextHandler(e.logs, nil)), Now: e.clock})
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			_, err = svc.Check(context.Background(), who, id)
			var se *SecretsError
			if !errors.As(err, &se) {
				t.Fatalf("ошибка %v", err)
			}
			if e.chk.calls() != 0 {
				t.Fatal("подключались без пароля")
			}
			if r := e.get(id); r.LastErrorCode != domain.RouterErrNoKey {
				t.Fatalf("код ошибки %q", r.LastErrorCode)
			}
			if strings.Contains(err.Error(), pwOne) {
				t.Fatal("пароль в тексте ошибки")
			}
		})
	}
}

func waitBatch(t *testing.T, s *Service) BatchStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st := s.BatchStatus(); !st.Running {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("пачка не завершилась")
	return BatchStatus{}
}

func TestBatchSkipsAndCounts(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	fresh := e.add(pwOne)
	noPw := e.add("")
	paused := e.add(pwOne)
	recent := e.add(pwOne)
	e.chk.fn = authFailed
	if _, err := e.svc.Check(ctx, who, paused); err != nil {
		t.Fatal(err)
	}
	e.chk.fn = okChecker
	if _, err := e.svc.Check(ctx, who, recent); err != nil {
		t.Fatal(err)
	}
	before := e.chk.calls()
	acc, err := e.svc.StartBatch(ctx, who, []string{fresh, noPw, paused, recent})
	if err != nil {
		t.Fatal(err)
	}
	if acc != (BatchAccepted{Accepted: 1, SkippedPaused: 1, SkippedNoPassword: 1, SkippedTooSoon: 1}) {
		t.Fatalf("принято: %+v", acc)
	}
	st := waitBatch(t, e.svc)
	if st.Total != 1 || st.Checked != 1 || st.OK != 1 || st.Failed != 0 || st.StoppedReason != "" || st.FinishedAt == nil || st.StartedAt == nil {
		t.Fatalf("итог пачки: %+v", st)
	}
	if e.chk.calls() != before+1 {
		t.Fatalf("подключений в пачке %d", e.chk.calls()-before)
	}
}

func TestBatchStopsAfterTwoAuthFailures(t *testing.T) {
	e := newEnv(t, nil)
	e.chk.fn = authFailed
	ids := make([]string, 5)
	for i := range ids {
		ids[i] = e.add(pwOne)
	}
	acc, err := e.svc.StartBatch(context.Background(), who, ids)
	if err != nil || acc.Accepted != 5 {
		t.Fatalf("приём: %+v %v", acc, err)
	}
	st := waitBatch(t, e.svc)
	if st.StoppedReason != StopAuthFailedTwice || st.Checked != 2 || st.Failed != 2 || st.Skipped != 3 {
		t.Fatalf("итог: %+v", st)
	}
	if e.chk.calls() != 2 {
		t.Fatalf("после двух отказов входа подключений %d, ожидалось 2", e.chk.calls())
	}
	// Остальным роутерам ничего не отправлено: они не на паузе и без попыток.
	for _, id := range ids[2:] {
		if r := e.get(id); r.LastAttemptAt != nil || r.State != domain.RouterUnchecked {
			t.Fatalf("роутер после остановки пачки: %+v", r)
		}
	}
}

func TestBatchAuthFailureStreakResetsOnSuccess(t *testing.T) {
	e := newEnv(t, nil)
	var n atomic.Int32
	e.chk.fn = func(t routeros.Target) (routeros.Result, error) {
		// Порядок: отказ, успех, отказ, отказ → остановка после четвёртого.
		switch n.Add(1) {
		case 2:
			return okResult(), nil
		}
		return authFailed(t)
	}
	ids := make([]string, 5)
	for i := range ids {
		ids[i] = e.add(pwOne)
	}
	if _, err := e.svc.StartBatch(context.Background(), who, ids); err != nil {
		t.Fatal(err)
	}
	st := waitBatch(t, e.svc)
	if st.StoppedReason != StopAuthFailedTwice || st.Checked != 4 || st.Skipped != 1 || e.chk.calls() != 4 {
		t.Fatalf("итог: %+v, подключений %d", st, e.chk.calls())
	}
}

func TestBatchOnlyOneAtATimeAndUnknownID(t *testing.T) {
	e := newEnv(t, nil)
	id := e.add(pwOne)
	started, release := make(chan struct{}), make(chan struct{})
	e.chk.fn = func(routeros.Target) (routeros.Result, error) {
		close(started)
		<-release
		return okResult(), nil
	}
	if _, err := e.svc.StartBatch(context.Background(), who, []string{id}); err != nil {
		t.Fatal(err)
	}
	<-started
	if !e.svc.BatchStatus().Running {
		t.Fatal("пачка не помечена как идущая")
	}
	if _, err := e.svc.StartBatch(context.Background(), who, []string{id}); !errors.Is(err, ErrBatchRunning) {
		t.Fatalf("повторный запуск: %v", err)
	}
	close(release)
	waitBatch(t, e.svc)
	// Неизвестный id — отказ целиком, пачка не запускается.
	_, err := e.svc.StartBatch(context.Background(), who, []string{e.add(pwOne), reqid.New()})
	if !errors.Is(err, store.ErrRouterNotFound) {
		t.Fatalf("неизвестный id: %v", err)
	}
	if e.svc.BatchStatus().Running {
		t.Fatal("пачка запущена с неизвестным id")
	}
}

func TestCloseStopsBatch(t *testing.T) {
	e := newEnv(t, nil)
	ids := make([]string, 4)
	for i := range ids {
		ids[i] = e.add(pwOne)
	}
	first := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	e.chk.fn = func(routeros.Target) (routeros.Result, error) {
		once.Do(func() { close(first) })
		<-release
		return okResult(), nil
	}
	if _, err := e.svc.StartBatch(context.Background(), who, ids); err != nil {
		t.Fatal(err)
	}
	<-first
	done := make(chan struct{})
	go func() { e.svc.Close(); close(done) }()
	time.Sleep(20 * time.Millisecond)
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close не дождался пачки")
	}
	if e.chk.calls() != 1 {
		t.Fatalf("после остановки продолжались проверки: %d", e.chk.calls())
	}
}

// TestNothingSensitiveLeaks — ни пароль, ни адрес, ни название, ни логин не попадают в журнал, метрики, аудит и тексты
// ошибок.
func TestNothingSensitiveLeaks(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	ok := e.add(pwOne)
	bad := e.add(pwTwo)
	e.chk.fn = func(tg routeros.Target) (routeros.Result, error) {
		if tg.Password == pwTwo {
			return authFailed(tg)
		}
		return okResult(), nil
	}
	var errTexts []string
	for _, id := range []string{ok, bad} {
		if _, err := e.svc.Check(ctx, who, id); err != nil {
			errTexts = append(errTexts, err.Error())
		}
	}
	for _, err := range []error{ErrNoPassword, ErrPaused, ErrCheckInProgress, ErrBatchRunning, &TooSoonError{RetryAfter: time.Second},
		&TimeoutError{Err: errors.New("x")}, &SecretsError{Err: errors.New("x")}} {
		errTexts = append(errTexts, err.Error())
	}
	_, err := e.svc.Check(ctx, who, bad)
	errTexts = append(errTexts, err.Error())
	var all strings.Builder
	all.WriteString(e.logs.String())
	if err := e.reg.WriteText(&all); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{ok, bad} {
		items, err := e.st.ListAudit(ctx, store.AuditFilter{MachineID: id, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			fmt.Fprintf(&all, "%+v\n", it)
		}
	}
	all.WriteString(strings.Join(errTexts, "\n"))
	text := all.String()
	for _, secret := range []string{pwOne, pwTwo, nameValue, userValue, "198.51.100."} {
		if strings.Contains(text, secret) {
			t.Errorf("в журнале, метриках, аудите или ошибках есть %q", secret)
		}
	}
	if !strings.Contains(e.logs.String(), ok) {
		t.Error("в журнале должен быть id роутера")
	}
}

func TestNewValidatesOptions(t *testing.T) {
	e := newEnv(t, nil)
	good := Options{Store: e.st, Checker: e.chk, MinInterval: time.Second, Concurrency: 1, Metrics: metrics.New(),
		Logger: slog.New(slog.NewTextHandler(e.logs, nil))}
	for name, mod := range map[string]func(*Options){
		"нет хранилища":  func(o *Options) { o.Store = nil },
		"нет клиента":    func(o *Options) { o.Checker = nil },
		"нет метрик":     func(o *Options) { o.Metrics = nil },
		"нет журнала":    func(o *Options) { o.Logger = nil },
		"интервал < 0":   func(o *Options) { o.MinInterval = -1 },
		"параллельность": func(o *Options) { o.Concurrency = 0 },
	} {
		o := good
		mod(&o)
		if _, err := New(o); err == nil {
			t.Errorf("%s: ошибка не возвращена", name)
		}
	}
}
