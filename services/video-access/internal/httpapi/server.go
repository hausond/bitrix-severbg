package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"bitrix-auto/libs/go/accesslog"
	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/video-access/internal/domain/requests"
	"bitrix-auto/services/video-access/internal/domain/workflow"
	"bitrix-auto/services/video-access/internal/httpapi/gen"
	"bitrix-auto/services/video-access/internal/store"
)

// Engine — состояние рабочего цикла (реализация — workflow.Engine).
type Engine interface {
	Health() workflow.Health
}

// DB — база состояния (реализация — store.Store).
type DB interface {
	Ping(ctx context.Context) error
	Stats(ctx context.Context) (requests.Stats, error)
	Get(ctx context.Context, dealID int64) (requests.State, bool, error)
	Actions(ctx context.Context, dealID int64) ([]requests.Action, error)
	ListRequests(ctx context.Context, f store.RequestFilter) ([]requests.State, *store.PageKey, error)
	ListActions(ctx context.Context, f store.ActionFilter) ([]requests.Action, *store.PageKey, error)
	FindIdempotent(ctx context.Context, caller, key string) (store.IdempotentResponse, bool, error)
	SaveIdempotent(ctx context.Context, caller, key string, r store.IdempotentResponse, ttl time.Duration) error
}

// ErrCycleBusy — цикл уже идёт или уже поставлен (POST /v1/cycles → 409).
var ErrCycleBusy = errors.New("цикл уже идёт или уже поставлен")

// CycleRun — итог одного цикла (для /v1/status).
type CycleRun struct {
	StartedAt  time.Time
	FinishedAt time.Time // нулевое — цикл ещё идёт
	Processed  int
	Error      string // без ПДн; "" — без ошибок
}

// CycleState — последний цикл и стоит ли внеочередной.
type CycleState struct {
	Last   *CycleRun
	Queued bool
}

// Cycles — запуск внеочередного цикла (реализация — планировщик в internal/app).
type Cycles interface {
	// Enqueue ставит внеочередной цикл; ErrCycleBusy — цикл идёт или уже поставлен.
	Enqueue(now time.Time) error
	State() CycleState
}

// Dependency — внешняя зависимость для /readyz: bitrix-gateway, ipeye-gateway, documents.
type Dependency struct {
	Name  gen.DependencyCheckName
	Ready func(ctx context.Context) error
}

// Options — зависимости и настройки HTTP API.
type Options struct {
	Engine Engine
	DB     DB
	Cycles Cycles
	// Auth — токены вызывающих (VIDEO_ACCESS_TOKEN_<CALLER>); nil — токенов нет,
	// /v1/* отвечает 401 (служебные эндпоинты работают).
	Auth         *bearer.Authenticator
	Dependencies []Dependency
	Mode         string // shadow | live
	DeployRole   string // dev | reference | production
	Logger       *slog.Logger
	Now          func() time.Time
	// CheckTimeout — срок проверки одной зависимости в /readyz; по умолчанию 3 с.
	CheckTimeout time.Duration
}

// idempotencyTTL — сколько хранится ключ POST /v1/cycles (стандарт §6.5).
const idempotencyTTL = 24 * time.Hour

// Server — реализация gen.StrictServerInterface.
type Server struct {
	o   Options
	log *slog.Logger
	// cycleMu — POST /v1/cycles по одному: проверка ключа, постановка цикла и
	// сохранение ответа не перемешиваются между запросами.
	cycleMu sync.Mutex
}

// NewHandler собирает HTTP API: X-Request-ID → журнал запросов (без тел и query)
// → Bearer (только /v1/*) → маршруты контракта.
func NewHandler(o Options) (http.Handler, error) {
	if o.Engine == nil || o.DB == nil || o.Cycles == nil || o.Logger == nil {
		return nil, errors.New("httpapi: не заданы зависимости")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.CheckTimeout <= 0 {
		o.CheckTimeout = 3 * time.Second
	}
	s := &Server{o: o, log: o.Logger}
	strict := gen.NewStrictHandlerWithOptions(s, nil, gen.StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  s.requestError,
		ResponseErrorHandlerFunc: s.writeError,
	})
	mux := http.NewServeMux()
	gen.HandlerWithOptions(strict, gen.StdHTTPServerOptions{BaseRouter: mux, ErrorHandlerFunc: s.paramError})
	var h http.Handler = mux
	h = s.authV1(h)
	h = accesslog.Middleware(o.Logger, accesslog.Options{})(h)
	h = reqid.Middleware(h)
	return h, nil
}

