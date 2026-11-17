package httpapi

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/routerpoll"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Опрос роутеров по расписанию, журнал событий и сводка (шаг 10.18c).

// RouterPoller — планировщик опроса роутеров (реализация — routerpoll.Scheduler).
type RouterPoller interface {
	Status(ctx context.Context) (routerpoll.Status, error)
	Enable() bool
	Disable() bool
	Resume(ctx context.Context, rec domain.AuditRecord) (bool, error)
}

// disabledPoller — планировщик не подключён: состояние «off», команды отвечают 501.
type disabledPoller struct{}

func (disabledPoller) Status(context.Context) (routerpoll.Status, error) {
	return routerpoll.Status{State: domain.PollerOff}, nil
}
func (disabledPoller) Enable() bool  { return false }
func (disabledPoller) Disable() bool { return false }
func (disabledPoller) Resume(context.Context, domain.AuditRecord) (bool, error) {
	return false, notImplemented("опрос роутеров не подключён")
}

var (
	errPollerHalted    = errors.New("планировщик остановлен предохранителем")
	errPollerNotHalted = errors.New("планировщик не остановлен")
	errPollerOff       = errors.New("планировщик опроса роутеров не подключён")
)

// errExportTooLarge — строк в выгрузке больше предела.
type errExportTooLarge struct{ Rows, Max int }

func (e *errExportTooLarge) Error() string {
	return "строк в выгрузке больше предела"
}

const defaultRouterExportMaxRows = 100000

func (s *Server) exportMaxRows() int {
	if s.o.RouterExportMaxRows > 0 {
		return s.o.RouterExportMaxRows
	}
	return defaultRouterExportMaxRows
}

func (s *Server) poller() RouterPoller {
	if s.o.RouterPoller == nil {
		return disabledPoller{}
	}
	return s.o.RouterPoller
}

func toRouterPoller(st routerpoll.Status) gen.RouterPoller {
	status := gen.RouterPollerStatusRunning
	switch st.State {
	case domain.PollerOff:
		status = gen.RouterPollerStatusOff
	case domain.PollerHalted:
		status = gen.RouterPollerStatusHalted
	}
	c := st.Config
	return gen.RouterPoller{
		Status: status, EnvEnabled: st.EnvEnabled, RuntimeEnabled: st.RuntimeEnabled, Collect: c.Collect,
		HaltedReason: optString(st.HaltedReason), HaltedAt: formatOptTime(st.HaltedAt), LastCycleAt: formatOptTime(st.LastCycleAt),
		NetworkIssue: st.NetworkIssue, PollingRouters: st.PollingRouters,
		LightIntervalSeconds: seconds(c.Interval), SectionsIntervalSeconds: seconds(c.SectionsInterval),
		ConfigIntervalSeconds: seconds(c.ConfigInterval), MaxBackoffSeconds: seconds(c.MaxBackoff),
		BreakerThreshold: c.BreakerThreshold, BreakerWindowSeconds: seconds(c.BreakerWindow),
	}
}

// GetRoutersPoller — состояние планировщика.
func (s *Server) GetRoutersPoller(ctx context.Context, _ gen.GetRoutersPollerRequestObject) (gen.GetRoutersPollerResponseObject, error) {
	st, err := s.poller().Status(ctx)
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusOK, toRouterPoller(st))
}

func severityCounts(c store.SeverityCounts) gen.RouterSummarySeverity {
	return gen.RouterSummarySeverity{Info: c.Info, Warn: c.Warn, Critical: c.Critical}
}

