package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/libs/go/accesslog"
	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Store — база сервиса (реализация — store.Store).
type Store interface {
	Ping(ctx context.Context) error
	// Бинарные бэкапы роутеров (шаг 10.22).
	ListBackups(ctx context.Context, id string) ([]domain.RouterBackup, error)
	GetBackup(ctx context.Context, routerID string, backupID int64) (domain.RouterBackup, error)
	DeleteBackup(ctx context.Context, routerID string, backupID int64, now time.Time, a domain.AuditRecord) error
	Begin(ctx context.Context, caller, key, hash string, ttl time.Duration) (store.Begin, error)
	Finish(ctx context.Context, caller, key string, r store.Response, ttl time.Duration) error
	Release(ctx context.Context, caller, key string) error

	CreateMachine(ctx context.Context, m domain.Machine, a domain.AuditRecord) error
	GetMachine(ctx context.Context, id string) (domain.Machine, error)
	ListMachines(ctx context.Context, f store.MachineFilter) ([]domain.Machine, error)
	UpdateMachine(ctx context.Context, id string, p domain.MachinePatch, now time.Time, a domain.AuditRecord) (domain.Machine, error)
	DeleteMachine(ctx context.Context, id string, now time.Time, a domain.AuditRecord) error
	ImportMachines(ctx context.Context, ms []domain.Machine, dryRun bool, now time.Time, a domain.AuditRecord) (int, int, error)
	AppendAudit(ctx context.Context, a domain.AuditRecord, now time.Time) error
	ListAudit(ctx context.Context, f store.AuditFilter) ([]store.AuditEntry, error)
	GetStatus(ctx context.Context, machineID string) (domain.MachineStatus, bool, error)
	ClearHostKey(ctx context.Context, machineID string, now time.Time, a domain.AuditRecord) error
	// Инвентаризация ПО (этап г): чтение сохранённых списков.
	GetSoftwareState(ctx context.Context, machineID string) (domain.SoftwareState, error)
	ListSoftware(ctx context.Context, machineID string) ([]domain.SoftwareItem, error)
	SoftwareVersions(ctx context.Context) ([]domain.SoftwareVersionRow, map[string]int, error)
	SoftwareMachines(ctx context.Context, name string, version *string) ([]domain.SoftwareMachine, error)
	// Базы 1С (шаг 10.17a): снимки машин, сводка найденных и каталог баз.
	GetOneCBasesState(ctx context.Context, machineID string) (domain.OneCBasesState, error)
	ListMachineOneCBases(ctx context.Context, machineID string) ([]domain.OneCBase, error)
	ListAllOneCBases(ctx context.Context) ([]domain.FoundRow, error)
	FoundBaseMachines(ctx context.Context, key string) ([]domain.FoundMachine, error)
	OneCBasesCollectionSummary(ctx context.Context) (store.OneCBasesCollection, error)
	OneCBaseMachineCounts(ctx context.Context) (map[string]int, error)
	ListOneCBaseCatalog(ctx context.Context) ([]domain.OneCBaseCatalogItem, error)
	CreateOneCBaseCatalog(ctx context.Context, c domain.OneCBaseCatalogItem, a domain.AuditRecord) error
	// Назначение баз машинам (шаг 10.17b).
	SetMachineAssignments(ctx context.Context, machineID string, baseIDs []string, actor string, now time.Time,
		audit func(added, removed int) domain.AuditRecord) (added, removed int, err error)
	BulkAssign(ctx context.Context, machineIDs, add, remove []string, actor string, now time.Time,
		audit func(machineID string, added, removed int) domain.AuditRecord) (store.BulkAssignment, error)
	UpdateOneCBaseCatalog(ctx context.Context, id string, p domain.OneCBasePatch, now time.Time, a domain.AuditRecord) (domain.OneCBaseCatalogItem, error)
	DeleteOneCBaseCatalog(ctx context.Context, id string, now time.Time, a domain.AuditRecord) error
	// Порты и брандмауэр (этап б, часть 1): чтение сохранённых снимков.
	GetPortsState(ctx context.Context, machineID string) (domain.PortsState, error)
	ListPorts(ctx context.Context, machineID string) ([]domain.PortEntry, error)
	PortMachines(ctx context.Context, port int, proto string) ([]domain.PortMachine, error)
	GetFirewallState(ctx context.Context, machineID string) (domain.FirewallState, error)
	ListFirewall(ctx context.Context, machineID string) ([]domain.FirewallProfile, []domain.FirewallRule, error)
	// Автоопрос (шаг 10.15): рабочий выключатель и число машин в паузе.
	PollRuntimeEnabled(ctx context.Context) (bool, error)
	SetPollRuntime(ctx context.Context, enabled bool, now time.Time, a domain.AuditRecord) (bool, error)
	CountPausedMachines(ctx context.Context) (int, error)
	// CountLegacyPasswords — сколько машин хранят пароль открытым текстом (для /readyz).
	CountLegacyPasswords(ctx context.Context) (int, error)
	// SecretsEnabled — задан ключ шифрования паролей.
	SecretsEnabled() bool
	// Роутеры MikroTik (шаг 10.18a): реестр и учётные данные.
	CreateRouter(ctx context.Context, r domain.Router, pw domain.Secret, a domain.AuditRecord) error
	GetRouter(ctx context.Context, id string) (domain.Router, error)
	ListRouters(ctx context.Context, f store.RouterFilter) ([]domain.Router, error)
	UpdateRouter(ctx context.Context, id string, p domain.RouterPatch, now time.Time, a domain.AuditRecord) (domain.Router, error)
	DeleteRouter(ctx context.Context, id string, now time.Time, a domain.AuditRecord) error
	SetRouterCredentials(ctx context.Context, id string, username *string, pw *domain.Secret, now time.Time, a domain.AuditRecord) (domain.Router, error)
	AcceptRouterHostKey(ctx context.Context, id, fingerprint string, now time.Time, a domain.AuditRecord) (domain.Router, error)
	ImportRouters(ctx context.Context, rows []domain.RouterImportRow, defaultUser string, dryRun, update bool, now time.Time,
		newID func() string, audit func(domain.RouterImportOutcome) domain.AuditRecord) (domain.RouterImportOutcome, error)
	// Устройства за роутерами (шаг 10.18b): чтение последних снимков.
	GetCollectRun(ctx context.Context, id string) (domain.CollectRun, error)
	ListRouterClients(ctx context.Context, f store.ClientFilter) ([]store.ClientHit, error)
	ListRouterNeighbors(ctx context.Context, id string) ([]domain.RouterNeighbor, error)
	// Данные роутера как в Winbox (шаг 10.19a).
	ListRouterSections(ctx context.Context, id string) ([]domain.RouterSection, error)
	GetRouterSection(ctx context.Context, id, section string) (domain.RouterSection, error)
	ListConfigSnapshots(ctx context.Context, id string) ([]domain.ConfigSnapshot, error)
	GetConfigSnapshot(ctx context.Context, id string, sid int64) (domain.ConfigSnapshot, error)
	// Автоопрос роутеров, события и выгрузки (шаг 10.18c).
	CountRouterClients(ctx context.Context, f store.ClientFilter) (int, error)
	SetRoutersPoll(ctx context.Context, ids []string, enabled bool, now time.Time, a domain.AuditRecord) (store.PollToggleResult, error)
	ListEvents(ctx context.Context, f store.EventFilter) ([]domain.RouterEvent, error)
	CountEvents(ctx context.Context, f store.EventFilter) (int, error)
	AckEvents(ctx context.Context, ids []int64, by string, now time.Time) (acked, skipped int, err error)
	AckEvent(ctx context.Context, id int64, by string, now time.Time) (domain.RouterEvent, error)
	Summary(ctx context.Context) (store.RoutersSummary, error)
}

