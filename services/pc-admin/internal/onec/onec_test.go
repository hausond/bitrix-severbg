package onec_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/onec"
	"bitrix-auto/services/pc-admin/internal/onec/onectest"
	"bitrix-auto/services/pc-admin/internal/smbshare"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Выдуманные учётные данные: тесты проверяют, что они не попадают в журнал, аудит, метрики и JSON.
const (
	testUser = "example-smb-user"
	testPass = "example-smb-secret-77"
)

var t0 = time.Date(2026, 11, 9, 8, 0, 0, 0, time.UTC)

// fakeClock — часы с ручным ходом: After регистрирует таймер, Advance двигает время и будит созревшие.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []fakeTimer
}

type fakeTimer struct {
	at time.Time
	ch chan time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	c.timers = append(c.timers, fakeTimer{at: c.now.Add(d), ch: ch})
	return ch
}

// Advance двигает время на d и будит таймеры, срок которых наступил.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var keep []fakeTimer
	var fire []fakeTimer
	for _, tm := range c.timers {
		if !tm.at.After(c.now) {
			fire = append(fire, tm)
		} else {
			keep = append(keep, tm)
		}
	}
	c.timers = keep
	now := c.now
	c.mu.Unlock()
	for _, tm := range fire {
		tm.ch <- now
	}
}

// waitTimer ждёт, пока цикл не зарегистрирует таймер (чтобы Advance не опередил его).
func (c *fakeClock) waitTimer(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		n := len(c.timers)
		c.mu.Unlock()
		if n > 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("цикл не зарегистрировал таймер")
}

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

type env struct {
	st    *store.Store
	share *onectest.Share
	clock *fakeClock
	reg   *metrics.Registry
	logs  *syncBuf
	svc   *onec.Service
	cfg   config.OneC
}

func testConfig() config.OneC {
	return config.OneC{User: domain.Secret(testUser), Password: domain.Secret(testPass), Domain: ".", ShareHost: "files.example.test",
		ShareName: "share", SharePath: "Версии 1с", CheckInterval: time.Hour, Timeout: 20 * time.Second}
}

func newEnv(t *testing.T, mutate func(*config.OneC)) *env {
	t.Helper()
	e := &env{share: &onectest.Share{}, clock: &fakeClock{now: t0}, reg: metrics.New(), logs: &syncBuf{}, cfg: testConfig()}
	if mutate != nil {
		mutate(&e.cfg)
	}
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "pc-admin.db"), e.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e.st = st
	e.svc = e.newService(t)
	return e
}

