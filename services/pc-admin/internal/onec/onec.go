// Package onec — контроль версий платформы 1С:Предприятие (шаг 10.16a): эталонная версия с SMB-обменки (только
// чтение) и статусы машин относительно неё, вычисляемые из сохранённых списков ПО. Ни на обменке, ни на машинах
// пакет ничего не меняет.
package onec

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/smbshare"
	"bitrix-auto/services/pc-admin/internal/store"
)

// ErrNotConfigured — настройки обменки не заданы: проверять нечего.
var ErrNotConfigured = errors.New("контроль версий 1С не настроен")

// Метрики. Имён машин и путей в метках нет: только итог проверки.
const (
	metricChecks = "pc_admin_onec_checks_total"
	metricPaused = "pc_admin_onec_auto_check_paused"
)

const (
	// DefaultTickEvery — как часто цикл автопроверки смотрит, не пора ли проверять.
	DefaultTickEvery = 30 * time.Second
	// maxBackoffFactor и maxBackoff — предел паузы после отказов «обменка недоступна»: интервал ×2, ×4 … до восьми
	// интервалов, но не больше суток (и не меньше самого интервала).
	maxBackoffFactor = 8
	maxBackoff       = 24 * time.Hour
	// maxStartJitter — предел сдвига первой автопроверки после запуска.
	maxStartJitter = 2 * time.Minute
	// fingerprintLen — длина (в знаках) подписи настроек учётной записи в базе.
	fingerprintLen = 16
)

// Store — что сервису нужно из базы (реализация — store.Store).
type Store interface {
	GetOneCReference(ctx context.Context) (domain.OneCReference, bool, error)
	SaveOneCCheck(ctx context.Context, res domain.OneCCheckResult, at time.Time, authFP string, changeAudit domain.AuditRecord) (store.OneCSaved, error)
	AppendAudit(ctx context.Context, a domain.AuditRecord, now time.Time) error
	OneCSalt(ctx context.Context) ([]byte, error)
	ListMachines(ctx context.Context, f store.MachineFilter) ([]domain.Machine, error)
	ListSoftwareStates(ctx context.Context) (map[string]domain.SoftwareState, error)
	ListOneCSoftware(ctx context.Context) (map[string][]domain.SoftwareItem, error)
	ListMachineOSNames(ctx context.Context) (map[string]string, error)
}

// Clock — часы цикла автопроверки (в тестах подменяются).
type Clock interface {
	Now() time.Time
	// After возвращает канал, в который придёт время через d.
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Options — зависимости сервиса.
type Options struct {
	Config config.OneC
	// Dial открывает читателя обменки; nil — smbshare.Dial.
	Dial    smbshare.Dialer
	Store   Store
	Clock   Clock
	Metrics *metrics.Registry
	Logger  *slog.Logger
	// TickEvery — период цикла автопроверки; 0 — DefaultTickEvery.
	TickEvery time.Duration
	// StartJitter — сдвиг первой автопроверки после запуска; nil — случайный до maxStartJitter (и не больше десятой
	// доли интервала).
	StartJitter func(max time.Duration) time.Duration
}

// Service — контроль версий 1С. Безопасен для горутин.
type Service struct {
	o Options

	// checkMu — одна проверка обменки за раз (ручная и автоматическая не идут одновременно).
	checkMu sync.Mutex

	mu          sync.Mutex
	paused      string // код причины остановки автопроверок; пусто — не остановлены
	lastAttempt time.Time
	failures    int // сколько проверок подряд не дошли до обменки
}

// New создаёт сервис. Конфигурация может быть пустой (функция выключена).
func New(o Options) (*Service, error) {
	if o.Store == nil || o.Metrics == nil || o.Logger == nil {
		return nil, errors.New("onec: не заданы зависимости")
	}
	if o.Dial == nil {
		o.Dial = smbshare.Dial
	}
	if o.Clock == nil {
		o.Clock = realClock{}
	}
	if o.TickEvery <= 0 {
		o.TickEvery = DefaultTickEvery
	}
	if o.StartJitter == nil {
		o.StartJitter = randomJitter
	}
	o.Metrics.Counter(metricChecks, "Проверки обменки 1С по итогам.", "result")
	o.Metrics.Gauge(metricPaused, "Автопроверки обменки 1С остановлены из-за отказа учётной записи (1 — остановлены).")
	return &Service{o: o}, nil
}

// Configured — настройки обменки заданы.
func (s *Service) Configured() bool { return s.o.Config.Configured() }

// Interval — период автопроверки; 0 — выключена.
func (s *Service) Interval() time.Duration { return s.o.Config.CheckInterval }

// PausedReason — почему автопроверки остановлены; пусто — не остановлены.
func (s *Service) PausedReason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused
}

// Fingerprint — усечённая подпись настроек учётной записи (HMAC-SHA256 с солью из базы). Хранится только после
// отказа входа: по ней видно, что настройки сменились. Сам пароль в базу не попадает и по подписи не восстановим.
func (s *Service) Fingerprint(ctx context.Context) (string, error) {
	salt, err := s.o.Store.OneCSalt(ctx)
	if err != nil {
		return "", err
	}
	c := s.o.Config
	mac := hmac.New(sha256.New, salt)
	for _, part := range []string{c.ShareHost, c.ShareName, c.SharePath, c.User.Reveal(), c.Domain, c.Password.Reveal()} {
		mac.Write([]byte(part))
		mac.Write([]byte{0})
	}
	return hex.EncodeToString(mac.Sum(nil))[:fingerprintLen], nil
}