// Remote — действия на машинах по SSH (реализация — remote.Service).
type Remote interface {
	Refresh(ctx context.Context, who remote.Who, m domain.Machine) (domain.MachineStatus, error)
	RefreshAll(who remote.Who) (int, error)
	// RefreshSoftware и RefreshAllSoftware опрашивают установленное ПО (команда чтения, этап г).
	RefreshSoftware(ctx context.Context, who remote.Who, m domain.Machine) (domain.SoftwareState, error)
	RefreshAllSoftware(who remote.Who) (int, error)
	// Базы 1С (шаг 10.17a): сбор списков с машин (чтение).
	CollectOneCBases(ctx context.Context, who remote.Who, m domain.Machine) (domain.OneCBasesState, error)
	VerifyOneCBases(ctx context.Context, who remote.Who, m domain.Machine) (remote.VerifyResult, error)
	CollectAllOneCBases(who remote.Who) (int, error)
	OneCBasesRunning() bool
	InstallKey(ctx context.Context, who remote.Who, m domain.Machine) (domain.Machine, error)
	// Порты и брандмауэр (этап б, часть 1): опросы (чтение) и команды записи.
	RefreshPorts(ctx context.Context, who remote.Who, m domain.Machine) (domain.PortsState, error)
	RefreshAllPorts(who remote.Who) (int, error)
	RefreshFirewall(ctx context.Context, who remote.Who, m domain.Machine) (domain.FirewallState, error)
	ClosePort(ctx context.Context, who remote.Who, m domain.Machine, req domain.PortCloseRequest) (domain.PortCloseOutcome, error)
	StartService(ctx context.Context, who remote.Who, m domain.Machine, name string) (string, error)
	// AutoInstall в фоне кладёт служебный ключ на только что добавленные машины (если включено настройкой).
	AutoInstall(who remote.Who, machines []domain.Machine)
}

