package alerts

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/max-gateway/internal/domain"
	"bitrix-auto/services/max-gateway/internal/metrics"
	"bitrix-auto/services/max-gateway/internal/store"
)

// Все данные в тестах выдуманы: только адреса и подъезды панелей.

var fixedNow = time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)

const testChatID int64 = 123456789

// fakeSource — подмена источника списка домофонов.
type fakeSource struct {
	panels []domain.Device
	err    error
}

func (f *fakeSource) List(context.Context) ([]domain.Device, error) { return f.panels, f.err }
func (f *fakeSource) Ready(context.Context) error                   { return f.err }

// sentMsg — одно отправленное сообщение.
type sentMsg struct {
	chatID int64
	text   string
}

// fakeSender — подмена отправки в MAX: складывает сообщения в срез.
type fakeSender struct {
	mu   sync.Mutex
	msgs []sentMsg
	err  error
}

func (s *fakeSender) Send(_ context.Context, chatID int64, text string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return "", s.err
	}
	s.msgs = append(s.msgs, sentMsg{chatID: chatID, text: text})
	return "mid-1", nil
}

func (s *fakeSender) Me(context.Context) error { return nil }

func (s *fakeSender) messages() []sentMsg {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sentMsg(nil), s.msgs...)
}

// checkerAlways возвращает один и тот же признак доступности (время фиксировано).
func checkerAlways(online bool) func(context.Context, domain.Device, time.Duration) domain.Observation {
	return func(_ context.Context, d domain.Device, _ time.Duration) domain.Observation {
		o := domain.Observation{Device: d, Online: online, At: fixedNow, Known: true}
		if !online {
			o.Err = "нет связи"
		}
		return o
	}
}

// stepChecker — проверка с растущим временем: каждый вызов сдвигает время на step
// (нужно для порога по времени), а on(i) задаёт доступность на i-м вызове.
type stepChecker struct {
	mu   sync.Mutex
	call int
	step time.Duration
	on   func(i int) bool
}

func (c *stepChecker) check(_ context.Context, d domain.Device, _ time.Duration) domain.Observation {
	c.mu.Lock()
	i := c.call
	c.call++
	c.mu.Unlock()
	o := domain.Observation{Device: d, Online: c.on(i), At: fixedNow.Add(time.Duration(i) * c.step), Known: true}
	if !o.Online {
		o.Err = "нет связи"
	}
	return o
}

// newEngine собирает движок с подменёнными зависимостями.
func newEngine(t *testing.T, check func(context.Context, domain.Device, time.Duration) domain.Observation,
	src *fakeSource, sender *fakeSender, cfg Config) (*Engine, *store.Store, *metrics.Registry) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "t.db"),
		func() time.Time { return fixedNow })
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	reg := metrics.New()
	if cfg.Interval <= 0 {
		cfg.Interval = time.Minute
	}
	if cfg.CheckTimeout <= 0 {
		cfg.CheckTimeout = time.Second
	}
	if cfg.ChatID == 0 {
		cfg.ChatID = testChatID
	}
	e, err := New(Options{
		Config:  cfg,
		Source:  src,
		Checker: check,
		Store:   st,
		Sender:  sender,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Metrics: reg,
	})
	if err != nil {
		t.Fatalf("alerts.New: %v", err)
	}
	return e, st, reg
}

// onePanel — источник с единственной панелью.
func onePanel() *fakeSource {
	return &fakeSource{panels: []domain.Device{
		{ID: "iw-10-0-0-5", Kind: domain.KindDomophone, Site: "МКД Тестовая 1", Entrance: "подъезд 1", Host: "10.0.0.5"},
	}}
}

func TestNew_Validation(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cases := map[string]Options{
		"no_source":  {Store: &store.Store{}, Logger: log, Metrics: metrics.New()},
		"no_store":   {Source: onePanel(), Logger: log, Metrics: metrics.New()},
		"no_logger":  {Source: onePanel(), Store: &store.Store{}, Metrics: metrics.New()},
		"no_metrics": {Source: onePanel(), Store: &store.Store{}, Logger: log},
		"no_interval": {Source: onePanel(), Store: &store.Store{}, Logger: log, Metrics: metrics.New(),
			Config: Config{CheckTimeout: time.Second}},
		"no_timeout": {Source: onePanel(), Store: &store.Store{}, Logger: log, Metrics: metrics.New(),
			Config: Config{Interval: time.Minute}},
	}
	for name, o := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := New(o); err == nil {
				t.Error("ожидалась ошибка")
			}
		})
	}
}

