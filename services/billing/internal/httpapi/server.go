package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"bitrix-auto/libs/go/accesslog"
	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/billing/internal/domain"
	"bitrix-auto/services/billing/internal/httpapi/gen"
)

// Reader читает данные биллинга и проверяет готовность базы.
type Reader interface {
	ListAccounts(ctx context.Context, after int64, limit int) ([]domain.Account, error)
	ListInvoices(ctx context.Context, after int64, limit int) ([]domain.Invoice, error)
	ListOperations(ctx context.Context, after int64, limit int) ([]domain.Operation, error)
	ListServices(ctx context.Context, after int64, limit int) ([]domain.Service, error)
	ListSubscriptions(ctx context.Context, after int64, limit int) ([]domain.Subscription, error)
	Ready(ctx context.Context) error
}

// DataStore содержит операции хранилища, доступные HTTP API.
type DataStore interface {
	Reader
	CreateManualAccount(context.Context, domain.ManualKey, domain.Account) (domain.ManualResult[domain.Account], error)
	SetManualBalance(context.Context, int64, domain.Balance) (domain.ManualResult[domain.Balance], error)
	SaveManualSubscription(context.Context, *domain.ManualKey, int64, int64, domain.Subscription) (domain.ManualResult[domain.Subscription], error)
	SaveManualInvoice(context.Context, *domain.ManualKey, int64, int64, domain.Invoice) (domain.ManualResult[domain.Invoice], error)
	SaveManualOperation(context.Context, *domain.ManualKey, int64, int64, domain.Operation) (domain.ManualResult[domain.Operation], error)
}

type server struct {
	reader   DataStore
	log      *slog.Logger
	requests atomic.Uint64
}

var errDatabaseUnavailable = errors.New("база биллинга недоступна")

// NewHandler подключает сгенерированные маршруты, сквозной идентификатор и журнал.
func NewHandler(reader DataStore, auth *bearer.Authenticator, log *slog.Logger, writeCallers ...string) (http.Handler, error) {
	if reader == nil || auth == nil || log == nil {
		return nil, errors.New("не заданы зависимости HTTP API")
	}
	s := &server{reader: reader, log: log}
	strict := gen.NewStrictHandlerWithOptions(s, nil, gen.StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  badRequest,
		ResponseErrorHandlerFunc: writeResponseError,
	})
	routes := http.NewServeMux()
	gen.HandlerWithOptions(strict, gen.StdHTTPServerOptions{BaseRouter: routes, ErrorHandlerFunc: badRequest})
	allowedWriters := slices.Clone(writeCallers)
	dispatchRoute := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := routes.Handler(r); pattern == "" {
			writeRoutingError(w, r, routes)
			return
		}
		routes.ServeHTTP(w, r)
	})
	protected := auth.Middleware(protectBillingWrites(dispatchRoute, routes, allowedWriters))
	dispatch := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		_, pattern := routes.Handler(r)
		if billingPath(r.URL.Path) || billingPath(routePath(pattern)) {
			protected.ServeHTTP(w, r)
			return
		}
		dispatchRoute.ServeHTTP(w, r)
	})
	logPath := func(r *http.Request) string {
		_, pattern := routes.Handler(r)
		path := routePath(pattern)
		if billingPath(path) || path == "/healthz" || path == "/readyz" || path == "/metrics" {
			return path
		}
		return "unknown"
	}
	return reqid.Middleware(accesslog.Middleware(log, accesslog.Options{Path: logPath})(dispatch)), nil
}

func billingPath(path string) bool {
	return path == "/api/v1/billing" || strings.HasPrefix(path, "/api/v1/billing/")
}

func routePath(pattern string) string {
	_, path, _ := strings.Cut(pattern, " ")
	return path
}

func badRequest(w http.ResponseWriter, r *http.Request, _ error) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		problem.ValidationFailed(w, r, "проверьте параметры limit и cursor")
		return
	}
	problem.ValidationFailed(w, r, "проверьте ID, заголовки и тело запроса")
}

func writeResponseError(w http.ResponseWriter, r *http.Request, err error) {
	var missing domain.ManualNotFound
	switch {
	case errors.As(err, &missing):
		problem.NotFound(w, r, string(missing), "Запись не найдена", "")
	case errors.Is(err, domain.ErrManualForbidden):
		problem.ForbiddenByGuard(w, r, domain.ErrManualForbidden.Error())
	case errors.Is(err, domain.ErrManualKeyConflict), errors.Is(err, domain.ErrManualInvoiceAccount):
		problem.Conflict(w, r, err.Error())
	case errors.Is(err, domain.ErrManualValidation):
		problem.ValidationFailed(w, r, err.Error())
	case errors.Is(err, errPagination):
		badRequest(w, r, err)
	case errors.Is(err, errDatabaseUnavailable):
		problem.Write(w, r, problem.Details{Status: http.StatusServiceUnavailable,
			Title: "Сервис не готов", Code: problem.CodeInternal, Detail: errDatabaseUnavailable.Error()})
	default:
		problem.Internal(w, r)
	}
}

func writeRoutingError(w http.ResponseWriter, r *http.Request, routes *http.ServeMux) {
	probe := r.Clone(r.Context())
	var allowed []string
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut} {
		probe.Method = method
		if _, pattern := routes.Handler(probe); pattern != "" {
			allowed = append(allowed, method)
		}
	}
	if len(allowed) != 0 {
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		problem.Write(w, r, problem.Details{Status: http.StatusMethodNotAllowed,
			Title: "Метод не поддерживается", Code: "method_not_allowed"})
		return
	}
	problem.NotFound(w, r, "route", "Маршрут не найден", "")
}

// Health проверяет, что процесс отвечает.
func (s *server) Health(context.Context, gen.HealthRequestObject) (gen.HealthResponseObject, error) {
	return gen.Health200JSONResponse{HealthyJSONResponse: gen.HealthyJSONResponse{Status: gen.Ok}}, nil
}

// Ready проверяет, что таблицы SQLite доступны.
func (s *server) Ready(ctx context.Context, _ gen.ReadyRequestObject) (gen.ReadyResponseObject, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := s.reader.Ready(ctx); err != nil {
		return nil, errDatabaseUnavailable
	}
	return gen.Ready200JSONResponse{HealthyJSONResponse: gen.HealthyJSONResponse{Status: gen.Ok}}, nil
}

// Metrics возвращает счётчик HTTP-запросов в формате Prometheus.
func (s *server) Metrics(context.Context, gen.MetricsRequestObject) (gen.MetricsResponseObject, error) {
	return metricsResponse(s.requests.Load()), nil
}

type metricsResponse uint64

// VisitMetricsResponse пишет метрики с версией текстового формата Prometheus.
func (m metricsResponse) VisitMetricsResponse(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, err := fmt.Fprintf(w, "# HELP billing_http_requests_total HTTP requests received.\n"+
		"# TYPE billing_http_requests_total counter\nbilling_http_requests_total %d\n", m)
	return err
}
