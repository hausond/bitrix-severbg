package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"bitrix-auto/libs/go/accesslog"
	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/bitrix-gateway/internal/bitrix"
	"bitrix-auto/services/bitrix-gateway/internal/domain"
	"bitrix-auto/services/bitrix-gateway/internal/httpapi/gen"
	"bitrix-auto/services/bitrix-gateway/internal/metrics"
	"bitrix-auto/services/bitrix-gateway/internal/store"
)

// Portal — обращения к Битрикс24 (реализация — bitrix.Client).
type Portal interface {
	ListCategories(ctx context.Context) ([]bitrix.Category, error)
	ListStages(ctx context.Context, categoryID int64) ([]bitrix.Stage, error)
	DealFields(ctx context.Context) ([]bitrix.FieldMeta, error)
	ListDeals(ctx context.Context, q bitrix.DealQuery, cur bitrix.Cursor, limit int) ([]bitrix.Deal, *bitrix.Cursor, error)
	GetDeal(ctx context.Context, id int64) (bitrix.Deal, error)
	DownloadFile(ctx context.Context, ref bitrix.FileRef, maxBytes int64) (bitrix.File, error)
	ListDealActivities(ctx context.Context, q bitrix.ActivityQuery, cur bitrix.Cursor, limit int) ([]bitrix.Activity, *bitrix.Cursor, error)
	GetActivity(ctx context.Context, id int64) (bitrix.Activity, error)
	ListProductRows(ctx context.Context, dealID int64) ([]bitrix.ProductRow, error)
	ListStageHistory(ctx context.Context, q bitrix.StageHistoryQuery, cur bitrix.Cursor, limit int) ([]bitrix.StageMove, *bitrix.Cursor, error)
	GetContact(ctx context.Context, id int64) (bitrix.Contact, error)
	GetUser(ctx context.Context, id int64) (bitrix.User, error)
	CurrentUser(ctx context.Context) (bitrix.User, error)

	UpdateStage(ctx context.Context, dealID int64, stageID string) error
	AddTimelineComment(ctx context.Context, dealID int64, text string) (int64, error)
	SendEmail(ctx context.Context, m bitrix.EmailSpec) (int64, error)
	CreateTodo(ctx context.Context, t bitrix.TodoSpec) (int64, error)
	CompleteActivity(ctx context.Context, id int64) error
	CreateContact(ctx context.Context, s bitrix.ContactSpec) (int64, error)
	SetContactEmail(ctx context.Context, id int64, email string, current []bitrix.Multifield) error
	DeleteContact(ctx context.Context, id int64) error
	CreateDeal(ctx context.Context, categoryID int64, fields map[string]any) (int64, error)
	UpdateDeal(ctx context.Context, id int64, fields map[string]any) error
	DeleteDeal(ctx context.Context, id int64) error
}

// Store — база шлюза (реализация — store.Store).
type Store interface {
	Ping(ctx context.Context) error
	Begin(ctx context.Context, caller, key, hash string, ttl time.Duration) (store.Begin, error)
	Finish(ctx context.Context, caller, key string, r store.Response, ttl time.Duration) error
	Release(ctx context.Context, caller, key string) error
	AddTestObject(ctx context.Context, kind string, id int64, caller string) error
	IsTestObject(ctx context.Context, kind string, id int64) (bool, error)
	MarkTestObjectDeleted(ctx context.Context, kind string, id int64) error
}

// Options — зависимости и настройки HTTP API.
type Options struct {
	Portal   Portal
	Store    Store
	Auth     *bearer.Authenticator
	Policies map[string]domain.Policy
	// TestCategoryID — воронка тестовых сделок; TestObjects — включены ли /v1/test/*.
	TestCategoryID int64
	TestObjects    bool
	// TestSourceDeals — сделки, из которых /v1/test/deals копирует файлы (copy_files).
	TestSourceDeals map[int64]bool
	MaxFileBytes    int64
	MaxBodyBytes    int64
	IdempotencyTTL  time.Duration
	// WriteTimeout — срок записи в портал вместе с проверками; запись доводится до
	// конца, даже если вызывающий отключился (иначе исход стал бы неизвестным).
	WriteTimeout time.Duration
	// PortalHealth — состояние последнего обращения к порталу (для /readyz).
	PortalHealth func() (ok bool, detail string)
	Metrics      *metrics.Registry
	Logger       *slog.Logger
}