// newService собирает сервис на тех же базе, часах и обменке (перезапуск сервиса в тестах).
func (e *env) newService(t *testing.T) *onec.Service {
	t.Helper()
	svc, err := onec.New(onec.Options{Config: e.cfg, Dial: e.share.Dial, Store: e.st, Clock: e.clock, Metrics: e.reg,
		Logger: slog.New(slog.NewJSONHandler(e.logs, nil)), TickEvery: time.Minute,
		StartJitter: func(time.Duration) time.Duration { return 0 }})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func file(name string) smbshare.Entry {
	return smbshare.Entry{Name: name, Size: 141230450, ModTime: t0.Add(-time.Hour)}
}

func dir(name string) smbshare.Entry {
	return smbshare.Entry{Name: name, IsDir: true, ModTime: t0.Add(-2 * time.Hour)}
}

func (e *env) check(t *testing.T) onec.Outcome {
	t.Helper()
	out, err := e.svc.Check(context.Background(), "req-1")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// referenceAudit — записи аудита о смене эталона (все записи сервиса, без фильтра по машине).
func (e *env) audit(t *testing.T, action string) []store.AuditEntry {
	t.Helper()
	items, err := e.st.ListAudit(context.Background(), store.AuditFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var out []store.AuditEntry
	for _, it := range items {
		if it.Action == action {
			out = append(out, it)
		}
	}
	return out
}

func TestPickReference(t *testing.T) {
	cases := []struct {
		name    string
		entries []smbshare.Entry
		version string
		path    string
		kind    string
		code    string
	}{
		{"один файл", []smbshare.Entry{file("setuptc64_8_3_27_2342.rar")}, "8.3.27.2342", "setuptc64_8_3_27_2342.rar", "file", ""},
		{"максимум числом, не строкой", []smbshare.Entry{dir("8.3.9.2033"), dir("8.3.10.2561"), dir("8.3.24.1667")}, "8.3.24.1667", "8.3.24.1667", "dir", ""},
		{"8.3.9 меньше 8.3.10", []smbshare.Entry{dir("8_3_9_2033"), dir("8_3_10_2561")}, "8.3.10.2561", "8_3_10_2561", "dir", ""},
		{"смесь каталогов и файлов", []smbshare.Entry{file("windows64full_8_3_24_1667.rar"), dir("8.3.25.1445"), file("readme.txt"), dir("Архив")},
			"8.3.25.1445", "8.3.25.1445", "dir", ""},
		{"равные версии: каталог раньше файла", []smbshare.Entry{file("setup_8_3_27_2342.rar"), dir("8.3.27.2342")}, "8.3.27.2342", "8.3.27.2342", "dir", ""},
		{"равные файлы: по имени", []smbshare.Entry{file("b_8_3_27_2342.rar"), file("a_8_3_27_2342.rar")}, "8.3.27.2342", "a_8_3_27_2342.rar", "file", ""},
		{"пустая папка", nil, "", "", "", domain.OneCErrNoVersion},
		{"только мусор", []smbshare.Entry{file("readme.txt"), dir("Архив"), file("setup64.exe")}, "", "", "", domain.OneCErrNoVersion},
	}
	for _, c := range cases {
		got := onec.PickReference(c.entries)
		if got.ErrorCode != c.code {
			t.Errorf("%s: код %q, ожидался %q", c.name, got.ErrorCode, c.code)
			continue
		}
		if c.code == "" && (got.Version.String() != c.version || got.SourceRelPath != c.path || got.SourceKind != c.kind) {
			t.Errorf("%s: %v %q %q", c.name, got.Version, got.SourceRelPath, got.SourceKind)
		}
	}
}

func TestCheck_NotConfigured(t *testing.T) {
	e := newEnv(t, func(c *config.OneC) { *c = config.OneC{CheckInterval: time.Hour, Timeout: time.Second} })
	if e.svc.Configured() {
		t.Fatal("функция должна быть выключена")
	}
	if _, err := e.svc.Check(context.Background(), ""); !errors.Is(err, onec.ErrNotConfigured) {
		t.Errorf("ожидалась ErrNotConfigured: %v", err)
	}
	if e.share.Dials() != 0 {
		t.Error("без настроек к обменке не обращаются")
	}
	ov, err := e.svc.Overview(context.Background())
	if err != nil || ov.Configured || ov.Reference != nil {
		t.Errorf("%+v %v", ov, err)
	}
}

func TestCheck_FirstDetectionAndChangeAudit(t *testing.T) {
	e := newEnv(t, nil)
	e.share.Set(file("setuptc64_8_3_26_1540.rar"))
	out := e.check(t)
	if out.ErrorCode != "" || out.Reference.Version != "8.3.26.1540" || out.Reference.Stale || out.Reference.SourceKind != "file" {
		t.Fatalf("первая проверка: %+v", out)
	}
	if p := e.share.LastParams(); p.Host != "files.example.test" || p.Share != "share" || p.Domain != "." {
		t.Errorf("параметры подключения: %+v", p)
	}
	changes := e.audit(t, domain.ActionOneCReference)
	if len(changes) != 1 || changes[0].Actor != domain.ActorSystem || !strings.Contains(changes[0].Detail, "8.3.26.1540") {
		t.Fatalf("аудит первой проверки: %+v", changes)
	}

	// Повторная проверка без смены — аудита нет.
	e.clock.Advance(time.Hour)
	e.check(t)
	if got := e.audit(t, domain.ActionOneCReference); len(got) != 1 {
		t.Errorf("без смены аудит не пишется: %d записей", len(got))
	}
	ref, _, _ := e.st.GetOneCReference(context.Background())
	if ref.DetectedAt == nil || !ref.DetectedAt.Equal(t0) || ref.CheckedAt == nil || !ref.CheckedAt.Equal(t0.Add(time.Hour)) {
		t.Errorf("detected_at остаётся временем смены, checked_at — последней проверки: %+v", ref)
	}

	// Смена версии — ровно одна запись «A → B».
	e.share.Set(file("setuptc64_8_3_26_1540.rar"), file("setuptc64_8_3_27_2342.rar"))
	e.clock.Advance(time.Hour)
	out = e.check(t)
	if out.Reference.Version != "8.3.27.2342" || out.Reference.PreviousVersion != "8.3.26.1540" {
		t.Fatalf("после смены: %+v", out.Reference)
	}
	changes = e.audit(t, domain.ActionOneCReference)
	if len(changes) != 2 || changes[0].Detail != "эталон 1С: 8.3.26.1540 → 8.3.27.2342" || changes[0].Actor != domain.ActorSystem {
		t.Fatalf("аудит смены: %+v", changes)
	}
	// И снова без смены — ничего нового.
	e.clock.Advance(time.Hour)
	e.check(t)
	if got := e.audit(t, domain.ActionOneCReference); len(got) != 2 {
		t.Errorf("повтор после смены: %d записей", len(got))
	}
}

func TestCheck_ErrorCodesAndStale(t *testing.T) {
	e := newEnv(t, nil)
	e.share.Set(file("setup_8_3_27_2342.rar"))
	e.check(t)

	cases := []struct {
		name string
		do   func()
		code string
	}{
		{"недоступна", func() { e.share.FailDial(fmt.Errorf("%w: сбой соединения", smbshare.ErrUnreachable)) }, domain.OneCErrUnreachable},
		{"неверная учётка", func() { e.share.FailDial(fmt.Errorf("%w: код", smbshare.ErrAuth)) }, domain.OneCErrAuthFailed},
		{"нет пути", func() { e.share.Set(); e.share.FailList(fmt.Errorf("%w", smbshare.ErrNotFound)) }, domain.OneCErrPathNotFound},
		{"нет ресурса", func() { e.share.FailDial(fmt.Errorf("%w", smbshare.ErrNotFound)) }, domain.OneCErrPathNotFound},
		{"пустая папка", func() { e.share.Set() }, domain.OneCErrNoVersion},
		{"прочая ошибка", func() { e.share.FailDial(errors.New("что-то странное")) }, domain.OneCErrUnreachable},
	}
	for _, c := range cases {
		c.do()
		e.clock.Advance(time.Minute)
		out := e.check(t)
		if out.ErrorCode != c.code {
			t.Errorf("%s: код %q, ожидался %q", c.name, out.ErrorCode, c.code)
		}
		// Последний известный эталон сохраняется и помечается устаревшим.
		if out.Reference.Version != "8.3.27.2342" || !out.Reference.Stale || out.Reference.ErrorCode != c.code {
			t.Errorf("%s: эталон при ошибке: %+v", c.name, out.Reference)
		}
	}
	// Ошибки не пишут «смену эталона».
	if got := e.audit(t, domain.ActionOneCReference); len(got) != 1 {
		t.Errorf("ошибки проверки не меняют эталон, записей %d", len(got))
	}
	// Читатель закрывается и при ошибке чтения каталога.
	e.share.Set(file("setup_8_3_27_2342.rar"))
	before := e.share.Closed()
	e.check(t)
	if e.share.Closed() != before+1 {
		t.Error("соединение с обменкой не закрыто")
	}
	// После удачной проверки stale снимается.
	ref, _, _ := e.st.GetOneCReference(context.Background())
	if ref.Stale || ref.ErrorCode != "" {
		t.Errorf("после удачной проверки: %+v", ref)
	}
}

func TestCheck_FirstCheckFailsThenNoReference(t *testing.T) {
	e := newEnv(t, nil)
	e.share.FailDial(fmt.Errorf("%w", smbshare.ErrUnreachable))
	out := e.check(t)
	if out.ErrorCode != domain.OneCErrUnreachable || out.Reference.Version != "" || out.Reference.Stale {
		t.Errorf("%+v", out)
	}
	if got := e.audit(t, domain.ActionOneCReference); len(got) != 0 {
		t.Errorf("смены эталона не было: %+v", got)
	}
}

func TestAutoCheck_Schedule(t *testing.T) {
	e := newEnv(t, nil)
	e.share.Set(file("setup_8_3_27_2342.rar"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.svc.Run(ctx) }()
	defer func() { cancel(); <-done }()

	// Первая проверка — на первом тике (сдвиг старта 0).
	e.clock.waitTimer(t)
	e.clock.Advance(time.Minute)
	waitFor(t, "первая проверка", func() bool { return e.share.Dials() == 1 })

	// Раньше интервала — не проверяет.
	for i := 0; i < 5; i++ {
		e.clock.waitTimer(t)
		e.clock.Advance(time.Minute)
	}
	time.Sleep(20 * time.Millisecond)
	if e.share.Dials() != 1 {
		t.Fatalf("до истечения интервала проверок быть не должно: %d", e.share.Dials())
	}
	// Интервал прошёл — вторая.
	e.clock.waitTimer(t)
	e.clock.Advance(time.Hour)
	waitFor(t, "вторая проверка", func() bool { return e.share.Dials() == 2 })
}

func TestAutoCheck_DisabledByInterval(t *testing.T) {
	e := newEnv(t, func(c *config.OneC) { c.CheckInterval = 0 })
	done := make(chan struct{})
	go func() { defer close(done); e.svc.Run(context.Background()) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("при интервале 0 автопроверка должна завершаться сразу")
	}
	if e.share.Dials() != 0 {
		t.Error("обращений к обменке быть не должно")
	}
}

func TestAutoCheck_StopsOnContext(t *testing.T) {
	e := newEnv(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.svc.Run(ctx) }()
	e.clock.waitTimer(t)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("цикл не остановился по контексту")
	}
}

func TestAutoCheck_BackoffWhenUnreachable(t *testing.T) {
	e := newEnv(t, nil)
	e.share.FailDial(fmt.Errorf("%w", smbshare.ErrUnreachable))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.svc.Run(ctx) }()
	defer func() { cancel(); <-done }()

	step := func(d time.Duration) {
		e.clock.waitTimer(t)
		e.clock.Advance(d)
		time.Sleep(15 * time.Millisecond)
	}
	step(time.Minute) // первая попытка
	waitFor(t, "первая попытка", func() bool { return e.share.Dials() == 1 })
	// После первой неудачи пауза ещё один интервал (1×), после второй — 2×, после третьей — 4×.
	step(time.Hour)
	waitFor(t, "вторая попытка", func() bool { return e.share.Dials() == 2 })
	step(time.Hour) // 1 ч прошёл, а нужно 2 ч
	if e.share.Dials() != 2 {
		t.Fatalf("после второй неудачи пауза 2 интервала, а попытка уже была: %d", e.share.Dials())
	}
	step(time.Hour)
	waitFor(t, "третья попытка", func() bool { return e.share.Dials() == 3 })
	// Предел паузы: 8 интервалов.
	for i := 0; i < 20; i++ {
		step(time.Hour)
	}
	if n := e.share.Dials(); n > 3+5 {
		t.Errorf("за 20 часов при пределе 8 ч попыток слишком много: %d", n)
	}
}

func TestAutoCheck_AuthFailedStopsUntilManualCheck(t *testing.T) {
	e := newEnv(t, nil)
	e.share.FailDial(fmt.Errorf("%w", smbshare.ErrAuth))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.svc.Run(ctx) }()
	defer func() { cancel(); <-done }()

	e.clock.waitTimer(t)
	e.clock.Advance(time.Minute)
	waitFor(t, "первая попытка", func() bool { return e.share.Dials() == 1 })
	waitFor(t, "пауза", func() bool { return e.svc.PausedReason() == domain.OneCErrAuthFailed })
	// Сколько бы времени ни прошло — повторных попыток нет.
	for i := 0; i < 30; i++ {
		e.clock.waitTimer(t)
		e.clock.Advance(time.Hour)
	}
	time.Sleep(30 * time.Millisecond)
	if e.share.Dials() != 1 {
		t.Fatalf("после отказа учётной записи автопроверки остановлены, попыток: %d", e.share.Dials())
	}
	if got := e.audit(t, domain.ActionOneCAutoPaused); len(got) != 1 || got[0].Actor != domain.ActorSystem || got[0].Result != domain.ResultError ||
		!strings.Contains(got[0].Detail, "smb_auth_failed") {
		t.Errorf("остановка автопроверок в аудите: %+v", got)
	}
	if v := e.reg.GaugeValue("pc_admin_onec_auto_check_paused"); v != 1 {
		t.Errorf("метрика паузы: %v", v)
	}
	ov, _ := e.svc.Overview(context.Background())
	if ov.PausedReason != domain.OneCErrAuthFailed {
		t.Errorf("обзор: %+v", ov)
	}

	// Ручная проверка с исправленными настройками снимает паузу, дальше автопроверки идут.
	e.share.Set(file("setup_8_3_27_2342.rar"))
	out, err := e.svc.Check(context.Background(), "req-2")
	if err != nil || out.ErrorCode != "" {
		t.Fatalf("%+v %v", out, err)
	}
	if e.svc.PausedReason() != "" {
		t.Error("ручная проверка должна снять паузу")
	}
	if v := e.reg.GaugeValue("pc_admin_onec_auto_check_paused"); v != 0 {
		t.Errorf("метрика после снятия: %v", v)
	}
	before := e.share.Dials()
	e.clock.waitTimer(t)
	e.clock.Advance(time.Hour)
	waitFor(t, "автопроверка после возобновления", func() bool { return e.share.Dials() > before })
}

func TestAutoCheck_AuthFailedManualCheckKeepsPause(t *testing.T) {
	e := newEnv(t, nil)
	e.share.FailDial(fmt.Errorf("%w", smbshare.ErrAuth))
	e.check(t)
	e.check(t) // повторный ручной отказ
	if e.svc.PausedReason() != domain.OneCErrAuthFailed {
		t.Error("пауза должна сохраниться")
	}
	// Вход в паузу пишется один раз.
	if got := e.audit(t, domain.ActionOneCAutoPaused); len(got) != 1 {
		t.Errorf("записей об остановке: %d", len(got))
	}
}

func TestAutoCheck_RestartKeepsPauseUntilSettingsChange(t *testing.T) {
	e := newEnv(t, nil)
	e.share.FailDial(fmt.Errorf("%w", smbshare.ErrAuth))
	e.check(t)
	dialsBefore := e.share.Dials()

	// Перезапуск с теми же настройками: автопроверка остаётся остановленной и не бьёт по учётке.
	svc := e.newService(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); svc.Run(ctx) }()
	for i := 0; i < 5; i++ {
		e.clock.waitTimer(t)
		e.clock.Advance(time.Hour)
	}
	time.Sleep(30 * time.Millisecond)
	cancel()
	<-done
	if e.share.Dials() != dialsBefore {
		t.Fatalf("перезапуск с теми же настройками не должен повторять неверный вход: %d → %d", dialsBefore, e.share.Dials())
	}
	if svc.PausedReason() != domain.OneCErrAuthFailed {
		t.Error("пауза должна восстановиться из базы")
	}

	// Перезапуск с новым паролем: проверки возобновляются.
	e.cfg.Password = domain.Secret(testPass + "-new")
	e.share.Set(file("setup_8_3_27_2342.rar"))
	svc2 := e.newService(t)
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() { defer close(done2); svc2.Run(ctx2) }()
	defer func() { cancel2(); <-done2 }()
	waitFor(t, "проверка после смены настроек", func() bool {
		e.clock.Advance(time.Hour)
		time.Sleep(3 * time.Millisecond)
		return e.share.Dials() > dialsBefore
	})
	if svc2.PausedReason() != "" {
		t.Error("с новыми настройками пауза не нужна")
	}
}

