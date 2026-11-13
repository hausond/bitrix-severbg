package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/routers"
	"bitrix-auto/services/pc-admin/internal/store"
)

// defaultRouterRefreshTimeout — срок одного обновления данных вместе с очередью.
const defaultRouterRefreshTimeout = 210 * time.Second

// routerAuditedErr оборачивает ошибки, итог которых сервис уже записал в базу и аудит (таймаут подключения, ключ).
func routerAuditedErr(err error) error {
	var timeoutErr *routers.TimeoutError
	var secretsErr *routers.SecretsError
	if errors.As(err, &timeoutErr) || errors.As(err, &secretsErr) {
		return &remote.AuditedError{Err: err}
	}
	return err
}

// RefreshRouter — обновление данных роутера: сведения, устройства и разделы, один SSH-сеанс, только чтение.
func (s *Server) RefreshRouter(ctx context.Context, req gen.RefreshRouterRequestObject) (gen.RefreshRouterResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	timeout := s.o.RouterRefreshTimeout
	if timeout <= 0 {
		timeout = defaultRouterRefreshTimeout
	}
	m := mutation{op: domain.OpRefreshRouter, key: req.Params.IdempotencyKey, target: id, body: struct{}{}, timeout: timeout,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterRefresh, MachineID: id, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		res, err := s.o.Routers.Refresh(ctx, routerWho(a), id)
		if err != nil {
			return jsonResponse{}, routerAuditedErr(err)
		}
		c := toCollectResult(res)
		out := gen.RouterRefreshResult{ActiveClients: c.ActiveClients, Clients: c.Clients, CollectedAt: c.CollectedAt,
			ErrorCode: c.ErrorCode, ErrorDetail: c.ErrorDetail, Fingerprint: c.Fingerprint, Identity: c.Identity, Model: c.Model,
			Neighbors: c.Neighbors, ParseSkipped: c.ParseSkipped, Result: c.Result, RosVersion: c.RosVersion,
			SnapshotReplaced: c.SnapshotReplaced, Sources: c.Sources, State: c.State, Truncated: c.Truncated,
			UptimeSeconds: c.UptimeSeconds, Sections: toSectionOutcomes(res.Sections)}
		return newJSON(http.StatusOK, out)
	})
}

func toSectionOutcomes(in []domain.RouterSectionSave) []gen.RouterSectionOutcome {
	out := make([]gen.RouterSectionOutcome, 0, len(in))
	for _, s := range in {
		state := domain.SectionOK
		if !s.OK {
			state = domain.SectionFailed
		}
		out = append(out, gen.RouterSectionOutcome{Section: s.Section, State: state, ErrorCode: optString(s.ErrorCode)})
	}
	return out
}

// RefreshRoutersBatch принимает пачку обновлений данных и запускает её в фоне.
func (s *Server) RefreshRoutersBatch(ctx context.Context, req gen.RefreshRoutersBatchRequestObject) (gen.RefreshRoutersBatchResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	ids, err := parseBatchIDs(req.Body.Ids)
	if err != nil {
		return nil, err
	}
	m := mutation{op: domain.OpRefreshRoutersBatch, key: req.Params.IdempotencyKey, target: "batch", body: ids,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterRefreshBulk, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		acc, err := s.o.Routers.StartRefreshBatch(ctx, routerWho(a), ids)
		if err != nil {
			return jsonResponse{}, err
		}
		a.Detail = "принято: " + strconv.Itoa(acc.Accepted) + ", пропущено: " +
			strconv.Itoa(acc.SkippedPaused+acc.SkippedNoPassword+acc.SkippedTooSoon)
		if err := s.o.Store.AppendAudit(ctx, a, s.o.Now()); err != nil {
			s.log.ErrorContext(ctx, "запуск пачки обновлений данных роутеров не записан в аудит", "err", err.Error())
		}
		return newJSON(http.StatusAccepted, gen.RouterBatchAccepted{Accepted: acc.Accepted,
			SkippedPaused: acc.SkippedPaused, SkippedNoPassword: acc.SkippedNoPassword, SkippedTooSoon: acc.SkippedTooSoon})
	})
}

// GetRoutersRefreshBatch — состояние последней пачки обновлений данных.
func (s *Server) GetRoutersRefreshBatch(_ context.Context, _ gen.GetRoutersRefreshBatchRequestObject) (gen.GetRoutersRefreshBatchResponseObject, error) {
	return newJSON(http.StatusOK, toBatchStatus(s.o.Routers.RefreshBatchStatus()))
}