// authV1 — Bearer для /v1/*; служебные эндпоинты — без авторизации.
func (s *Server) authV1(next http.Handler) http.Handler {
	var authed http.Handler = http.HandlerFunc(problem.Unauthorized)
	if s.o.Auth != nil {
		authed = s.o.Auth.Middleware(next)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			authed.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// validationError — запрос не прошёл проверку (400 validation_failed).
type validationError struct{ detail string }

func (e *validationError) Error() string { return e.detail }

func invalid(detail string) error { return &validationError{detail: detail} }

// notFoundError — заявки нет (404 request_not_found).
type notFoundError struct{ detail string }

func (e *notFoundError) Error() string { return e.detail }

// writeError — ResponseErrorHandlerFunc strict-сервера: ошибка обработчика →
// problem+json. Внутренняя ошибка логируется здесь один раз.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var (
		ve *validationError
		nf *notFoundError
	)
	switch {
	case errors.As(err, &ve):
		problem.ValidationFailed(w, r, ve.detail)
	case errors.As(err, &nf):
		problem.NotFound(w, r, "request", "Заявка не найдена", nf.detail)
	case errors.Is(err, ErrCycleBusy):
		problem.Write(w, r, problem.Details{Title: "Цикл уже идёт", Status: http.StatusConflict,
			Code: problem.CodeConflict, Detail: "цикл уже идёт или уже поставлен — итог в GET /v1/status"})
	default:
		s.log.ErrorContext(r.Context(), "внутренняя ошибка", "path", r.URL.Path, "err", err.Error())
		problem.Internal(w, r)
	}
}

// requestError — RequestErrorHandlerFunc: тело запроса не разобрано (у API тел нет).
func (s *Server) requestError(w http.ResponseWriter, r *http.Request, _ error) {
	problem.ValidationFailed(w, r, "тело запроса не разобрано")
}

// paramError — ошибка разбора параметров пути, query и заголовков. В detail —
// только имя параметра: значение может быть чем угодно.
func (s *Server) paramError(w http.ResponseWriter, r *http.Request, err error) {
	var (
		pf *gen.InvalidParamFormatError
		rp *gen.RequiredParamError
		rh *gen.RequiredHeaderError
		tm *gen.TooManyValuesForParamError
	)
	switch {
	case errors.As(err, &pf):
		problem.ValidationFailed(w, r, pf.ParamName+": неверный формат")
	case errors.As(err, &rp):
		problem.ValidationFailed(w, r, rp.ParamName+": обязательный параметр")
	case errors.As(err, &rh):
		problem.ValidationFailed(w, r, rh.ParamName+": обязательный заголовок")
	case errors.As(err, &tm):
		problem.ValidationFailed(w, r, tm.ParamName+": слишком много значений")
	default:
		problem.ValidationFailed(w, r, "неверные параметры запроса")
	}
}

// jsonResponse — ответ с готовым телом; реализует Visit*Response всех эндпоинтов
// (visit.go), чтобы обработчики не собирали типы ответов по одному.
type jsonResponse struct {
	status      int
	contentType string // пусто — application/json
	body        []byte
}

func newJSON(status int, v any) (jsonResponse, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return jsonResponse{}, err
	}
	return jsonResponse{status: status, body: body}, nil
}

func (j jsonResponse) visit(w http.ResponseWriter) error {
	ct := j.contentType
	if ct == "" {
		ct = "application/json; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Length", strconv.Itoa(len(j.body)))
	w.WriteHeader(j.status)
	_, err := w.Write(j.body)
	return err
}
