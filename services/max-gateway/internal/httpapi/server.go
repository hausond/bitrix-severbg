package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/libs/go/accesslog"
	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/max-gateway/internal/domain"
	"bitrix-auto/services/max-gateway/internal/httpapi/gen"
	"bitrix-auto/services/max-gateway/internal/metrics"
	"bitrix-auto/services/max-gateway/internal/store"
)

// Engine — движок мониторинга (реализация — alerts.Engine).
type Engine interface {
	Run(ctx context.Context) (store.RunRecord, error)
	Last(ctx context.Context) (store.RunRecord, bool, bool)
	Running() bool
}

// Source — источник списка панелей (реализация — panelsrc.Client/FileSource).
type Source interface {
	Ready(ctx context.Context) error
}

// Sender — отправка в MAX (реализация — maxclient.Client).
type Sender interface {
	Send(ctx context.Context, chatID int64, text string) (string, error)
	Me(ctx context.Context) error
}

// Store — база шлюза (реализация — store.Store).
type Store interface {
	Ping(ctx context.Context) error
	Statuses(ctx context.Context) (map[string]domain.Status, error)
	Alerts(ctx context.Context, limit int) ([]store.AlertRecord, error)
	AlertStats(ctx context.Context, days int) (store.AlertStats, error)
	LoadAlertSettings(ctx context.Context, defaults store.AlertSettings) (store.AlertSettings, error)
	SaveAlertSettings(ctx context.Context, a store.AlertSettings) error
	RegistryEntries(ctx context.Context) ([]store.RegistryEntry, error)
	RegistryEntryByID(ctx context.Context, id string) (store.RegistryEntry, bool, error)
	SetRegistryEnabled(ctx context.Context, id string, enabled bool, now time.Time) (bool, error)
	UpsertManual(ctx context.Context, e store.RegistryEntry, now time.Time) error
	UpsertDiscovered(ctx context.Context, devices []domain.Device, now time.Time) error
	DeleteRegistry(ctx context.Context, id string) (bool, error)
}

// Discoverer — автопоиск камер (реализация — camerasrc.Discoverer). Может быть nil.
type Discoverer interface {
	Discover(ctx context.Context) ([]domain.Device, []string)
	Ready(ctx context.Context) []string
}

// Options — зависимости и настройки HTTP API.
type Options struct {
	Engine    Engine
	Source    Source
	Discovery Discoverer // может быть nil: автопоиск выключен
	Store     Store
	Sender    Sender // может быть nil: оповещения выключены
	Auth      *bearer.Authenticator
	Metrics   *metrics.Registry
	Logger    *slog.Logger
	Now       func() time.Time

	// Interval — период цикла (для /v1/info).
	Interval time.Duration
	// Defaults — настройки оповещений по умолчанию (из конфигурации).
	Defaults store.AlertSettings
	// ChatID — id чата MAX (из конфигурации, 0 — не задан).
	ChatID int64
	// Discovery — включён ли автопоиск камер (для /v1/info).
	DiscoveryEnabled bool
	// Version — версия сборки (для /v1/info).
	Version string
	// MaxBodyBytes — предел тела запроса.
	MaxBodyBytes int64
	// ReadyTimeout — срок проверки зависимостей в /readyz.
	ReadyTimeout time.Duration
}

// Server — реализация gen.StrictServerInterface.
type Server struct {
	o   Options
	log *slog.Logger
}

// Метрики HTTP API.
const (
	metricRequests = "max_gw_http_requests_total"
	metricDuration = "max_gw_http_request_duration_seconds"
)

// NewHandler собирает HTTP API: X-Request-ID → журнал запросов → метрики →
// Bearer (только /v1/*) → лимит тела → маршруты контракта.
func NewHandler(o Options) (http.Handler, error) {
	switch {
	case o.Engine == nil || o.Source == nil || o.Store == nil || o.Auth == nil || o.Metrics == nil || o.Logger == nil:
		return nil, errors.New("httpapi: не заданы зависимости")
	case o.MaxBodyBytes <= 0:
		return nil, errors.New("httpapi: не задан предел тела запроса")
	}
	if o.ReadyTimeout <= 0 {
		o.ReadyTimeout = 10 * time.Second
	}
	if o.Now == nil {
		o.Now = func() time.Time { return time.Now().UTC() }
	}
	o.Metrics.Counter(metricRequests, "Запросы к шлюзу по эндпоинтам и статусам.", "operation", "status")
	o.Metrics.Histogram(metricDuration, "Длительность обработки запросов к шлюзу.", metrics.DurationBuckets, "operation")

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
	var h http.Handler = mux
	h = s.limitBody(h)
	h = s.authV1(h)
	h = s.observe(h)
	h = accesslog.Middleware(o.Logger, accesslog.Options{})(h)
	h = reqid.Middleware(h)
	return h, nil
}

type ctxKey int

const keyOperation ctxKey = iota + 1

// opHolder — эндпоинт текущего запроса: выставляет operationMiddleware, читает observe.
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
			problem.PayloadTooLarge(w, r, "тело запроса больше предела шлюза")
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
	status      int
	body        []byte // nil — без тела (204)
	contentType string
}

func newJSON(status int, v any) (jsonResponse, error) {
	if v == nil {
		return jsonResponse{status: status}, nil
	}
	body, err := json.Marshal(v)
	if err != nil {
		return jsonResponse{}, err
	}
	return jsonResponse{status: status, body: body, contentType: "application/json; charset=utf-8"}, nil
}

func newText(status int, contentType, text string) jsonResponse {
	return jsonResponse{status: status, body: []byte(text), contentType: contentType}
}

func ok(v any) (jsonResponse, error) { return newJSON(http.StatusOK, v) }

// ptr возвращает указатель на значение (для необязательных полей контракта).
func ptr[T any](v T) *T { return &v }

func (j jsonResponse) visit(w http.ResponseWriter) error {
	ct := j.contentType
	if ct == "" {
		ct = "application/json; charset=utf-8"
	}
	if j.body == nil {
		w.WriteHeader(j.status)
		return nil
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Length", strconv.Itoa(len(j.body)))
	w.WriteHeader(j.status)
	_, err := w.Write(j.body)
	return err
}

// compile-time проверка: fmt используется в errors.go/handlers (единый пакет).
var _ = fmt.Sprintf
