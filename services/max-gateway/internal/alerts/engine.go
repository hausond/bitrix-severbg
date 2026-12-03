// Package alerts — движок мониторинга устройств: цикл проверки, переходы
// состояния и оповещения в MAX. Связывает источники (panelsrc, реестр камер),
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
	metricChecks    = "max_gw_checks_total"           // проверки устройств: результат (up, down)
	metricTransit   = "max_gw_transitions_total"      // переходы состояния: вид (down, up)
	metricAlerts    = "max_gw_alerts_sent_total"      // отправленные оповещения: результат (ok, error)
	metricCycle     = "max_gw_cycle_duration_seconds" // длительность цикла
	metricCycleFail = "max_gw_cycle_errors_total"     // циклы с ошибкой
)

// Discovery — автопоиск камер: возвращает кандидатов и имена несработавших
// источников. Реализация — camerasrc.Discoverer.
type Discovery interface {
	Discover(ctx context.Context) ([]domain.Device, []string)
	Ready(ctx context.Context) []string
}

// CloudStates — источник состояний облачных камер за цикл (карта devcode → состояние).
// Реализация — camerasrc.IPEYE.States.
type CloudStates interface {
	States(ctx context.Context) map[string]domain.CloudState
}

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
	cfg       Config
	src       panelsrc.Source
	discovery Discovery   // может быть nil: автопоиск выключен
	cloud     CloudStates // может быть nil: облачных камер нет
	check     watch.Checker
	st        *store.Store
	sender    maxclient.Sender // nil — оповещения только в журнал
	log       *slog.Logger
	reg       *metrics.Registry

	mu      sync.Mutex
	running bool
	last    *store.RunRecord
}

// Options — зависимости движка.
type Options struct {
	Config    Config
	Source    panelsrc.Source
	Discovery Discovery   // может быть nil
	Cloud     CloudStates // может быть nil
	Checker   watch.Checker
	Store     *store.Store
	Sender    maxclient.Sender // может быть nil
	Logger    *slog.Logger
	Metrics   *metrics.Registry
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
	o.Metrics.Counter(metricChecks, "Проверки устройств по результату.", "result")
	o.Metrics.Counter(metricTransit, "Подтверждённые переходы состояния устройств.", "kind")
	o.Metrics.Counter(metricAlerts, "Оповещения в MAX по результату отправки.", "result")
	o.Metrics.Histogram(metricCycle, "Длительность цикла проверки.", metrics.DurationBuckets)
	o.Metrics.Counter(metricCycleFail, "Циклы проверки, завершившиеся ошибкой.")
	check := o.Checker
	if check == nil {
		check = watch.TCPChecker
	}
	return &Engine{cfg: o.Config, src: o.Source, discovery: o.Discovery, cloud: o.Cloud,
		check: check, st: o.Store, sender: o.Sender, log: o.Logger, reg: o.Metrics}, nil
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
			e.log.Error("цикл проверки завершился ошибкой", "err", err.Error())
		}
		t.Reset(e.cfg.Interval)
	}
}

// Run выполняет один цикл: обновляет реестр камер из автопоиска, собирает список
// к мониторингу (домофоны + включённые камеры), проверяет их и рассылает переходы.
// Занятый цикл — ErrBusy.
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

	devices, err := e.collect(ctx)
	if err != nil {
		return e.finish(ctx, run, err)
	}

	// Состояния облачных камер берём одним снимком на цикл.
	var cloud map[string]domain.CloudState
	if e.cloud != nil && hasCloud(devices) {
		cloud = e.cloud.States(ctx)
	}
	obs := watch.CheckAll(ctx, devices, e.check, cloud, e.cfg.CheckTimeout, e.cfg.Concurrency)
	run.Total = len(obs)

	statuses, err := e.st.Statuses(ctx)
	if err != nil {
		return e.finish(ctx, run, err)
	}
	keep := make([]string, 0, len(obs))
	for _, o := range obs {
		keep = append(keep, o.Device.ID)
	}

	var events []domain.Event
	// Единое «сейчас» цикла: и updated_at состояния, и метка оповещений берутся из
	// него, чтобы записи одного цикла не расходились по времени.
	now := time.Now().UTC()
	for _, o := range obs {
		cur := statuses[o.Device.ID]
		cur.Device = o.Device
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
	// Устройства, которых больше нет в источниках, убираем из состояния. Пустой
	// список НЕ считается «все исчезли»: это почти всегда сбой чтения источника;
	// очистка в этом случае стёрла бы счётчики подтверждения и следующее падение
	// не дало бы оповещения.
	if len(keep) > 0 {
		if err := e.st.DropMissing(ctx, keep); err != nil {
			return e.finish(ctx, run, err)
		}
	}
	run.Events = len(events)
	for _, ev := range events {
		e.reg.Inc(metricTransit, string(ev.Kind))
		sent := e.notify(ctx, ev, settings.Enabled)
		rec := store.AlertRecord{TS: now, DeviceID: ev.Device.ID, DeviceKind: ev.Device.Kind,
			Label: ev.Device.Label, Site: ev.Device.Site, Entrance: ev.Device.Entrance,
			Host: ev.Device.Host, Kind: ev.Kind, Sent: sent}
		if err := e.st.AddAlert(ctx, rec); err != nil {
			e.log.Error("оповещение не записано в журнал", "err", err.Error(), "device", ev.Device.ID)
		}
		if sent {
			run.Sent++
		}
	}
	return e.finish(ctx, run, nil)
}

