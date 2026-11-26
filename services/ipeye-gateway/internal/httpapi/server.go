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
	"bitrix-auto/services/ipeye-gateway/internal/domain"
	"bitrix-auto/services/ipeye-gateway/internal/httpapi/gen"
	"bitrix-auto/services/ipeye-gateway/internal/ipeye"
	"bitrix-auto/services/ipeye-gateway/internal/metrics"
	"bitrix-auto/services/ipeye-gateway/internal/store"
)

// API — REST API IPEYE (реализация — ipeye.Client).
type API interface {
	GetAccountBalance(ctx context.Context) (ipeye.AccountBalance, error)
	GetPseudoUserAccess(ctx context.Context, login string) (ipeye.Access, error)
	ChangePassword(ctx context.Context, login, password string) error
	DeletePseudoUser(ctx context.Context, login string) error
	Ready(ctx context.Context) error
}

// LK — веб-ЛК IPEYE (реализация — ipeye.LK). Вызывается только под очередью Gate.
type LK interface {
	FindUser(ctx context.Context, login string) (ipeye.LKUser, bool, error)
	Create(ctx context.Context, u ipeye.NewUser) (int64, bool, error)
	GrantWatch(ctx context.Context, login string, devcodes []string) error
	LoginBlocked() (bool, string)
}

// Snapshots — кэш снимка ЛК (реализация — snapshot.Cache).
type Snapshots interface {
	Get(ctx context.Context, refresh bool) (*ipeye.Snapshot, bool, error)
	Invalidate()
}

// Gate — очередь к веб-ЛК (реализация — gate.Gate).
type Gate interface {
	Acquire(ctx context.Context) (func(), error)
}

// Store — база шлюза (реализация — store.Store).
type Store interface {
	Ping(ctx context.Context) error
	Begin(ctx context.Context, caller, key, hash string, ttl time.Duration) (store.Begin, error)
	Finish(ctx context.Context, caller, key string, r store.Response, ttl time.Duration) error
	Release(ctx context.Context, caller, key string) error
}

// Options — зависимости и настройки HTTP API.
type Options struct {
	API       API
	LK        LK
	Snapshots Snapshots
	Gate      Gate
	Store     Store
	Auth      *bearer.Authenticator
	Guard     domain.Guard
	// FingerprintSecret — секрет HMAC-отпечатков запросов (store.FingerprintSecret).
	FingerprintSecret []byte
	MaxBodyBytes      int64
	IdempotencyTTL    time.Duration
	// WriteTimeout — срок изменения вместе с проверками; изменение доводится до
	// конца, даже если вызывающий отключился (иначе исход стал бы неизвестным).
	WriteTimeout time.Duration
	// ReadyTimeout — срок проверки входа в API для /readyz.
	ReadyTimeout time.Duration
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
	metricRequests = "ipeye_gw_http_requests_total"
	metricDuration = "ipeye_gw_http_request_duration_seconds"
	metricReplays  = "ipeye_gw_idempotent_replays_total"
	metricSnapshot = "ipeye_gw_snapshot_cache_total"
)

// NewHandler собирает HTTP API: X-Request-ID → журнал запросов (без тел и query,
// логин в пути маскирован) → метрики → Bearer (только /v1/*) → лимит тела →
// маршруты контракта.
func NewHandler(o Options) (http.Handler, error) {
	switch {
	case o.API == nil || o.LK == nil || o.Snapshots == nil || o.Gate == nil || o.Store == nil || o.Auth == nil ||
		o.Metrics == nil || o.Logger == nil:
		return nil, errors.New("httpapi: не заданы зависимости")
	case o.IdempotencyTTL < domain.MinIdempotencyTTL:
		return nil, errors.New("httpapi: ключи идемпотентности хранятся не меньше 24 ч")
	case o.MaxBodyBytes <= 0:
		return nil, errors.New("httpapi: не задан предел тела запроса")
	case len(o.FingerprintSecret) < 16:
		return nil, errors.New("httpapi: не задан секрет отпечатков запросов")
	}
	if o.WriteTimeout <= 0 {
		o.WriteTimeout = 5 * time.Minute
	}
	if o.ReadyTimeout <= 0 {
		o.ReadyTimeout = 10 * time.Second
	}
	o.Metrics.Counter(metricRequests, "Запросы к шлюзу по эндпоинтам и статусам.", "operation", "status")
	o.Metrics.Histogram(metricDuration, "Длительность обработки запросов к шлюзу.", metrics.DurationBuckets, "operation")
	o.Metrics.Counter(metricReplays, "Повторы изменений с тем же ключом идемпотентности (ответ из базы).", "operation")
	o.Metrics.Counter(metricSnapshot, "Чтения снимка: из кэша (hit) или из IPEYE (miss).", "result")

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
	h = accesslog.Middleware(o.Logger, accesslog.Options{Path: s.logPath})(h)
	h = reqid.Middleware(h)
	return h, nil
}

// logPath — путь для журнала запросов: логин жильца в пути маскируется,
// полностью виден только тестовый.
func (s *Server) logPath(r *http.Request) string {
	return domain.LogPath(r.URL.EscapedPath(), s.o.Guard.IsTestLogin, ipeye.MaskLogin)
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

const (
	accountBalancePath   = "/v1/account/balance"
	accountBalanceCaller = "account-balance"
)

// authV1 проверяет Bearer для /v1/* и ограничивает выделенный токен одним GET.
func (s *Server) authV1(next http.Handler) http.Handler {
	const denied = "маршрут недоступен для вызывающего"
	authed := s.o.Auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, _ := bearer.CallerFromContext(r.Context())
		if r.URL.Path == accountBalancePath {
			if caller != accountBalanceCaller || r.Method != http.MethodGet {
				problem.ForbiddenByGuard(w, r, denied)
				return
			}
		} else if caller == accountBalanceCaller {
			problem.ForbiddenByGuard(w, r, denied)
			return
		}
		next.ServeHTTP(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			authed.ServeHTTP(w, r)
			return
		}
		// Служебные маршруты по-прежнему доступны без токена.
		if caller, _ := s.o.Auth.Authenticate(r.Header.Get("Authorization")); caller == accountBalanceCaller {
			accesslog.SetCaller(r.Context(), caller)
			problem.ForbiddenByGuard(w, r, denied)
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

func ok(v any) (jsonResponse, error) { return newJSON(http.StatusOK, v) }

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