// GetRoutersSummary — сводка: роутеры по состояниям, события по важности, состояние планировщика.
func (s *Server) GetRoutersSummary(ctx context.Context, _ gen.GetRoutersSummaryRequestObject) (gen.GetRoutersSummaryResponseObject, error) {
	sum, err := s.o.Store.Summary(ctx)
	if err != nil {
		return nil, err
	}
	st, err := s.poller().Status(ctx)
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusOK, gen.RoutersSummary{
		Routers: gen.RouterSummaryStates{Total: sum.Total, Unchecked: sum.Unchecked, Ok: sum.OK, Unreachable: sum.Unreachable,
			Paused: sum.Paused, NoPassword: sum.NoPassword, NotPolled: sum.NotPolled},
		OpenEvents: severityCounts(sum.OpenEvents), UnackedEvents: severityCounts(sum.UnackedEvents),
		Poller: toRouterPoller(st),
	})
}

// pollerCommand — общая часть команд планировщика: изменение под ключом идемпотентности и запись в аудит.
func (s *Server) pollerCommand(ctx context.Context, op domain.Operation, key, actor, action string,
	run func(ctx context.Context, a domain.AuditRecord) error) (jsonResponse, error) {
	if err := domain.CheckActor(actor); err != nil {
		return jsonResponse{}, err
	}
	m := mutation{op: op, key: key, target: "poller", body: struct{}{},
		audit: domain.AuditRecord{Actor: actor, Action: action, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		if err := run(ctx, a); err != nil {
			return jsonResponse{}, err
		}
		st, err := s.poller().Status(ctx)
		if err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, toRouterPoller(st))
	})
}

func (s *Server) auditPoller(ctx context.Context, a domain.AuditRecord, detail string) {
	a.Detail = detail
	if err := s.o.Store.AppendAudit(ctx, a, s.o.Now()); err != nil {
		s.log.ErrorContext(ctx, "команда планировщика роутеров не записана в аудит", "err", err.Error())
	}
}

// EnableRoutersPoller включает планировщик (рантайм-переключатель). Остановку предохранителем не снимает.
func (s *Server) EnableRoutersPoller(ctx context.Context, req gen.EnableRoutersPollerRequestObject) (gen.EnableRoutersPollerResponseObject, error) {
	return s.pollerCommand(ctx, domain.OpEnableRoutersPoller, req.Params.IdempotencyKey, req.Params.XActor, domain.ActionRouterPollerEnable,
		func(ctx context.Context, a domain.AuditRecord) error {
			st, err := s.poller().Status(ctx)
			if err != nil {
				return err
			}
			if st.State == domain.PollerHalted {
				return errPollerHalted
			}
			s.poller().Enable()
			s.auditPoller(ctx, a, "")
			return nil
		})
}

// DisableRoutersPoller выключает планировщик: новые опросы не начинаются, идущие доводятся до конца.
func (s *Server) DisableRoutersPoller(ctx context.Context, req gen.DisableRoutersPollerRequestObject) (gen.DisableRoutersPollerResponseObject, error) {
	return s.pollerCommand(ctx, domain.OpDisableRoutersPoller, req.Params.IdempotencyKey, req.Params.XActor, domain.ActionRouterPollerDisable,
		func(ctx context.Context, a domain.AuditRecord) error {
			s.poller().Disable()
			s.auditPoller(ctx, a, "")
			return nil
		})
}

// ResumeRoutersPoller снимает остановку предохранителем. Не остановлен — 409 poller_not_halted.
func (s *Server) ResumeRoutersPoller(ctx context.Context, req gen.ResumeRoutersPollerRequestObject) (gen.ResumeRoutersPollerResponseObject, error) {
	return s.pollerCommand(ctx, domain.OpResumeRoutersPoller, req.Params.IdempotencyKey, req.Params.XActor, domain.ActionRouterPollerResume,
		func(ctx context.Context, a domain.AuditRecord) error {
			changed, err := s.poller().Resume(ctx, a)
			if err != nil {
				return err
			}
			if !changed {
				return errPollerNotHalted
			}
			return nil
		})
}