// Info — настройки сервиса, которые показывает /v1/info и /v1/ssh/public-key (без секретов).
type Info struct {
	WriteMode  string
	DeployRole string
	SSHUser    string
	// PublicKey — публичный ключ сервиса («ssh-ed25519 … pc-admin»); пусто — ключ не настроен.
	PublicKey string
	// KeyFingerprint — отпечаток публичного ключа («SHA256:…»).
	KeyFingerprint string
	// AutoInstallKey — служебный ключ кладётся на машины автоматически при добавлении.
	AutoInstallKey bool
	// Polling — настройки автоопроса (шаг 10.15).
	Polling PollingConfig
}

// PollingConfig — настройки автоопроса из окружения (для /v1/info и /v1/poll).
type PollingConfig struct {
	Enabled          bool
	StatusInterval   time.Duration
	PortsInterval    time.Duration
	SoftwareInterval time.Duration
	FirewallInterval time.Duration
	Concurrency      int
	BackoffMax       time.Duration
}

// Options — зависимости и настройки HTTP API.
type Options struct {
	Store  Store
	Remote Remote
	// OneC — контроль версий 1С (шаг 10.16a); nil — функция выключена.
	OneC OneC
	// OneCUpdate — обновление платформы 1С на машинах (шаг 10.16b); nil — функция выключена.
	OneCUpdate OneCUpdater
	// Bases — назначение баз машинам и прописывание общего списка на ПК (шаг 10.17b); nil — функция выключена.
	Bases Bases
	// Routers — проверка связи с роутерами MikroTik (шаг 10.18a); nil — проверки отвечают 501 (реестр работает).
	Routers Routers
	// RouterWrite — запись на роутеры (шаг 10.19b/c); nil — запись отвечает 501.
	RouterWrite RouterWriter
	// RouterMaint — обслуживание роутеров: бэкапы, перезагрузка, обновления (шаг 10.22); nil — отвечает 501.
	RouterMaint RouterMaintainer
	// RouterDefaultUser — логин роутера по умолчанию (PC_ADMIN_ROUTER_DEFAULT_USER); пусто — admin.
	RouterDefaultUser string
	// RouterCheckTimeout — срок одной проверки роутера целиком; 0 — 90 с.
	RouterCheckTimeout time.Duration
	// RouterCollectTimeout — срок одного сбора с роутера целиком; 0 — 150 с.
	RouterCollectTimeout time.Duration
	// RouterRefreshTimeout — срок одного обновления данных роутера целиком (с разделами); 0 — 210 с.
	RouterRefreshTimeout time.Duration
	// RouterConfigKeep — сколько версий конфигурации хранится на роутер (для ответов API); 0 — 20.
	RouterConfigKeep int
	// RouterPoller — планировщик опроса роутеров (шаг 10.18c); nil — состояние «off», команды отвечают 501.
	RouterPoller RouterPoller
	// RouterExportMaxRows — предел строк выгрузки CSV; 0 — 100000.
	RouterExportMaxRows int
	Info                Info
	Auth                *bearer.Authenticator
	// LastTick — когда планировщик автоопроса в последний раз проверял расписание; nil или ok == false — не проверял.
	LastTick       func() (time.Time, bool)
	MaxBodyBytes   int64
	IdempotencyTTL time.Duration
	// WriteTimeout — срок изменения; изменение доводится до конца, даже если
	// вызывающий отключился (иначе исход стал бы неизвестным).
	WriteTimeout time.Duration
	// Now — часы; nil — time.Now.
	Now     func() time.Time
	Metrics *metrics.Registry
	Logger  *slog.Logger
}

// Server — реализация gen.StrictServerInterface.
type Server struct {
	o   Options
	log *slog.Logger
}

// Метрики HTTP API.
const (
	metricRequests = "pc_admin_http_requests_total"
	metricDuration = "pc_admin_http_request_duration_seconds"
	metricReplays  = "pc_admin_idempotent_replays_total"
)