func TestNoSecretsLeak(t *testing.T) {
	e := newEnv(t, nil)
	for _, setup := range []func(){
		func() { e.share.Set(file("setup_8_3_27_2342.rar")) },
		func() { e.share.FailDial(fmt.Errorf("%w", smbshare.ErrAuth)) },
		func() { e.share.FailDial(fmt.Errorf("%w", smbshare.ErrUnreachable)) },
	} {
		setup()
		e.clock.Advance(time.Hour)
		e.check(t)
	}
	var texts []string
	texts = append(texts, e.logs.String())
	var mb bytes.Buffer
	if err := e.reg.WriteText(&mb); err != nil {
		t.Fatal(err)
	}
	texts = append(texts, mb.String())
	audit, _ := e.st.ListAudit(context.Background(), store.AuditFilter{Limit: 100})
	raw, _ := json.Marshal(audit)
	texts = append(texts, string(raw))
	ov, _ := e.svc.Overview(context.Background())
	raw, _ = json.Marshal(ov)
	texts = append(texts, string(raw), fmt.Sprintf("%v %+v %#v", ov, e.cfg, e.cfg))
	ref, _, _ := e.st.GetOneCReference(context.Background())
	texts = append(texts, fmt.Sprintf("%+v", ref))
	for _, s := range texts {
		for _, secret := range []string{testPass, testUser} {
			if strings.Contains(s, secret) {
				t.Fatalf("секрет %q попал в вывод: %.200s", secret[:7], s)
			}
		}
	}
	// Подпись настроек в базе — усечённая, а не пароль.
	fp, err := e.svc.Fingerprint(context.Background())
	if err != nil || len(fp) != 16 || strings.Contains(fp, testPass) {
		t.Errorf("подпись: %q %v", fp, err)
	}
}

func TestFingerprint_ChangesWithSettings(t *testing.T) {
	e := newEnv(t, nil)
	a, _ := e.svc.Fingerprint(context.Background())
	again, _ := e.svc.Fingerprint(context.Background())
	if a != again {
		t.Error("подпись должна быть стабильной")
	}
	e.cfg.Password = domain.Secret(testPass + "-changed")
	b, _ := e.newService(t).Fingerprint(context.Background())
	if a == b {
		t.Error("смена пароля должна менять подпись")
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("не дождались: %s", what)
}