// ListRouterSections — состояние разделов роутера (без данных).
func (s *Server) ListRouterSections(ctx context.Context, req gen.ListRouterSectionsRequestObject) (gen.ListRouterSectionsResponseObject, error) {
	items, err := s.o.Store.ListRouterSections(ctx, routerID(req.RouterId))
	if err != nil {
		return nil, err
	}
	out := gen.RouterSectionList{Items: make([]gen.RouterSectionInfo, 0, len(items))}
	for _, it := range items {
		out.Items = append(out.Items, gen.RouterSectionInfo{Section: it.Section, State: it.State, ErrorCode: optString(it.ErrorCode),
			CollectedAt: it.CollectedAt.UTC(), DataAt: formatOptTime(it.DataAt)})
	}
	return newJSON(http.StatusOK, out)
}

// GetRouterSection — данные одного раздела (последние удачные).
func (s *Server) GetRouterSection(ctx context.Context, req gen.GetRouterSectionRequestObject) (gen.GetRouterSectionResponseObject, error) {
	if !domain.ValidSection(req.Section) {
		return nil, &domain.FieldError{Field: "section", Reason: "неизвестный раздел"}
	}
	sec, err := s.o.Store.GetRouterSection(ctx, routerID(req.RouterId), req.Section)
	if errors.Is(err, store.ErrSectionNotFound) {
		// Раздел ещё не собирался: данных нет — пустой ответ, а не ошибка.
		return newJSON(http.StatusOK, gen.RouterSectionData{Section: req.Section, State: domain.SectionFailed,
			CollectedAt: s.o.Now().UTC(), Data: map[string]interface{}{}})
	}
	if err != nil {
		return nil, err
	}
	data := map[string]interface{}{}
	if len(sec.Data) > 0 {
		if err := json.Unmarshal(sec.Data, &data); err != nil {
			return nil, fmt.Errorf("данные раздела: %w", err)
		}
	}
	return newJSON(http.StatusOK, gen.RouterSectionData{Section: sec.Section, State: sec.State, ErrorCode: optString(sec.ErrorCode),
		CollectedAt: sec.CollectedAt.UTC(), DataAt: formatOptTime(sec.DataAt), Data: data})
}

// GetRouterLog читает журнал роутера по запросу; строки нигде не сохраняются.
func (s *Server) GetRouterLog(ctx context.Context, req gen.GetRouterLogRequestObject) (gen.GetRouterLogResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	lines, topic := 0, ""
	if req.Params.Lines != nil {
		lines = *req.Params.Lines
		if lines == 0 {
			return nil, &domain.FieldError{Field: "lines", Reason: "ожидается число от 1 до " + strconv.Itoa(domain.MaxLogLines)}
		}
	}
	if req.Params.Topic != nil {
		topic = *req.Params.Topic
	}
	lr, err := domain.NewLogRequest(lines, topic)
	if err != nil {
		return nil, err
	}
	out, err := s.o.Routers.ViewLog(ctx, routerWhoCtx(ctx, req.Params.XActor),
		routerID(req.RouterId), lr)
	if err != nil {
		return nil, routerErr(err)
	}
	res := gen.RouterLog{Lines: out.Lines, ErrorCode: optString(out.ErrorCode), Topics: domain.LogTopics()}
	if res.Lines == nil {
		res.Lines = []string{}
	}
	return newJSON(http.StatusOK, res)
}

// SnapshotRouterConfig снимает конфигурацию роутера и сохраняет версию, если она изменилась.
func (s *Server) SnapshotRouterConfig(ctx context.Context, req gen.SnapshotRouterConfigRequestObject) (gen.SnapshotRouterConfigResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	timeout := s.o.RouterRefreshTimeout
	if timeout <= 0 {
		timeout = defaultRouterRefreshTimeout
	}
	m := mutation{op: domain.OpSnapshotRouterConfig, key: req.Params.IdempotencyKey, target: id, body: struct{}{}, timeout: timeout,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterConfigSnapshot, MachineID: id, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		res, err := s.o.Routers.SnapshotConfig(ctx, routerWho(a), id, domain.ConfigReasonManual)
		if err != nil {
			return jsonResponse{}, routerAuditedErr(routerErr(err))
		}
		out := gen.RouterConfigSnapshotResult{Changed: res.Changed, ErrorCode: optString(res.ErrorCode), State: res.Router.State}
		if res.Snapshot != nil {
			v := toConfigVersion(*res.Snapshot)
			out.Version = &v
		}
		return newJSON(http.StatusOK, out)
	})
}

func toConfigVersion(c domain.ConfigSnapshot) gen.RouterConfigVersion {
	return gen.RouterConfigVersion{Id: c.ID, TakenAt: c.TakenAt.UTC(), LastCheckedAt: c.LastCheckedAt.UTC(), Reason: c.Reason,
		Size: c.Size, Sha256: c.SHA256, RosVersion: optString(c.ROSVersion)}
}

