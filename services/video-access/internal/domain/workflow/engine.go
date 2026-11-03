// Package service — рабочий цикл: опрос воронки, проверка документов,
// решение PASS/REVIEW и действия (IPEYE, письмо, стадия) через конечный автомат.
//
// Состояние каждой заявки и журнал действий — в SQLite (store). Каждый шаг
// фиксируется до и после действия, поэтому после перезапуска обработка
// продолжается с места остановки, а неповторяемые действия (письмо,
// комментарий) не выполняются дважды.
//
// Персональные данные: в лог — только ID сделок, статусы, коды причин и
// маскированные значения; в базу — ничего из ПДн. Файлы документов держатся
// только в памяти и затираются после распознавания.
package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/actions"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/ipeye"
	"bitrix-auto/services/video-access/internal/domain/messages"
	"bitrix-auto/services/video-access/internal/domain/requests"
)

// Portal — чтение Битрикс24 (реализация — bitrix.Client).
type Portal interface {
	ListDeals(ctx context.Context, q bitrix.DealQuery, visit func(bitrix.Deal) bool) error
	GetContact(ctx context.Context, id int64) (bitrix.Contact, error)
	DownloadFile(ctx context.Context, ref bitrix.FileRef, maxBytes int64) (bitrix.File, error)
}

// HealthChecker — проверка сервиса распознавания (реализация — documentsgw.Client).
type HealthChecker interface {
	Health(ctx context.Context) ([]string, error)
}

// IPEYEReader — чтение ЛК IPEYE (реализация — ipeye.Client): псевдопользователи,
// камеры с правами и группы. Читается и в теневом режиме.
type IPEYEReader interface {
	Snapshot(ctx context.Context) (*ipeye.Snapshot, error)
}

// Fields — коды полей сделки.
type Fields struct {
	Passport, EGRN string
	City           string
	Streets        []string
	Districts      []string // списки «Микрорайон»
	DistrictCities []string // города, где микрорайон важнее улицы
	House, Flat    string
	Account        string
	Login          string // «Логин заявителя»: если заполнено — логин IPEYE из него
}

// Form — тип заявки (CRM-форма): признак по названию сделки, название услуги
// для писем и стадия после выдачи доступа. Проверка, дом, логин и выдача — общие.
type Form struct {
	ID          string
	Title       requests.TitleMatcher
	ServiceName string
	PassStage   string
	// ArchiveNotice — абзац письма жильцу о документах (пустой — без него).
	ArchiveNotice string
	// RequireAccount — отсутствие лицевого счёта у формы считается причиной.
	RequireAccount bool
}

// Options — настройки цикла.
type Options struct {
	Mode         string // shadow | live
	CategoryID   int64
	SourceStages []string
	// Forms — обрабатываемые формы (первая подходящая); сделки других форм не трогаются.
	Forms       []Form
	ReviewStage string // заявку смотрит сотрудник
	// DocumentsStage — жильцу ушло письмо о документах («Ожидает недостающие документы»).
	DocumentsStage string
	// ResidentReasons — коды причин, которые исправляет жилец: если все причины
	// REVIEW из них — письмо жильцу, иначе — сотруднику.
	ResidentReasons []string
	// ResidentEmailInterval — то же письмо жильцу (тот же набор причин) — не чаще.
	ResidentEmailInterval time.Duration
	// UnsupportedEmailDomains — домены email, куда письма не доходят (Gmail): заявка
	// только передаётся сотруднику, в IPEYE и письмом жильцу ничего не делается.
	UnsupportedEmailDomains []string
	Fields                  Fields
	MaxFileBytes            int64
	Check                   docs.CheckConfig
	// FallbackAll — перечитывать запасным OCR все файлы, а не до первого
	// достаточного результата (documents.egrn_fallback_mode: all).
	FallbackAll   bool
	MaxAttempts   int
	RetryBase     time.Duration
	RetryMax      time.Duration
	ActionTimeout time.Duration
	// Limit — сколько заявок обработать за цикл (0 — все).
	Limit int
	// OnlyDeals — обрабатывать только эти сделки (run --deal); пусто — все.
	OnlyDeals map[int64]bool
	// LiveDeals — при Mode=live изменения выполняются только для этих сделок
	// (шаг 8: тестовые объекты из test_objects); остальные — в теневом режиме.
	LiveDeals map[int64]bool
	// LiveAll — при Mode=live и пустом LiveDeals выполнять изменения для всех сделок.
	LiveAll bool
	// UserCheckInterval — как часто проверять, появился ли псевдопользователь IPEYE
	// (или исправлены ли его права).
	UserCheckInterval time.Duration
	// RemindAfter — первое напоминание ответственному после начала ожидания;
	// RemindEvery — следующие.
	RemindAfter time.Duration
	RemindEvery time.Duration
	// TodoDeadline — срок дела сотруднику «проверить заявку».
	TodoDeadline time.Duration
}