// Панель падает, когда молчит дольше порога: ровно одно сообщение «🔴», запись в
// журнале sent=true и метрика перехода.
func TestRun_DownAlertSentOnce(t *testing.T) {
	src := onePanel()
	sender := &fakeSender{}
	// Порог 2 минуты, шаг проверки 1 минута: падение подтверждается на 3-м цикле.
	cfg := Config{Defaults: store.AlertSettings{Enabled: true, DownAfterSeconds: 120, ConfirmOK: 2}}
	sc := &stepChecker{step: time.Minute, on: func(int) bool { return false }}
	e, st, reg := newEngine(t, sc.check, src, sender, cfg)

	var last store.RunRecord
	var err error
	for i := 0; i < 3; i++ {
		if last, err = e.Run(context.Background()); err != nil {
			t.Fatalf("цикл %d: %v", i+1, err)
		}
	}

	msgs := sender.messages()
	if len(msgs) != 1 {
		t.Fatalf("сообщений %d, ожидалось 1: %+v", len(msgs), msgs)
	}
	if !strings.Contains(msgs[0].text, "🔴") || !strings.Contains(msgs[0].text, "10.0.0.5") {
		t.Errorf("текст сообщения: %q", msgs[0].text)
	}
	if msgs[0].chatID != testChatID {
		t.Errorf("chatID = %d, ожидалось %d", msgs[0].chatID, testChatID)
	}
	if last.Events != 1 || last.Sent != 1 || last.Down != 1 || last.Up != 0 {
		t.Errorf("итог цикла: %+v", last)
	}

	alerts, err := st.Alerts(context.Background(), 10)
	if err != nil {
		t.Fatalf("Alerts: %v", err)
	}
	if len(alerts) != 1 {
		t.Fatalf("записей журнала %d, ожидалось 1", len(alerts))
	}
	if alerts[0].Kind != domain.EventDown || !alerts[0].Sent {
		t.Errorf("запись журнала: %+v", alerts[0])
	}

	if got := reg.Total(metricTransit, "kind", "down"); got != 1 {
		t.Errorf("метрика переходов down = %v, ожидалось 1", got)
	}
	if got := reg.Total(metricChecks, "result", "down"); got != 3 {
		t.Errorf("метрика проверок down = %v, ожидалось 3", got)
	}
}

// Оповещения выключены: сообщение не отправляется, но запись в журнале есть
// (sent=false).
func TestRun_AlertsDisabled(t *testing.T) {
	src := onePanel()
	sender := &fakeSender{}
	// Порог 1 минута, шаг 1 минута: падение подтверждается на 2-м цикле.
	cfg := Config{Defaults: store.AlertSettings{Enabled: false, DownAfterSeconds: 60, ConfirmOK: 1}}
	sc := &stepChecker{step: time.Minute, on: func(int) bool { return false }}
	e, st, _ := newEngine(t, sc.check, src, sender, cfg)

	for i := 0; i < 2; i++ {
		if _, err := e.Run(context.Background()); err != nil {
			t.Fatalf("Run %d: %v", i+1, err)
		}
	}
	if msgs := sender.messages(); len(msgs) != 0 {
		t.Fatalf("выключенные оповещения не должны отправляться: %+v", msgs)
	}
	alerts, err := st.Alerts(context.Background(), 10)
	if err != nil {
		t.Fatalf("Alerts: %v", err)
	}
	if len(alerts) != 1 || alerts[0].Sent {
		t.Fatalf("ожидалась запись sent=false, получено %+v", alerts)
	}
}

// Восстановление: после падения возврат отправляет «🟢».
func TestRun_RecoveryAlert(t *testing.T) {
	src := onePanel()
	sender := &fakeSender{}
	// Порог падения 1 минута, возврат — 2 удачи. Чередование: 2 неудачи (падение),
	// затем 2 удачи (возврат).
	cfg := Config{Defaults: store.AlertSettings{Enabled: true, DownAfterSeconds: 60, ConfirmOK: 2}}
	sc := &stepChecker{step: time.Minute, on: func(i int) bool { return i >= 2 }}
	e, _, _ := newEngine(t, sc.check, src, sender, cfg)
	ctx := context.Background()

	for i := 0; i < 4; i++ { // i=0 off, i=1 off (падение), i=2 on, i=3 on (возврат)
		if _, err := e.Run(ctx); err != nil {
			t.Fatalf("Run %d: %v", i+1, err)
		}
	}

	msgs := sender.messages()
	if len(msgs) != 2 {
		t.Fatalf("сообщений %d, ожидалось 2: %+v", len(msgs), msgs)
	}
	if !strings.Contains(msgs[0].text, "🔴") {
		t.Errorf("первое сообщение — падение: %q", msgs[0].text)
	}
	if !strings.Contains(msgs[1].text, "🟢") || !strings.Contains(msgs[1].text, "на связи") {
		t.Errorf("текст восстановления: %q", msgs[1].text)
	}
}

