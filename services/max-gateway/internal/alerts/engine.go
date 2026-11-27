// Package alerts — движок мониторинга домофонов: цикл проверки, переходы
// состояния и оповещения в MAX. Связывает источник панелей (panelsrc),
// проверку доступности (watch), состояние (store) и отправку (maxclient).
package alerts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"bitrix-auto/services/max-gateway/internal/domain"
	"bitrix-auto/services/max-gateway/internal/maxclient"
	"bitrix-auto/services/max-gateway/internal/metrics"
	"bitrix-auto/services/max-gateway/internal/panelsrc"
	"bitrix-auto/services/max-gateway/internal/store"
	"bitrix-auto/services/max-gateway/internal/watch"
)

// ErrBusy — цикл уже выполняется.
var ErrBusy = errors.New("цикл проверки уже идёт")

// Метрики движка.
const (
	metricChecks    = "max_gw_checks_total"           // проверки панелей: результат (up, down)
	metricTransit   = "max_gw_transitions_total"      // переходы состояния: вид (down, up)
	metricAlerts    = "max_gw_alerts_sent_total"      // отправленные оповещения: результат (ok, error)
	metricCycle     = "max_gw_cycle_duration_seconds" // длительность цикла
	metricCycleFail = "max_gw_cycle_errors_total"     // циклы с ошибкой
)

// Config — настройки движка.
type Config struct {
	// Interval, CheckTimeout — период и срок проверки (из конфигурации).
	Interval     time.Duration
	CheckTimeout time.Duration
	Concurrency  int
	// ChatID — id чата MAX (0 — оповещения невозможны).
	ChatID int64
	// Defaults — настройки оповещений по умолчанию (перекрываются из store).
	Defaults store.AlertSettings
}

// Engine — движок мониторинга и оповещений. Безопасен для горутин.
type Engine struct {
	cfg    Config
	src    panelsrc.Source
	check  watch.Checker
	st     *store.Store
	sender maxclient.Sender // nil — оповещения только в журнал
	log    *slog.Logger
	reg    *metrics.Registry

	mu      sync.Mutex
	running bool
	last    *store.RunRecord
}

// Options — зависимости движка.
type Options struct {
	Config  Config
	Source  panelsrc.Source
	Checker watch.Checker
	Store   *store.Store
	Sender  maxclient.Sender // может быть nil
	Logger  *slog.Logger
	Metrics *metrics.Registry
}

// New создаёт движок.
func New(o Options) (*Engine, error) {
	switch {
	case o.Source == nil || o.Store == nil || o.Logger == nil || o.Metrics == nil:
		return nil, errors.New("alerts: не заданы зависимости")
	case o.Config.Interval <= 0:
		return nil, errors.New("alerts: не задан интервал проверки")
	case o.Config.CheckTimeout <= 0:
		return nil, errors.New("alerts: не задан срок проверки")
	}
	o.Metrics.Counter(metricChecks, "Проверки панелей домофонов по результату.", "result")
	o.Metrics.Counter(metricTransit, "Подтверждённые переходы состояния панелей.", "kind")
	o.Metrics.Counter(metricAlerts, "Оповещения в MAX по результату отправки.", "result")
	o.Metrics.Histogram(metricCycle, "Длительность цикла проверки.", metrics.DurationBuckets)
	o.Metrics.Counter(metricCycleFail, "Циклы проверки, завершившиеся ошибкой.")
	check := o.Checker
	if check == nil {
		check = watch.TCPChecker
	}
	return &Engine{cfg: o.Config, src: o.Source, check: check, st: o.Store, sender: o.Sender,
		log: o.Logger, reg: o.Metrics}, nil
}

// Loop запускает фоновый цикл: сразу и далее каждые Interval. Возвращает при
// отмене ctx. Ошибки цикла не прерывают цикл (пишутся в журнал).
func (e *Engine) Loop(ctx context.Context) error {
	t := time.NewTimer(0)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		if _, err := e.Run(ctx); err != nil && !errors.Is(err, ErrBusy) {
			e.log.Error("цикл проверки домофонов завершился ошибкой", "err", err.Error())
		}
		t.Reset(e.cfg.Interval)
	}
}