// pollToggle — включение и выключение опроса у пачки роутеров.
func (s *Server) pollToggle(ctx context.Context, enable bool, key, actor string, body *gen.RouterPollToggle) (jsonResponse, error) {
	if err := domain.CheckActor(actor); err != nil {
		return jsonResponse{}, err
	}
	if body == nil {
		return jsonResponse{}, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	ids, err := parseBatchIDs(body.Ids)
	if err != nil {
		return jsonResponse{}, err
	}
	if enable && (body.Confirm == nil || !*body.Confirm) {
		return jsonResponse{}, &domain.FieldError{Field: "confirm",
			Reason: "включение опроса требует подтверждения (confirm=true): роутеры будут подключаться по SSH по расписанию"}
	}
	op, action := domain.OpDisableRoutersPolling, domain.ActionRouterPollDisable
	if enable {
		op, action = domain.OpEnableRoutersPolling, domain.ActionRouterPollEnable
	}
	m := mutation{op: op, key: key, target: "batch", body: struct {
		IDs     []string
		Confirm bool
	}{ids, enable}, audit: domain.AuditRecord{Actor: actor, Action: action, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		res, err := s.o.Store.SetRoutersPoll(ctx, ids, enable, s.o.Now(), a)
		if err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, gen.RouterPollToggleResult{Changed: res.Changed, Unchanged: res.Unchanged,
			SkippedNoPassword: res.SkippedNoPassword})
	})
}

// EnableRoutersPolling включает опрос по расписанию у пачки роутеров (до 50, с подтверждением).
func (s *Server) EnableRoutersPolling(ctx context.Context, req gen.EnableRoutersPollingRequestObject) (gen.EnableRoutersPollingResponseObject, error) {
	return s.pollToggle(ctx, true, req.Params.IdempotencyKey, req.Params.XActor, req.Body)
}

// DisableRoutersPolling выключает опрос по расписанию у пачки роутеров.
func (s *Server) DisableRoutersPolling(ctx context.Context, req gen.DisableRoutersPollingRequestObject) (gen.DisableRoutersPollingResponseObject, error) {
	return s.pollToggle(ctx, false, req.Params.IdempotencyKey, req.Params.XActor, req.Body)
}

// ---- События ----

// eventCursor — непрозрачный курсор списка событий: номер последнего отданного события.
func encodeEventCursor(id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte("e:" + strconv.FormatInt(id, 10)))
}

func decodeEventCursor(c *string) (int64, error) {
	if c == nil || *c == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(*c)
	if err != nil || !strings.HasPrefix(string(raw), "e:") {
		return 0, &domain.FieldError{Field: "cursor", Reason: "неверный курсор"}
	}
	id, err := strconv.ParseInt(string(raw[2:]), 10, 64)
	if err != nil || id < 1 {
		return 0, &domain.FieldError{Field: "cursor", Reason: "неверный курсор"}
	}
	return id, nil
}

// eventFilter разбирает общие условия списка и выгрузки событий.
func eventFilter(routerID *openapi_types.UUID, kind *gen.RouterEventKind, severity *gen.RouterEventSeverity,
	open, acked *bool, from, to *time.Time) (store.EventFilter, error) {
	f := store.EventFilter{Open: open, Acked: acked, From: from, To: to}
	if routerID != nil {
		f.RouterID = routerID.String()
	}
	if kind != nil {
		if !domain.ValidEventKind(string(*kind)) {
			return f, &domain.FieldError{Field: "kind", Reason: "неизвестный вид события"}
		}
		f.Kind = string(*kind)
	}
	if severity != nil {
		if !domain.ValidEventSeverity(string(*severity)) {
			return f, &domain.FieldError{Field: "severity", Reason: "ожидается info, warn или critical"}
		}
		f.Severity = string(*severity)
	}
	if from != nil && to != nil && to.Before(*from) {
		return f, &domain.FieldError{Field: "to", Reason: "раньше начала периода"}
	}
	return f, nil
}