// Store — состояние заявок и журнал действий (реализация — internal/store).
type Store interface {
	Get(ctx context.Context, dealID int64) (requests.State, bool, error)
	Create(ctx context.Context, dealID int64, mode, form string) (requests.State, error)
	Reset(ctx context.Context, dealID int64, mode, form string) (requests.State, error)
	NewAttempt(ctx context.Context, dealID int64) (requests.State, error)
	Save(ctx context.Context, r *requests.State) error
	Unfinished(ctx context.Context, mode string) ([]requests.State, error)
	GetAction(ctx context.Context, dealID int64, step requests.Status) (requests.Action, bool, error)
	Actions(ctx context.Context, dealID int64) ([]requests.Action, error)
	StartAction(ctx context.Context, dealID int64, step requests.Status, mode string) error
	FinishAction(ctx context.Context, dealID int64, step requests.Status, result string) error
	DeleteAction(ctx context.Context, dealID int64, step requests.Status) error
}

// Deps — внешние зависимости.
type Deps struct {
	Portal Portal
	Lookup requests.Lookup // поля сделки (варианты списков) и стадии
	Proc   *docs.Processor
	OCR    HealthChecker
	Store  Store
	Houses func() (*houses.Directory, error) // читается заново каждый цикл
	IPEYE  IPEYEReader
	// Provisioner и CRM — изменения живых сделок (LiveDeals), ShadowProvisioner и
	// ShadowCRM — остальных (только лог). В теневом режиме достаточно Provisioner и CRM.
	Provisioner       actions.Provisioner
	CRM               actions.CRMWriter
	ShadowProvisioner actions.Provisioner
	ShadowCRM         actions.CRMWriter
	Templates         *messages.Templates
	Log               *slog.Logger
	Now               func() time.Time
	NewPassword       func() (string, error)
}

// Engine — рабочий цикл. Заявки обрабатываются последовательно.
type Engine struct {
	opts Options
	d    Deps
	log  *slog.Logger

	mu     sync.Mutex
	health Health

	// Снимок IPEYE — один на цикл (читается при первой заявке, которой он нужен).
	snap       *ipeye.Snapshot
	snapErr    error
	snapLoaded bool

	// flats — квартира жильца по сделке (для логина): только в памяти, в базе ПДн нет.
	flats map[int64]string
	// resident — коды причин группы «жилец исправляет».
	resident map[string]bool
}

// Health — последнее известное состояние внешних систем (для /healthz и /metrics).
type Health struct {
	LastPollAt    time.Time
	LastPollOKAt  time.Time
	LastPollError string
	OCRError      string // последняя ошибка проверки OCR; "" — доступен
	// IPEYEError — ошибка последнего чтения ЛК IPEYE; IPEYEOKAt — последнее удачное.
	IPEYEError string
	IPEYEOKAt  time.Time
	Polls      int
	PollErrors int
	Processed  map[requests.Status]int // итоговый статус заявок, обработанных с запуска
}