// Отказ отправителя не роняет цикл, но в журнале sent=false.
func TestRun_SendError(t *testing.T) {
	src := onePanel()
	sender := &fakeSender{err: errors.New("MAX недоступен")}
	cfg := Config{Defaults: store.AlertSettings{Enabled: true, DownAfterSeconds: 60, ConfirmOK: 1}}
	sc := &stepChecker{step: time.Minute, on: func(int) bool { return false }}
	e, st, reg := newEngine(t, sc.check, src, sender, cfg)

	var run store.RunRecord
	var err error
	for i := 0; i < 2; i++ { // падение подтверждается на 2-м цикле
		if run, err = e.Run(context.Background()); err != nil {
			t.Fatalf("Run %d: %v", i+1, err)
		}
	}
	if run.Sent != 0 || run.Events != 1 {
		t.Errorf("итог цикла: %+v", run)
	}
	alerts, err := st.Alerts(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].Sent {
		t.Errorf("ожидалась запись sent=false: %+v", alerts)
	}
	if got := reg.Total(metricAlerts, "result", "error"); got != 1 {
		t.Errorf("метрика ошибок отправки = %v, ожидалось 1", got)
	}
}

// Run дважды подряд не блокируется, а параллельный Run во время выполнения
// возвращает ErrBusy.
func TestRun_BusyAndSequential(t *testing.T) {
	src := onePanel()
	sender := &fakeSender{}
	entered := make(chan struct{})
	unblock := make(chan struct{})
	check := func(_ context.Context, d domain.Device, _ time.Duration) domain.Observation {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-unblock
		return domain.Observation{Device: d, Online: true, At: fixedNow, Known: true}
	}
	e, _, _ := newEngine(t, check, src, sender, Config{})

	done := make(chan error, 1)
	go func() {
		_, err := e.Run(context.Background())
		done <- err
	}()

	<-entered // первый цикл вошёл в проверку
	if !e.Running() {
		t.Error("Running() = false во время выполнения цикла")
	}
	if _, err := e.Run(context.Background()); !errors.Is(err, ErrBusy) {
		t.Errorf("параллельный Run = %v, ожидалось ErrBusy", err)
	}

	close(unblock)
	if err := <-done; err != nil {
		t.Fatalf("первый Run: %v", err)
	}
	if e.Running() {
		t.Error("Running() = true после завершения цикла")
	}

	// Последовательный повтор не блокируется.
	if _, err := e.Run(context.Background()); err != nil {
		t.Fatalf("второй Run: %v", err)
	}
}

func TestLastAndRunning(t *testing.T) {
	src := onePanel()
	sender := &fakeSender{}
	e, _, _ := newEngine(t, checkerAlways(true), src, sender, Config{})

	if _, ok, running := e.Last(context.Background()); ok || running {
		t.Errorf("до первого цикла: ok=%v running=%v", ok, running)
	}
	if e.Running() {
		t.Error("Running() = true до первого цикла")
	}

	run, err := e.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	got, ok, running := e.Last(context.Background())
	if !ok || running {
		t.Fatalf("после цикла: ok=%v running=%v", ok, running)
	}
	if got.StartedAt.IsZero() || got.Total != run.Total {
		t.Errorf("Last = %+v, ожидалось %+v", got, run)
	}
}

// Облачная камера: состояние берётся из карты облака, TCP не используется.
func TestRun_CloudCameraFromStates(t *testing.T) {
	src := &fakeSource{panels: []domain.Device{
		{ID: "dom-1", Kind: domain.KindDomophone, Site: "МКД", Entrance: "подъезд 1", Host: "10.0.0.5"},
	}}
	sender := &fakeSender{}
	reg := &fakeDiscovery{}
	cloud := &fakeCloud{states: map[string]domain.CloudState{
		"ipeye-abc": {Online: false, Known: true, Err: "нет в сети"},
	}}
	// Домофон онлайн, облачная камера в облаке — но её надо подтвердить в реестре.
	st := openStore(t)
	_ = st.UpsertManual(context.Background(), store.RegistryEntry{
		ID: "ipeye-abc", Kind: domain.KindCloudCamera, Label: "Камера 1", Devcode: "abc",
		Enabled: true,
	}, fixedNow)
	// Серия неудач уже идёт дольше порога: падение подтверждается в первом же цикле.
	_ = st.SaveStatus(context.Background(), domain.Status{
		Device:    domain.Device{ID: "ipeye-abc", Kind: domain.KindCloudCamera, Label: "Камера 1", Devcode: "abc"},
		State:     domain.StateUnknown,
		DownSince: fixedNow.Add(-time.Hour),
	}, fixedNow)
	e, err := New(Options{
		Config:    Config{Interval: time.Minute, CheckTimeout: time.Second, ChatID: testChatID},
		Source:    src,
		Discovery: reg,
		States:    []StateSource{cloud},
		Checker:   checkerAlways(true),
		Store:     st,
		Sender:    sender,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Metrics:   metrics.New(),
	})
	if err != nil {
		t.Fatalf("alerts.New: %v", err)
	}

	for i := 0; i < 2; i++ {
		if _, err := e.Run(context.Background()); err != nil {
			t.Fatalf("Run %d: %v", i+1, err)
		}
	}
	alerts, err := st.Alerts(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].Kind != domain.EventDown || alerts[0].DeviceKind != domain.KindCloudCamera {
		t.Fatalf("ожидалось падение облачной камеры, получено %+v", alerts)
	}
	if cloud.calls == 0 {
		t.Error("снимок облака не запрошен")
	}
}