// ListRouterConfigSnapshots — версии конфигурации без содержимого.
func (s *Server) ListRouterConfigSnapshots(ctx context.Context, req gen.ListRouterConfigSnapshotsRequestObject) (gen.ListRouterConfigSnapshotsResponseObject, error) {
	items, err := s.o.Store.ListConfigSnapshots(ctx, routerID(req.RouterId))
	if err != nil {
		return nil, err
	}
	out := gen.RouterConfigVersionList{Items: make([]gen.RouterConfigVersion, 0, len(items)), Keep: s.o.RouterConfigKeep}
	if out.Keep <= 0 {
		out.Keep = domain.DefaultConfigKeep
	}
	for _, c := range items {
		out.Items = append(out.Items, toConfigVersion(c))
	}
	return newJSON(http.StatusOK, out)
}

// GetRouterConfigSnapshot — версия с расшифрованным содержимым.
func (s *Server) GetRouterConfigSnapshot(ctx context.Context, req gen.GetRouterConfigSnapshotRequestObject) (gen.GetRouterConfigSnapshotResponseObject, error) {
	c, err := s.o.Store.GetConfigSnapshot(ctx, routerID(req.RouterId), req.SnapshotId)
	if err != nil {
		return nil, routerErr(err)
	}
	v := toConfigVersion(c)
	return newJSON(http.StatusOK, gen.RouterConfigContent{Id: v.Id, TakenAt: v.TakenAt, LastCheckedAt: v.LastCheckedAt, Reason: v.Reason,
		Size: v.Size, Sha256: v.Sha256, RosVersion: v.RosVersion, Content: c.Content})
}

// textResponse — ответ text/plain вложением (скачивание конфигурации).
type textResponse struct{ name, body string }

// VisitDownloadRouterConfigSnapshotResponse пишет вложение.
func (t textResponse) VisitDownloadRouterConfigSnapshotResponse(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+t.name+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(t.body)))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, err := w.Write([]byte(t.body))
	return err
}

// DownloadRouterConfigSnapshot отдаёт версию текстом; скачивание пишется в аудит.
func (s *Server) DownloadRouterConfigSnapshot(ctx context.Context, req gen.DownloadRouterConfigSnapshotRequestObject) (gen.DownloadRouterConfigSnapshotResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	c, err := s.o.Store.GetConfigSnapshot(ctx, id, req.SnapshotId)
	if err != nil {
		return nil, routerErr(err)
	}
	rec := domain.AuditRecord{Actor: req.Params.XActor, Caller: callerName(ctx), RequestID: reqid.FromContext(ctx),
		Action: domain.ActionRouterConfigDownload, MachineID: id, Result: domain.ResultOK, Detail: "version=" + strconv.FormatInt(c.ID, 10)}
	if err := s.o.Store.AppendAudit(ctx, rec, s.o.Now()); err != nil {
		// Без записи в аудит конфигурацию не отдаём.
		return nil, err
	}
	name := "router-config-" + strconv.FormatInt(c.ID, 10) + "-" + c.TakenAt.UTC().Format("20060102") + ".rsc"
	return textResponse{name: name, body: c.Content}, nil
}

// DiffRouterConfig — построчное сравнение двух версий.
func (s *Server) DiffRouterConfig(ctx context.Context, req gen.DiffRouterConfigRequestObject) (gen.DiffRouterConfigResponseObject, error) {
	if req.Params.From < 1 || req.Params.To < 1 {
		return nil, &domain.FieldError{Field: "from", Reason: "ожидается номер версии"}
	}
	id := routerID(req.RouterId)
	from, err := s.o.Store.GetConfigSnapshot(ctx, id, req.Params.From)
	if err != nil {
		return nil, routerErr(err)
	}
	to, err := s.o.Store.GetConfigSnapshot(ctx, id, req.Params.To)
	if err != nil {
		return nil, routerErr(err)
	}
	d, err := domain.DiffLines(domain.NormalizeConfig(from.Content), domain.NormalizeConfig(to.Content))
	if err != nil {
		return nil, err
	}
	added, removed := domain.DiffStat(d)
	return newJSON(http.StatusOK, gen.RouterConfigDiff{From: from.ID, To: to.ID, Added: added, Removed: removed, Text: domain.FormatDiff(d, 3)})
}

func callerName(ctx context.Context) string {
	caller, _ := bearer.CallerFromContext(ctx)
	return caller
}

func routerWhoCtx(ctx context.Context, actor string) routers.Who {
	return routers.Who{Actor: actor, Caller: callerName(ctx), RequestID: reqid.FromContext(ctx)}
}