// Row — машина со статусом 1С.
type Row struct {
	Machine     domain.Machine
	Installed   []domain.OneCInstall
	Class       domain.OneCClass
	CollectedAt *time.Time
	// OSName — название ОС из последнего снимка состояния ("" — снимка нет).
	OSName string
}

// Overview — эталон и сводка.
type Overview struct {
	Configured   bool
	Interval     time.Duration
	PausedReason string
	Reference    *domain.OneCReference
	Summary      domain.OneCSummary
}

// collect строит статусы всех машин из баз: сохранённых списков ПО и эталона. По SMB и SSH не ходит.
func (s *Service) collect(ctx context.Context) (*domain.OneCReference, []Row, error) {
	var (
		ref    *domain.OneCReference
		refVer *domain.OneCVersion
	)
	if s.Configured() {
		r, ok, err := s.o.Store.GetOneCReference(ctx)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			ref = &r
			if v, vok := r.ParsedVersion(); vok {
				refVer = &v
			}
		}
	}
	machines, err := s.o.Store.ListMachines(ctx, store.MachineFilter{Limit: -1})
	if err != nil {
		return nil, nil, err
	}
	states, err := s.o.Store.ListSoftwareStates(ctx)
	if err != nil {
		return nil, nil, err
	}
	items, err := s.o.Store.ListOneCSoftware(ctx)
	if err != nil {
		return nil, nil, err
	}
	osNames, err := s.o.Store.ListMachineOSNames(ctx)
	if err != nil {
		return nil, nil, err
	}
	rows := make([]Row, 0, len(machines))
	for _, m := range machines {
		st := states[m.ID]
		installed := domain.OneCInstalls(items[m.ID])
		rows = append(rows, Row{
			Machine: m, Installed: installed, CollectedAt: st.CollectedAt, OSName: osNames[m.ID],
			Class: domain.ClassifyOneC(refVer, installed, st.CollectedAt, st.ErrorCode),
		})
	}
	return ref, rows, nil
}

// Overview возвращает эталон и сводку по машинам.
func (s *Service) Overview(ctx context.Context) (Overview, error) {
	ref, rows, err := s.collect(ctx)
	if err != nil {
		return Overview{}, err
	}
	out := Overview{Configured: s.Configured(), Interval: s.Interval(), PausedReason: s.PausedReason(), Reference: ref}
	for _, r := range rows {
		out.Summary.Add(r.Class.Status)
	}
	return out, nil
}

// Query — условия списка машин.
type Query struct {
	// Status — только этот статус (пусто — любой).
	Status string
	Group  *string
	// Text — подстрока имени или IP без учёта регистра (уже в нижнем регистре; пусто — без фильтра).
	Text string
	// IncludeNone — вернуть и машины без 1С; при заданном Status=none возвращаются в любом случае.
	IncludeNone bool
	Offset      int
	Limit       int
}

// Machines возвращает страницу машин: сначала outdated, остальные по имени. nextOffset == 0 — страница последняя.
func (s *Service) Machines(ctx context.Context, q Query) (page []Row, nextOffset int, err error) {
	_, rows, err := s.collect(ctx)
	if err != nil {
		return nil, 0, err
	}
	matched := rows[:0:0]
	for _, r := range rows {
		switch {
		case q.Status != "" && string(r.Class.Status) != q.Status:
			continue
		case q.Status == "" && !q.IncludeNone && r.Class.Status == domain.OneCNone:
			continue
		case q.Group != nil && (r.Machine.Group == nil || *r.Machine.Group != *q.Group):
			continue
		case q.Text != "" && !strings.Contains(strings.ToLower(r.Machine.Name), q.Text) && !strings.Contains(r.Machine.IP, q.Text):
			continue
		}
		matched = append(matched, r)
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if q.Status == string(domain.OneCNone) {
			// Кандидаты на установку с нуля: сначала машины онлайн.
			ai, aj := matched[i].Machine.Online != nil && *matched[i].Machine.Online, matched[j].Machine.Online != nil && *matched[j].Machine.Online
			if ai != aj {
				return ai
			}
		}
		oi, oj := matched[i].Class.Status == domain.OneCOutdated, matched[j].Class.Status == domain.OneCOutdated
		if oi != oj {
			return oi
		}
		ni, nj := strings.ToLower(matched[i].Machine.Name), strings.ToLower(matched[j].Machine.Name)
		if ni != nj {
			return ni < nj
		}
		return matched[i].Machine.ID < matched[j].Machine.ID
	})
	if q.Offset >= len(matched) {
		return nil, 0, nil
	}
	end := min(q.Offset+q.Limit, len(matched))
	if end < len(matched) {
		nextOffset = end
	}
	return matched[q.Offset:end], nextOffset, nil
}