// Камера за шлюзом Redline: состояние берётся у шлюза (external), TCP не используется.
func TestRun_GatewayCameraFromStates(t *testing.T) {
	src := &fakeSource{panels: []domain.Device{}}
	sender := &fakeSender{}
	states := &fakeCloud{states: map[string]domain.CloudState{
		"redline-cam-mkr17-1": {Online: false, Known: true, Err: "нет связи"},
	}}
	st := openStore(t)
	_ = st.UpsertManual(context.Background(), store.RegistryEntry{
		ID: "redline-cam-mkr17-1", Kind: domain.KindGatewayCamera, Label: "Строение 1", Enabled: true,
	}, fixedNow)
	_ = st.SaveStatus(context.Background(), domain.Status{
		Device:    domain.Device{ID: "redline-cam-mkr17-1", Kind: domain.KindGatewayCamera, Label: "Строение 1"},
		State:     domain.StateUnknown,
		DownSince: fixedNow.Add(-time.Hour),
	}, fixedNow)
	e, err := New(Options{
		Config:  Config{Interval: time.Minute, CheckTimeout: time.Second, ChatID: testChatID},
		Source:  src,
		States:  []StateSource{states},
		Checker: checkerAlways(true),
		Store:   st,
		Sender:  sender,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Metrics: metrics.New(),
	})
	if err != nil {
		t.Fatalf("alerts.New: %v", err)
	}
	if _, err := e.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	alerts, err := st.Alerts(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].Kind != domain.EventDown || alerts[0].DeviceKind != domain.KindGatewayCamera {
		t.Fatalf("ожидалось падение камеры за шлюзом, получено %+v", alerts)
	}
}

// fakeDiscovery — подмена автопоиска камер.
type fakeDiscovery struct {
	devices []domain.Device
	failed  []string
}

func (f *fakeDiscovery) Discover(context.Context) ([]domain.Device, []string) {
	return f.devices, f.failed
}

func (f *fakeDiscovery) Ready(context.Context) []string { return nil }

// fakeCloud — подмена снапшота облака.
type fakeCloud struct {
	states map[string]domain.CloudState
	calls  int
}

func (f *fakeCloud) States(context.Context) map[string]domain.CloudState {
	f.calls++
	return f.states
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "t.db"),
		func() time.Time { return fixedNow })
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestMessage(t *testing.T) {
	p := domain.Device{ID: "iw-10-0-0-5", Kind: domain.KindDomophone, Site: "МКД Тестовая 1", Entrance: "подъезд 1", Host: "10.0.0.5"}

	down := message(domain.Event{Kind: domain.EventDown, Device: p, FailedFor: 25 * time.Minute})
	if !strings.Contains(down, "10.0.0.5") || !strings.Contains(down, "недоступен") || !strings.Contains(down, "Домофон") {
		t.Errorf("сообщение о падении: %q", down)
	}
	if !strings.Contains(down, "25 мин") {
		t.Errorf("длительность молчания в сообщении о падении: %q", down)
	}

	up := message(domain.Event{Kind: domain.EventUp, Device: p, DownFor: 90 * time.Minute})
	if !strings.Contains(up, "10.0.0.5") || !strings.Contains(up, "на связи") {
		t.Errorf("сообщение о возврате: %q", up)
	}
	if !strings.Contains(up, "1 ч 30 мин") {
		t.Errorf("длительность недоступности: %q", up)
	}

	cam := domain.Device{ID: "cam-1", Kind: domain.KindCamera, Label: "Cam2", Host: "11.100.81.2"}
	cd := message(domain.Event{Kind: domain.EventDown, Device: cam, FailedFor: 5 * time.Minute})
	if !strings.Contains(cd, "Камера") || !strings.Contains(cd, "Cam2") {
		t.Errorf("сообщение о камере: %q", cd)
	}

	cloud := domain.Device{ID: "ipeye-1", Kind: domain.KindCloudCamera, Label: "Камера паркинг"}
	cup := message(domain.Event{Kind: domain.EventDown, Device: cloud, FailedFor: 5 * time.Minute})
	if !strings.Contains(cup, "Облачная камера") || !strings.Contains(cup, "Камера паркинг") {
		t.Errorf("сообщение об облачной камере: %q", cup)
	}
}