// NewHandler собирает HTTP API: X-Request-ID → журнал запросов (без тел и query) →
// метрики → Bearer (только /v1/*) → лимит тела → маршруты контракта.
func NewHandler(o Options) (http.Handler, error) {
	switch {
	case o.Store == nil || o.Remote == nil || o.Auth == nil || o.Metrics == nil || o.Logger == nil:
		return nil, errors.New("httpapi: не заданы зависимости")
	case o.IdempotencyTTL < domain.MinIdempotencyTTL:
		return nil, errors.New("httpapi: ключи идемпотентности хранятся не меньше 24 ч")
	case o.MaxBodyBytes <= 0:
		return nil, errors.New("httpapi: не задан предел тела запроса")
	}
	if o.WriteTimeout <= 0 {
		o.WriteTimeout = 30 * time.Second
	}
	if o.OneC == nil {
		o.OneC = disabledOneC{}
	}
	if o.OneCUpdate == nil {
		o.OneCUpdate = disabledUpdater{}
	}
	if o.Routers == nil {
		o.Routers = disabledRouters{}
	}
	if o.RouterWrite == nil {
		o.RouterWrite = disabledRouterWriter{}
	}
	if o.RouterMaint == nil {
		o.RouterMaint = disabledRouterMaint{}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	o.Metrics.Counter(metricRequests, "Запросы к сервису по эндпоинтам и статусам.", "operation", "status")
	o.Metrics.Histogram(metricDuration, "Длительность обработки запросов к сервису.", metrics.DurationBuckets, "operation")
	o.Metrics.Counter(metricReplays, "Повторы изменений с тем же ключом идемпотентности (ответ из базы).", "operation")

	s := &Server{o: o, log: o.Logger}
	strict := gen.NewStrictHandlerWithOptions(s, []gen.StrictMiddlewareFunc{s.operationMiddleware},
		gen.StrictHTTPServerOptions{
			RequestErrorHandlerFunc:  s.requestError,
			ResponseErrorHandlerFunc: s.writeError,
		})
	mux := http.NewServeMux()
	gen.HandlerWithOptions(strict, gen.StdHTTPServerOptions{
		BaseRouter:       mux,
		ErrorHandlerFunc: s.paramError,
	})
	var h http.Handler = s.strictOnecBody(mux)
	h = s.limitBody(h)
	h = s.authV1(h)
	h = s.observe(h)
	h = accesslog.Middleware(o.Logger, accesslog.Options{})(h)
	h = reqid.Middleware(h)
	return h, nil
}

type ctxKey int

const keyOperation ctxKey = iota + 1

// opHolder — эндпоинт текущего запроса: его выставляет operationMiddleware, читает observe.
type opHolder struct{ op string }

// observe считает запросы и их длительность по эндпоинтам и статусам.
func (s *Server) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		holder := &opHolder{op: "unknown"}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), keyOperation, holder)))
		s.o.Metrics.Inc(metricRequests, holder.op, strconv.Itoa(rec.status))
		s.o.Metrics.Observe(metricDuration, time.Since(start), holder.op)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusRecorder) WriteHeader(status int) {
	if !w.wroteHeader {
		w.status, w.wroteHeader = status, true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	w.wroteHeader = true
	return w.ResponseWriter.Write(b)
}

// Unwrap даёт http.ResponseController доступ к исходному ResponseWriter.
func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// authV1 — Bearer для /v1/*; служебные эндпоинты — без авторизации.
func (s *Server) authV1(next http.Handler) http.Handler {
	authed := s.o.Auth.Middleware(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			authed.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// limitBody ограничивает размер тела запроса (больше — 413 payload_too_large).
func (s *Server) limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > s.o.MaxBodyBytes {
			problem.PayloadTooLarge(w, r, "тело запроса больше предела сервиса")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, s.o.MaxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// operationMiddleware запоминает эндпоинт для метрик.
func (s *Server) operationMiddleware(f gen.StrictHandlerFunc, operationID string) gen.StrictHandlerFunc {
	op := strings.ToLower(operationID[:1]) + operationID[1:]
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		if h, ok := ctx.Value(keyOperation).(*opHolder); ok {
			h.op = op
		}
		return f(ctx, w, r, request)
	}
}

// jsonResponse — ответ с готовым телом; реализует Visit*Response всех эндпоинтов
// (см. visit.go), чтобы обработчики не собирали типы ответов по одному.
type jsonResponse struct {
	status int
	body   []byte // nil — без тела (204)
}

func newJSON(status int, v any) (jsonResponse, error) {
	if v == nil {
		return jsonResponse{status: status}, nil
	}
	body, err := json.Marshal(v)
	if err != nil {
		return jsonResponse{}, err
	}
	return jsonResponse{status: status, body: body}, nil
}

func (j jsonResponse) visit(w http.ResponseWriter) error {
	if j.body == nil {
		w.WriteHeader(j.status)
		return nil
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(j.body)))
	w.WriteHeader(j.status)
	_, err := w.Write(j.body)
	return err
}