// Server — реализация gen.StrictServerInterface.
type Server struct {
	o   Options
	log *slog.Logger
}

// Метрики HTTP API.
const (
	metricRequests = "bitrix_gw_http_requests_total"
	metricDuration = "bitrix_gw_http_request_duration_seconds"
	metricReplays  = "bitrix_gw_idempotent_replays_total"
)

// NewHandler собирает HTTP API: X-Request-ID → журнал запросов (без тел и query)
// → метрики → Bearer (только /v1/*) → лимит тела → маршруты контракта.
func NewHandler(o Options) (http.Handler, error) {
	switch {
	case o.Portal == nil || o.Store == nil || o.Auth == nil || o.Metrics == nil || o.Logger == nil:
		return nil, errors.New("httpapi: не заданы зависимости")
	case o.IdempotencyTTL < domain.MinIdempotencyTTL:
		return nil, errors.New("httpapi: ключи идемпотентности хранятся не меньше 24 ч")
	case o.MaxFileBytes <= 0 || o.MaxBodyBytes <= 0:
		return nil, errors.New("httpapi: не заданы пределы размера файла и тела")
	}
	if o.WriteTimeout <= 0 {
		o.WriteTimeout = 3 * time.Minute
	}
	if o.PortalHealth == nil {
		o.PortalHealth = func() (bool, string) { return true, "" }
	}
	o.Metrics.Counter(metricRequests, "Запросы к шлюзу по эндпоинтам и статусам.", "operation", "status")
	o.Metrics.Histogram(metricDuration, "Длительность обработки запросов к шлюзу.", metrics.DurationBuckets, "operation")
	o.Metrics.Counter(metricReplays, "Повторы записей с тем же ключом идемпотентности (ответ из базы).", "operation")

	s := &Server{o: o, log: o.Logger}
	strict := gen.NewStrictHandlerWithOptions(s, []gen.StrictMiddlewareFunc{s.policyMiddleware},
		gen.StrictHTTPServerOptions{
			RequestErrorHandlerFunc:  s.requestError,
			ResponseErrorHandlerFunc: s.writeError,
		})
	mux := http.NewServeMux()
	gen.HandlerWithOptions(strict, gen.StdHTTPServerOptions{
		BaseRouter:       mux,
		ErrorHandlerFunc: s.paramError,
	})
	var h http.Handler = mux
	h = s.limitBody(h)
	h = s.authV1(h)
	h = s.observe(h)
	h = accesslog.Middleware(o.Logger, accesslog.Options{})(h)
	h = reqid.Middleware(h)
	return h, nil
}

type ctxKey int

const (
	keyOperation ctxKey = iota + 1
	keyPolicy
)

// opHolder — эндпоинт текущего запроса: его выставляет policyMiddleware, читает observe.
type opHolder struct{ op string }

// observe считает запросы и их длительность по эндпоинтам и статусам.
func (s *Server) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		holder := &opHolder{op: "unknown"}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), keyOperation, holder)))
		s.o.Metrics.Inc(metricRequests, holder.op, itoa(rec.status))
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
			problem.PayloadTooLarge(w, r, "тело запроса больше предела шлюза")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, s.o.MaxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// policyMiddleware — политика вызывающего для эндпоинтов контракта: нет политики
// или эндпоинт не разрешён — 403 до любого обращения к порталу.
func (s *Server) policyMiddleware(f gen.StrictHandlerFunc, operationID string) gen.StrictHandlerFunc {
	op := domain.Operation(strings.ToLower(operationID[:1]) + operationID[1:])
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		if h, ok := ctx.Value(keyOperation).(*opHolder); ok {
			h.op = string(op)
		}
		if !op.IsKnown() {
			return f(ctx, w, r, request)
		}
		caller, _ := bearer.CallerFromContext(ctx)
		p, ok := s.o.Policies[caller]
		if !ok {
			return nil, &domain.GuardError{Reason: "для вызывающего " + caller + " нет политики"}
		}
		if err := p.AllowOperation(op); err != nil {
			return nil, err
		}
		return f(context.WithValue(ctx, keyPolicy, p), w, r, request)
	}
}

// policy — политика вызывающего текущего запроса (выставляет policyMiddleware).
func policy(ctx context.Context) domain.Policy {
	p, _ := ctx.Value(keyPolicy).(domain.Policy)
	return p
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
	w.Header().Set("Content-Length", itoa(len(j.body)))
	w.WriteHeader(j.status)
	_, err := w.Write(j.body)
	return err
}