// Run выполняет один цикл. Занятый цикл — ErrBusy.
func (e *Engine) Run(ctx context.Context) (store.RunRecord, error) {
	if !e.acquire() {
		return store.RunRecord{}, ErrBusy
	}
	defer e.release()
	start := time.Now().UTC()
	run := store.RunRecord{StartedAt: start}

	settings, err := e.st.LoadAlertSettings(ctx, e.cfg.Defaults)
	if err != nil {
		return e.finish(ctx, run, err)
	}
	th := domain.Thresholds{DownAfter: time.Duration(settings.DownAfterSeconds) * time.Second, ConfirmOK: settings.ConfirmOK}
	if !th.Valid() {
		th = domain.DefaultThresholds()
	}

	obs, err := watch.CheckAll(ctx, e.src, e.check, e.cfg.CheckTimeout, e.cfg.Concurrency)
	if err != nil {
		return e.finish(ctx, run, err)
	}
	run.Total = len(obs)

	statuses, err := e.st.Statuses(ctx)
	if err != nil {
		return e.finish(ctx, run, err)
	}
	keep := make([]string, 0, len(obs))
	for _, o := range obs {
		keep = append(keep, o.Panel.ID)
	}

	var (
		events []domain.Event
	)
	// Единое «сейчас» цикла: и updated_at состояния, и метка оповещений берутся из
	// него, чтобы записи одного цикла не расходились по времени.
	now := time.Now().UTC()
	for _, o := range obs {
		cur := statuses[o.Panel.ID]
		cur.Panel = o.Panel
		next := domain.Advance(cur, o, th)
		if err := e.st.SaveStatus(ctx, next.Status, now); err != nil {
			return e.finish(ctx, run, err)
		}
		if o.Online {
			run.Up++
			e.reg.Inc(metricChecks, "up")
		} else {
			run.Down++
			e.reg.Inc(metricChecks, "down")
		}
		if next.Event != nil {
			events = append(events, *next.Event)
		}
	}
	// Панели, которых больше нет в источнике, убираем из состояния. Пустой список
	// НЕ считается «все панели исчезли»: это почти всегда сбой чтения источника;
	// очистка в этом случае стёрла бы счётчики подтверждения и следующее падение
	// панели не дало бы оповещения.
	if len(keep) > 0 {
		if err := e.st.DropMissing(ctx, keep); err != nil {
			return e.finish(ctx, run, err)
		}
	}
	run.Events = len(events)
	for _, ev := range events {
		e.reg.Inc(metricTransit, string(ev.Kind))
		sent := e.notify(ctx, ev, settings.Enabled)
		rec := store.AlertRecord{TS: now, DeviceID: ev.Panel.ID, Site: ev.Panel.Site,
			Entrance: ev.Panel.Entrance, Host: ev.Panel.Host, Kind: ev.Kind, Sent: sent}
		if err := e.st.AddAlert(ctx, rec); err != nil {
			e.log.Error("оповещение не записано в журнал", "err", err.Error(), "device", ev.Panel.ID)
		}
		if sent {
			run.Sent++
		}
	}
	return e.finish(ctx, run, nil)
}

// notify отправляет сообщение о переходе в MAX; возвращает true, если сообщение
// ушло. Выключенные оповещения или отсутствие клиента — только журнал.
func (e *Engine) notify(ctx context.Context, ev domain.Event, enabled bool) bool {
	text := message(ev)
	if !enabled || e.sender == nil || e.cfg.ChatID == 0 {
		e.log.Info("оповещение (без отправки)", "kind", string(ev.Kind), "device", ev.Panel.ID, "text", text)
		return false
	}
	if _, err := e.sender.Send(ctx, e.cfg.ChatID, text); err != nil {
		e.reg.Inc(metricAlerts, "error")
		e.log.Error("оповещение не отправлено в MAX", "kind", string(ev.Kind), "device", ev.Panel.ID, "err", err.Error())
		return false
	}
	e.reg.Inc(metricAlerts, "ok")
	e.log.Info("оповещение отправлено в MAX", "kind", string(ev.Kind), "device", ev.Panel.ID)
	return true
}

// acquire занимает движок; false — цикл уже идёт.
func (e *Engine) acquire() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.running {
		return false
	}
	e.running = true
	return true
}

func (e *Engine) release() {
	e.mu.Lock()
	e.running = false
	e.mu.Unlock()
}

// finish сохраняет итог цикла и возвращает его.
func (e *Engine) finish(ctx context.Context, run store.RunRecord, cause error) (store.RunRecord, error) {
	run.FinishedAt = time.Now().UTC()
	e.reg.Observe(metricCycle, run.FinishedAt.Sub(run.StartedAt))
	if cause != nil {
		run.Error = cause.Error()
		e.reg.Inc(metricCycleFail)
	}
	if err := e.st.AddRun(ctx, run); err != nil {
		e.log.Error("итог цикла не сохранён", "err", err.Error())
	}
	e.mu.Lock()
	e.last = &run
	e.mu.Unlock()
	return run, cause
}

// Last возвращает итог последнего цикла (для API) и признак «цикл идёт».
func (e *Engine) Last(ctx context.Context) (store.RunRecord, bool, bool) {
	e.mu.Lock()
	running := e.running
	cached := e.last
	e.mu.Unlock()
	if cached != nil {
		return *cached, true, running
	}
	if rec, ok, err := e.st.LastRun(ctx); err == nil && ok {
		return rec, true, running
	}
	return store.RunRecord{}, false, running
}

// Running сообщает, выполняется ли цикл прямо сейчас.
func (e *Engine) Running() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running
}

// message формирует текст оповещения (без ПДн: только адрес и подъезд панели).
func message(ev domain.Event) string {
	where := join(ev.Panel.Site, ev.Panel.Entrance)
	switch ev.Kind {
	case domain.EventDown:
		return fmt.Sprintf("🔴 Домофон недоступен: %s (%s). Нет связи %s.",
			where, ev.Panel.Host, round(ev.FailedFor))
	case domain.EventUp:
		return fmt.Sprintf("🟢 Домофон на связи: %s (%s). Был недоступен %s.",
			where, ev.Panel.Host, round(ev.DownFor))
	}
	return fmt.Sprintf("Домофон %s (%s): %s", where, ev.Panel.Host, ev.Kind)
}

func join(a, b string) string {
	switch {
	case a == "" && b == "":
		return "панель"
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + " — " + b
}

func round(d time.Duration) string {
	if d < time.Minute {
		return "меньше минуты"
	}
	d = d.Round(time.Minute)
	if h := d / time.Hour; h > 0 {
		return fmt.Sprintf("%d ч %d мин", h, (d%time.Hour)/time.Minute)
	}
	return fmt.Sprintf("%d мин", d/time.Minute)
}

// String без секретов — для журнала при старте.
func (c Config) String() string {
	return strings.TrimSpace(fmt.Sprintf("interval=%s check_timeout=%s chat_id_set=%t",
		c.Interval, c.CheckTimeout, c.ChatID != 0))
}