// collect собирает список устройств к мониторингу: домофоны из панели управления
// плюс включённые записи реестра камер. Автопоиск (если включён) обновляет реестр
// перед этим — только предлагает кандидатов, мониторятся подтверждённые.
func (e *Engine) collect(ctx context.Context) ([]domain.Device, error) {
	if e.discovery != nil {
		found, failed := e.discovery.Discover(ctx)
		if len(failed) > 0 {
			e.log.Warn("часть источников камер не ответила", "sources", strings.Join(failed, ","))
		}
		if len(found) > 0 {
			if err := e.st.UpsertDiscovered(ctx, found, time.Now().UTC()); err != nil {
				e.log.Error("реестр камер не обновлён", "err", err.Error())
			}
		}
	}
	devices, err := e.src.List(ctx)
	if err != nil {
		return nil, err
	}
	cams, err := e.st.EnabledDevices(ctx)
	if err != nil {
		return nil, err
	}
	return append(devices, cams...), nil
}

// hasCloud сообщает, есть ли среди устройств облачные камеры.
func hasCloud(devices []domain.Device) bool {
	for _, d := range devices {
		if d.Kind == domain.KindCloudCamera {
			return true
		}
	}
	return false
}

// notify отправляет сообщение о переходе в MAX; возвращает true, если сообщение
// ушло. Выключенные оповещения или отсутствие клиента — только журнал.
func (e *Engine) notify(ctx context.Context, ev domain.Event, enabled bool) bool {
	text := message(ev)
	if !enabled || e.sender == nil || e.cfg.ChatID == 0 {
		e.log.Info("оповещение (без отправки)", "kind", string(ev.Kind), "device", ev.Device.ID, "text", text)
		return false
	}
	if _, err := e.sender.Send(ctx, e.cfg.ChatID, text); err != nil {
		e.reg.Inc(metricAlerts, "error")
		e.log.Error("оповещение не отправлено в MAX", "kind", string(ev.Kind), "device", ev.Device.ID, "err", err.Error())
		return false
	}
	e.reg.Inc(metricAlerts, "ok")
	e.log.Info("оповещение отправлено в MAX", "kind", string(ev.Kind), "device", ev.Device.ID)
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

// message формирует текст оповещения (без ПДн: только адрес, подъезд и название).
func message(ev domain.Event) string {
	addr := ev.Device.Address()
	what := kindNoun(ev.Device.Kind)
	switch ev.Kind {
	case domain.EventDown:
		return fmt.Sprintf("🔴 %s недоступен: %s. Нет связи %s.", what, addr, round(ev.FailedFor))
	case domain.EventUp:
		return fmt.Sprintf("🟢 %s на связи: %s. Был недоступен %s.", what, addr, round(ev.DownFor))
	}
	return fmt.Sprintf("%s %s: %s", what, addr, ev.Kind)
}

// kindNoun — существительное устройства для сообщения.
func kindNoun(k domain.Kind) string {
	switch k {
	case domain.KindDomophone:
		return "Домофон"
	case domain.KindCloudCamera:
		return "Облачная камера"
	default:
		return "Камера"
	}
}

// round округляет длительность до секунд/минут/часов для сообщения.
func round(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%.0f сек", d.Seconds())
	}
	if d < time.Hour {
		return fmt.Sprintf("%d мин", int(d.Minutes()))
	}
	h := int(d.Hours())
	m := int(d.Minutes()) - h*60
	if m == 0 {
		return fmt.Sprintf("%d ч", h)
	}
	return fmt.Sprintf("%d ч %d мин", h, m)
}