// New создаёт цикл.
func New(opts Options, d Deps) (*Engine, error) {
	if opts.Mode != config.ModeShadow && opts.Mode != config.ModeLive {
		return nil, fmt.Errorf("неизвестный режим %q", opts.Mode)
	}
	if opts.Mode == config.ModeLive && !opts.LiveAll && len(opts.LiveDeals) == 0 {
		return nil, errors.New("живой режим — только для тестовых сделок (LiveDeals пуст)")
	}
	if opts.Mode == config.ModeLive && (d.ShadowCRM == nil || d.ShadowProvisioner == nil) {
		return nil, errors.New("живой режим: для нетестовых сделок нужны теневые ShadowCRM и ShadowProvisioner")
	}
	if opts.Mode == config.ModeShadow {
		// Всё теневое: живых сделок нет.
		d.ShadowCRM, d.ShadowProvisioner = d.CRM, d.Provisioner
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if opts.MaxAttempts < 1 {
		opts.MaxAttempts = 1
	}
	if opts.ActionTimeout <= 0 {
		opts.ActionTimeout = 2 * time.Minute
	}
	if opts.UserCheckInterval <= 0 {
		opts.UserCheckInterval = 2 * time.Minute
	}
	if opts.RemindAfter <= 0 {
		opts.RemindAfter = 24 * time.Hour
	}
	if opts.RemindEvery <= 0 {
		opts.RemindEvery = 24 * time.Hour
	}
	if opts.TodoDeadline <= 0 {
		opts.TodoDeadline = 24 * time.Hour
	}
	if len(opts.Forms) == 0 {
		return nil, errors.New("не задано ни одной формы заявки")
	}
	if opts.DocumentsStage == "" {
		opts.DocumentsStage = opts.ReviewStage
	}
	resident := map[string]bool{}
	for _, c := range opts.ResidentReasons {
		resident[c] = true
	}
	return &Engine{opts: opts, d: d, log: d.Log.With("mode", opts.Mode),
		health: Health{Processed: map[requests.Status]int{}}, flats: map[int64]string{}, resident: resident}, nil
}

// modes — режимы заявок, которые ведёт цикл.
func (e *Engine) modes() []string {
	if e.opts.Mode == config.ModeLive {
		return []string{config.ModeLive, config.ModeShadow}
	}
	return []string{config.ModeShadow}
}

// formByID — форма заявки; неизвестная или пустая (заявки до шага 7.5) — первая.
func (e *Engine) formByID(id string) Form {
	for _, f := range e.opts.Forms {
		if f.ID == id {
			return f
		}
	}
	return e.opts.Forms[0]
}

// formFor — форма по названию сделки.
func (e *Engine) formFor(title string) (Form, bool) {
	for _, f := range e.opts.Forms {
		if f.Title.Match(title) {
			return f, true
		}
	}
	return Form{}, false
}

// Health возвращает копию состояния.
func (e *Engine) Health() Health {
	e.mu.Lock()
	defer e.mu.Unlock()
	h := e.health
	h.Processed = make(map[requests.Status]int, len(e.health.Processed))
	for k, v := range e.health.Processed {
		h.Processed[k] = v
	}
	return h
}

// Summary — итог одного цикла.
type Summary struct {
	Candidates  int // заявок форм сервиса на исходной стадии (+ незавершённые действия)
	Processed   int // обработано в этом цикле
	AlreadyDone int // уже обработаны раньше
	Deferred    int // ждут повтора после ошибки (или окончательно упали)
	WaitingOCR  int // не проверялись: OCR недоступен
	WaitingUser int // ждут псевдопользователя IPEYE (проверка ещё не пора)
	// WaitingDocs — жильцу ушло письмо о документах, сделку ещё не вернули.
	WaitingDocs int
	Reopened    int // сделку вернули после письма жильцу — новая попытка
	ByStatus    map[requests.Status]int
}

// Cycle — один проход: найти заявки и обработать те, что пора.
func (e *Engine) Cycle(ctx context.Context) (Summary, error) {
	sum := Summary{ByStatus: map[requests.Status]int{}}
	dir, err := e.d.Houses()
	if err != nil {
		return sum, fmt.Errorf("справочник домов: %w", err)
	}
	ocrOK := e.checkOCR(ctx)
	e.snap, e.snapErr, e.snapLoaded = nil, nil, false

	cands, err := e.candidates(ctx)
	e.recordPoll(err)
	if err != nil {
		return sum, err
	}
	sum.Candidates = len(cands)

	for _, c := range cands {
		if ctx.Err() != nil {
			break
		}
		if e.opts.Limit > 0 && sum.Processed >= e.opts.Limit {
			break
		}
		r, err := e.load(ctx, c)
		if err != nil {
			return sum, err
		}
		if r.Status == requests.StatusDone {
			sum.AlreadyDone++
			continue
		}
		if r.Status == requests.StatusWaitingDocuments {
			if !returned(r, c) {
				sum.WaitingDocs++
				continue
			}
			if r, err = e.reopen(ctx, r, c); err != nil {
				return sum, err
			}
			sum.Reopened++
		}
		if !e.due(r) {
			if r.Status == requests.StatusWaitingUser {
				sum.WaitingUser++
			} else {
				sum.Deferred++ // ждёт повтора или (failed без повтора) человека
			}
			continue
		}
		if needsCheck(r) && !ocrOK {
			sum.WaitingOCR++
			continue
		}
		sum.Processed++
		e.process(ctx, &r, dir)
		sum.ByStatus[r.Status]++
		e.mu.Lock()
		e.health.Processed[r.Status]++
		e.mu.Unlock()
	}
	if sum.WaitingOCR > 0 {
		e.log.Error("OCR-сервис недоступен — проверка документов отложена, заявки остаются в очереди",
			"ожидают", sum.WaitingOCR)
	}
	return sum, ctx.Err()
}

// candidate — сделка для обработки.
type candidate struct {
	id   int64
	form string
	// onSource — сделка найдена на исходной стадии (а не только в базе);
	// moved — когда её стадия менялась последний раз (нулевое — неизвестно).
	onSource bool
	moved    time.Time
}

// candidates — заявки форм сервиса на исходных стадиях (сначала новые) и заявки
// из базы с незавершёнными действиями (сделка могла уйти со стадии).
func (e *Engine) candidates(ctx context.Context) ([]candidate, error) {
	catID := e.opts.CategoryID
	var out []candidate
	seen := map[int64]bool{}
	scanned := 0
	byForm := map[string]int{}
	err := e.d.Portal.ListDeals(ctx, bitrix.DealQuery{
		CategoryID:  &catID,
		StageIDs:    e.opts.SourceStages,
		Select:      []string{"id", "title", "movedTime"},
		NewestFirst: true,
	}, func(d bitrix.Deal) bool {
		scanned++
		if len(e.opts.OnlyDeals) > 0 && !e.opts.OnlyDeals[d.ID] {
			return true
		}
		if f, ok := e.formFor(d.Title); ok && !seen[d.ID] {
			seen[d.ID] = true
			moved, _ := time.Parse(time.RFC3339, d.MovedTime)
			out = append(out, candidate{id: d.ID, form: f.ID, onSource: true, moved: moved})
			byForm[f.ID]++
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	var unfinished []requests.State
	for _, mode := range e.modes() {
		u, err := e.d.Store.Unfinished(ctx, mode)
		if err != nil {
			return nil, err
		}
		unfinished = append(unfinished, u...)
	}
	extra := 0
	for _, r := range unfinished {
		if len(e.opts.OnlyDeals) > 0 && !e.opts.OnlyDeals[r.DealID] {
			continue
		}
		if !seen[r.DealID] && actionPhase(r) {
			seen[r.DealID] = true
			out = append(out, candidate{id: r.DealID, form: r.Form})
			extra++
		}
	}
	e.log.Debug("опрос воронки", "воронка", catID, "стадии", e.opts.SourceStages, "просмотрено", scanned,
		"заявок", len(out)-extra, "по_формам", byForm, "незавершённых_действий", extra)
	return out, nil
}

// load читает заявку из базы или заводит новую. Заявка, обработанная в
// другом режиме (shadow → live), начинается заново.
func (e *Engine) load(ctx context.Context, c candidate) (requests.State, error) {
	r, ok, err := e.d.Store.Get(ctx, c.id)
	switch {
	case err != nil:
		return r, err
	case !ok:
		r, err = e.d.Store.Create(ctx, c.id, e.modeFor(c.id), c.form)
		if err == nil {
			e.log.Info("новая заявка", "deal", c.id, "form", c.form, "status", r.Status, "deal_mode", r.Mode)
		}
		return r, err
	case r.Mode != e.modeFor(c.id):
		e.log.Info("заявка обработана в другом режиме — обработка заново", "deal", c.id, "было", r.Mode, "стало", e.modeFor(c.id))
		return e.d.Store.Reset(ctx, c.id, e.modeFor(c.id), c.form)
	case r.Form == "" && c.form != "":
		// Заявка до шага 7.5: форма не записана.
		r.Form = c.form
		err = e.d.Store.Save(bg(ctx), &r)
	}
	return r, err
}

// returned — сделку, по которой жильцу ушло письмо о документах, вернули на
// исходную стадию: она там, и её стадия менялась после нашего перевода. В теневом
// режиме сервис стадию не меняет — сделка остаётся на исходной, но movedTime
// старше нашего завершения, и повторной обработки нет. reopenGrace — запас на
// расхождение часов сервера и портала: наш собственный перевод стадии (movedTime
// чуть позже DoneAt по часам портала) возвратом не считается.
func returned(r requests.State, c candidate) bool {
	return c.onSource && !c.moved.IsZero() && c.moved.After(r.DoneAt.Add(reopenGrace))
}

const reopenGrace = 5 * time.Minute

// reopen начинает новую попытку: документы проверяются заново (новые файлы).
func (e *Engine) reopen(ctx context.Context, r requests.State, c candidate) (requests.State, error) {
	nr, err := e.d.Store.NewAttempt(bg(ctx), r.DealID)
	if err != nil {
		return r, err
	}
	delete(e.flats, r.DealID)
	e.log.Info("сделку вернули на исходную стадию после письма жильцу — новая попытка", "deal", r.DealID,
		"attempt", nr.Attempt, "moved", c.moved.UTC().Format(time.RFC3339), "previous_reasons", joinCodes(r.Reasons))
	return nr, nil
}

// due — пора ли обрабатывать заявку.
func (e *Engine) due(r requests.State) bool {
	switch {
	case r.Status == requests.StatusDone:
		return false
	case r.Status == requests.StatusWaitingUser:
		return !e.d.Now().Before(r.NextAttemptAt)
	case r.Status != requests.StatusFailed:
		return true
	case r.NextAttemptAt.IsZero():
		return false // повтор только вручную
	}
	return !e.d.Now().Before(r.NextAttemptAt)
}

// effective — шаг, с которого продолжится обработка.
func effective(r requests.State) requests.Status {
	if r.Status == requests.StatusFailed {
		return r.ResumeStatus
	}
	return r.Status
}

func needsCheck(r requests.State) bool {
	s := effective(r)
	return s == requests.StatusNew || s == requests.StatusChecking || s == ""
}

func actionPhase(r requests.State) bool {
	switch effective(r) {
	case requests.StatusPass, requests.StatusReview, requests.StatusProvisioning, requests.StatusRequestingUser, requests.StatusRequestingRights,
		requests.StatusWaitingUser, requests.StatusSettingPassword, requests.StatusEmailing, requests.StatusClosingRequest,
		requests.StatusCommenting, requests.StatusRequestingReview, requests.StatusEmailingResident, requests.StatusMovingStage:
		return true
	}
	return false
}

func (e *Engine) checkOCR(ctx context.Context) bool {
	hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := e.d.OCR.Health(hctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	if err != nil {
		e.health.OCRError = err.Error()
		return false
	}
	e.health.OCRError = ""
	return true
}

func (e *Engine) recordPoll(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.d.Now()
	e.health.Polls++
	e.health.LastPollAt = now
	if err != nil {
		e.health.PollErrors++
		e.health.LastPollError = err.Error()
		return
	}
	e.health.LastPollOKAt, e.health.LastPollError = now, ""
}

// ---------- конечный автомат ----------

// process ведёт заявку по шагам до done, до ожидания, до ошибки или до остановки.
//
//	new → checking → pass → provisioning (поиск псевдопользователя по логину, сверка прав)
//	  ├ есть, права совпадают ───────────────→ setting_password → emailing → closing_request → moving_stage → done
//	  ├ есть, права не совпадают → комментарий → waiting_ipeye_user
//	  └ нет → requesting_user (дело сотруднику) → waiting_ipeye_user
//	waiting_ipeye_user — раз в user_check_interval то же, что provisioning; напоминания ответственному
//	               → review ┬ все причины — «жилец исправляет» → emailing_resident → moving_stage → waiting_documents
//	                        └ иначе → commenting → requesting_review (дело) → moving_stage → done
//	waiting_documents — сделку вернули на исходную стадию → new (попытка +1)
//	любой шаг → failed (повтор с экспоненциальной задержкой) → тот же шаг
//
// В теневом режиме автомат тот же, но изменения только логируются (чтение IPEYE — настоящее).
func (e *Engine) process(ctx context.Context, r *requests.State, dir *houses.Directory) {
	dc := &dealCtx{e: e, id: r.DealID}
	var password string // только в памяти: после перезапуска пароль меняется заново

	for {
		if ctx.Err() != nil && r.Status != requests.StatusDone {
			// Остановка (Ctrl+C): следующий шаг не начинаем.
			e.log.Info("остановка: заявка продолжится при следующем запуске", "deal", r.DealID, "status", r.Status)
			return
		}
		if r.Status == requests.StatusFailed {
			r.Status, r.ResumeStatus = r.ResumeStatus, ""
			if r.Status == "" {
				r.Status = requests.StatusNew
			}
		}
		step := r.Status
		var err error
		switch step {
		case requests.StatusNew, requests.StatusChecking:
			err = e.check(ctx, r, dc, dir)
		case requests.StatusPass:
			err = e.advance(ctx, r, requests.StatusProvisioning)
		case requests.StatusReview:
			err = e.route(ctx, r)
		case requests.StatusEmailingResident:
			err = e.emailResident(ctx, r, dc)
		case requests.StatusRequestingReview:
			err = e.requestReview(ctx, r, dc)
		case requests.StatusProvisioning, requests.StatusWaitingUser:
			err = e.lookupUser(ctx, r, dc, dir)
		case requests.StatusRequestingUser:
			err = e.requestUser(ctx, r, dc, dir, actions.RequestCreate)
		case requests.StatusRequestingRights:
			err = e.requestUser(ctx, r, dc, dir, actions.RequestFixRights)
		case requests.StatusSettingPassword:
			password, err = e.setPassword(ctx, r, dc, dir)
		case requests.StatusEmailing:
			if password == "" {
				// Пароль не хранится: письмо можно отправить только сразу после
				// смены пароля. Письмо ещё не уходило (иначе журнал не дал бы
				// сюда попасть) — сверяем права и меняем пароль заново.
				e.log.Info("пароль не сохраняется между запусками — повтор сверки прав и смены пароля перед письмом", "deal", r.DealID)
				err = e.advance(ctx, r, requests.StatusProvisioning)
				break
			}
			err = e.sendEmail(ctx, r, dc, dir, password)
			password = ""
		case requests.StatusClosingRequest:
			err = e.closeRequest(ctx, r)
		case requests.StatusCommenting:
			err = e.comment(ctx, r)
		case requests.StatusMovingStage:
			err = e.moveStage(ctx, r)
		case requests.StatusDone, requests.StatusWaitingDocuments:
			return
		default:
			err = fmt.Errorf("неизвестный статус %q", step)
		}
		if err == nil {
			continue
		}
		if errors.Is(err, errPause) {
			return // ждём псевдопользователя: состояние сохранено
		}
		if ctx.Err() != nil && !isAmbiguous(err) {
			// Остановка (Ctrl+C): шаг продолжится при следующем запуске.
			e.log.Info("остановка: заявка продолжится при следующем запуске", "deal", r.DealID, "status", r.Status)
			return
		}
		if !e.fail(ctx, r, step, err) {
			return
		}
	}
}

// advance переводит заявку на следующий шаг и сохраняет.
func (e *Engine) advance(ctx context.Context, r *requests.State, next requests.Status) error {
	r.Status, r.Attempts, r.NextAttemptAt, r.LastError = next, 0, time.Time{}, ""
	return e.d.Store.Save(bg(ctx), r)
}

// bg — контекст для записи в базу: запись состояния не прерывается остановкой.
func bg(ctx context.Context) context.Context { return context.WithoutCancel(ctx) }

// fail обрабатывает ошибку шага: повтор с задержкой, окончательная ошибка
// или (для проверки документов после всех попыток) передача сотруднику.
// Возвращает true, если обработку можно продолжить сразу.
func (e *Engine) fail(ctx context.Context, r *requests.State, step requests.Status, err error) bool {
	if step == requests.StatusNew {
		step = requests.StatusChecking
	}
	r.LastError = truncate(err.Error(), 500)
	r.ResumeStatus = step
	r.Status = requests.StatusFailed
	log := e.log.With("deal", r.DealID, "step", step, "err", r.LastError)

	if isAmbiguous(err) {
		r.NextAttemptAt = time.Time{}
		r.Reasons = appendUnique(r.Reasons, ReasonAmbiguousAction)
		log.Error("неизвестно, выполнено ли действие — автоматически не повторяется, нужна ручная проверка")
		e.save(ctx, r)
		return false
	}

	r.Attempts++
	infra := isInfra(err)
	if !infra && r.Attempts >= e.opts.MaxAttempts {
		if step == requests.StatusChecking {
			// Документы так и не удалось обработать — заявку смотрит сотрудник.
			r.Verdict, r.Reasons = string(docs.VerdictReview), []string{ReasonCheckFailed}
			r.CheckedAt = e.d.Now()
			log.Error("документы не обработаны за все попытки — заявка передаётся сотруднику", "attempts", r.Attempts)
			r.ResumeStatus = ""
			return e.advance(ctx, r, requests.StatusReview) == nil
		}
		r.NextAttemptAt = time.Time{}
		r.Reasons = appendUnique(r.Reasons, ReasonActionFailed)
		log.Error("шаг не выполнен за все попытки — нужна ручная проверка", "attempts", r.Attempts)
		e.save(ctx, r)
		return false
	}
	delay := e.backoff(r.Attempts)
	r.NextAttemptAt = e.d.Now().Add(delay)
	log.Warn("ошибка шага — повтор позже", "attempt", r.Attempts, "infra", infra, "delay", delay.String())
	e.save(ctx, r)
	return false
}

func (e *Engine) save(ctx context.Context, r *requests.State) {
	if err := e.d.Store.Save(bg(ctx), r); err != nil {
		e.log.Error("база: не удалось сохранить заявку", "deal", r.DealID, "err", err.Error())
	}
}

func (e *Engine) backoff(attempt int) time.Duration {
	d := e.opts.RetryBase
	for i := 1; i < attempt && d < e.opts.RetryMax; i++ {
		d *= 2
	}
	return min(d, e.opts.RetryMax)
}

// errPause — заявка ждёт (псевдопользователя IPEYE): обработка до NextAttemptAt.
var errPause = errors.New("ожидание")

// isInfra — ошибка инфраструктуры (OCR-сервис недоступен, сеть, лимиты
// портала, сбой IPEYE): повторяется без ограничения числа попыток — заявка не виновата.
func isInfra(err error) bool {
	if errors.Is(err, docs.ErrServiceUnavailable) || ipeye.IsTemporary(err) {
		return true
	}
	var be *bitrix.Error
	return errors.As(err, &be) && (be.Retryable() || be.Kind == bitrix.KindBlocked)
}

// ambiguousError — неповторяемое действие начато, но результат неизвестен.
type ambiguousError struct {
	step requests.Status
	err  error
}

func (a *ambiguousError) Error() string {
	if a.err == nil {
		return fmt.Sprintf("действие %s было начато в прошлый раз и не подтверждено", a.step)
	}
	return fmt.Sprintf("действие %s: результат неизвестен: %v", a.step, a.err)
}

func (a *ambiguousError) Unwrap() error { return a.err }

func isAmbiguous(err error) bool {
	var a *ambiguousError
	return errors.As(err, &a)
}

// Политики повтора действий.
type policy int

const (
	// policyRedo — выполнять всегда (смена пароля: идемпотентна, а пароль
	// для письма нужен свежий).
	policyRedo policy = iota
	// policyIdempotent — пропустить, если уже выполнено; повторять, если
	// результат неизвестен (смена стадии).
	policyIdempotent
	// policyOnce — пропустить, если выполнено; если начато и не подтверждено —
	// не повторять (письмо, комментарий: повтор создаст дубль).
	policyOnce
)

// runAction выполняет действие с записью в журнал до и после вызова.
func (e *Engine) runAction(ctx context.Context, r *requests.State, step requests.Status, p policy,
	fn func(ctx context.Context) (string, error)) (string, error) {
	st := e.d.Store
	a, ok, err := st.GetAction(ctx, r.DealID, step)
	if err != nil {
		return "", err
	}
	switch {
	case ok && a.State == requests.ActionDone && p != policyRedo:
		e.log.Info("действие уже выполнено — пропуск", "deal", r.DealID, "step", step)
		return a.Result, nil
	case ok && a.State == requests.ActionStarted && p == policyOnce:
		return "", &ambiguousError{step: step}
	}
	// Действие доводится до конца даже при остановке сервиса: прерванный
	// вызов оставил бы результат неизвестным.
	actx, cancel := context.WithTimeout(bg(ctx), e.opts.ActionTimeout)
	defer cancel()
	actx = actions.WithDeal(actions.WithOperation(actx, string(step), r.Attempt), r.DealID)
	if err := st.StartAction(actx, r.DealID, step, e.modeFor(r.DealID)); err != nil {
		return "", err
	}
	res, err := fn(actx)
	if err != nil {
		// Исход записи неизвестен (сеть, 5xx после отправки) — «начато» остаётся
		// в журнале, шаг не повторяется ни при какой политике.
		if (p == policyOnce && !errors.Is(err, actions.ErrNotApplied)) || errors.Is(err, bitrix.ErrOutcomeUnknown) {
			return "", &ambiguousError{step: step, err: err}
		}
		if derr := st.DeleteAction(actx, r.DealID, step); derr != nil {
			e.log.Error("база: не удалось убрать запись журнала", "deal", r.DealID, "step", step, "err", derr.Error())
		}
		return "", err
	}
	return res, st.FinishAction(actx, r.DealID, step, res)
}

func appendUnique(ss []string, s string) []string {
	for _, x := range ss {
		if x == s {
			return ss
		}
	}
	return append(ss, s)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func joinCodes(codes []string) string {
	if len(codes) == 0 {
		return "—"
	}
	return strings.Join(codes, ",")
}