func toEvent(e domain.RouterEvent) gen.RouterEvent {
	out := gen.RouterEvent{Id: e.ID, At: e.At.UTC(), Kind: gen.RouterEventKind(e.Kind), Severity: gen.RouterEventSeverity(e.Severity),
		Mac: optString(e.MAC), Ip: optString(e.IP), Interface: optString(e.Interface), Open: e.Open,
		AckAt: formatOptTime(e.AckAt), AckBy: optString(e.AckBy), RouterName: optString(e.RouterName), Details: e.Details}
	if out.Details == nil {
		out.Details = map[string]string{}
	}
	out.RouterId = optString(e.RouterID)
	return out
}

// ListRouterEvents — страница событий от новых к старым.
func (s *Server) ListRouterEvents(ctx context.Context, req gen.ListRouterEventsRequestObject) (gen.ListRouterEventsResponseObject, error) {
	p := req.Params
	limit, err := domain.PageLimit(p.Limit)
	if err != nil {
		return nil, err
	}
	f, err := eventFilter(p.RouterId, p.Kind, p.Severity, p.Open, p.Acked, p.From, p.To)
	if err != nil {
		return nil, err
	}
	if f.BeforeID, err = decodeEventCursor(p.Cursor); err != nil {
		return nil, err
	}
	f.Limit = limit + 1
	items, err := s.o.Store.ListEvents(ctx, f)
	if err != nil {
		return nil, err
	}
	out := gen.RouterEventList{Items: make([]gen.RouterEvent, 0, len(items))}
	if len(items) > limit {
		items = items[:limit]
		c := encodeEventCursor(items[limit-1].ID)
		out.NextCursor = &c
	}
	for _, e := range items {
		out.Items = append(out.Items, toEvent(e))
	}
	return newJSON(http.StatusOK, out)
}

// AckRouterEvent подтверждает одно событие. Подтверждённое повторно возвращается как есть.
func (s *Server) AckRouterEvent(ctx context.Context, req gen.AckRouterEventRequestObject) (gen.AckRouterEventResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	id := req.EventId
	m := mutation{op: domain.OpAckRouterEvent, key: req.Params.IdempotencyKey, target: strconv.FormatInt(id, 10), body: struct{}{},
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterEventAck, Result: domain.ResultOK,
			Detail: "events=1"}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		e, err := s.o.Store.AckEvent(ctx, id, a.Actor, s.o.Now())
		if err != nil {
			return jsonResponse{}, err
		}
		if err := s.o.Store.AppendAudit(ctx, a, s.o.Now()); err != nil {
			s.log.ErrorContext(ctx, "подтверждение события не записано в аудит", "err", err.Error())
		}
		return newJSON(http.StatusOK, toEvent(e))
	})
}

// AckRouterEventsBatch подтверждает пачку событий (до domain.MaxEventAckBatch). Неизвестные и уже подтверждённые
// пропускаются.
func (s *Server) AckRouterEventsBatch(ctx context.Context, req gen.AckRouterEventsBatchRequestObject) (gen.AckRouterEventsBatchResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	ids := req.Body.Ids
	if len(ids) == 0 || len(ids) > domain.MaxEventAckBatch {
		return nil, &domain.FieldError{Field: "ids", Reason: "ожидается от 1 до " + strconv.Itoa(domain.MaxEventAckBatch) + " номеров"}
	}
	for _, id := range ids {
		if id < 1 {
			return nil, &domain.FieldError{Field: "ids", Reason: "номер события — положительное число"}
		}
	}
	m := mutation{op: domain.OpAckRouterEventsBatch, key: req.Params.IdempotencyKey, target: "batch", body: ids,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterEventAck, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		acked, skipped, err := s.o.Store.AckEvents(ctx, ids, a.Actor, s.o.Now())
		if err != nil {
			return jsonResponse{}, err
		}
		a.Detail = "events=" + strconv.Itoa(acked) + "; skipped=" + strconv.Itoa(skipped)
		if err := s.o.Store.AppendAudit(ctx, a, s.o.Now()); err != nil {
			s.log.ErrorContext(ctx, "подтверждение событий не записано в аудит", "err", err.Error())
		}
		return newJSON(http.StatusOK, gen.RouterEventAckResult{Acked: acked, Skipped: skipped})
	})
}
