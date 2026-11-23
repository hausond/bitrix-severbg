package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/routers"
	"bitrix-auto/services/pc-admin/internal/store"
)

// defaultRouterCollectTimeout — срок одного сбора вместе с очередью: сеанс до минуты и запас на ожидание общего
// предела параллельности.
const defaultRouterCollectTimeout = 150 * time.Second

// CollectRouter собирает устройства с роутера: один вход и команды чтения. Данные устройств в ответ не входят — только
// итоги и числа; сами списки читаются отдельными запросами.
func (s *Server) CollectRouter(ctx context.Context, req gen.CollectRouterRequestObject) (gen.CollectRouterResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	timeout := s.o.RouterCollectTimeout
	if timeout <= 0 {
		timeout = defaultRouterCollectTimeout
	}
	m := mutation{op: domain.OpCollectRouter, key: req.Params.IdempotencyKey, target: id, body: struct{}{}, timeout: timeout,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterCollect, MachineID: id, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		res, err := s.o.Routers.Collect(ctx, routerWho(a), id)
		if err != nil {
			var timeoutErr *routers.TimeoutError
			var secretsErr *routers.SecretsError
			if errors.As(err, &timeoutErr) || errors.As(err, &secretsErr) {
				// Итог сбора сервис уже записал в базу и аудит.
				return jsonResponse{}, &remote.AuditedError{Err: err}
			}
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, toCollectResult(res))
	})
}

// parseBatchIDs проверяет список id пачки: от 1 до MaxRouterBatch, без повторов.
func parseBatchIDs(in []openapi_types.UUID) ([]string, error) {
	n := len(in)
	if n == 0 || n > domain.MaxRouterBatch {
		return nil, &domain.FieldError{Field: "ids", Reason: "ожидается от 1 до " + strconv.Itoa(domain.MaxRouterBatch) + " идентификаторов"}
	}
	ids := make([]string, 0, n)
	seen := make(map[string]struct{}, n)
	for _, u := range in {
		id := u.String()
		if _, dup := seen[id]; dup {
			return nil, &domain.FieldError{Field: "ids", Reason: "идентификаторы не должны повторяться"}
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids, nil
}

// CollectRoutersBatch принимает пачку сборов и запускает её в фоне (роутеры — по одному).
func (s *Server) CollectRoutersBatch(ctx context.Context, req gen.CollectRoutersBatchRequestObject) (gen.CollectRoutersBatchResponseObject, error) {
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
	m := mutation{op: domain.OpCollectRoutersBatch, key: req.Params.IdempotencyKey, target: "batch", body: ids,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterCollectBulk, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		acc, err := s.o.Routers.StartCollectBatch(ctx, routerWho(a), ids)
		if err != nil {
			return jsonResponse{}, err
		}
		a.Detail = "принято: " + strconv.Itoa(acc.Accepted) + ", пропущено: " +
			strconv.Itoa(acc.SkippedPaused+acc.SkippedNoPassword+acc.SkippedTooSoon)
		if err := s.o.Store.AppendAudit(ctx, a, s.o.Now()); err != nil {
			s.log.ErrorContext(ctx, "запуск пачки сборов с роутеров не записан в аудит", "err", err.Error())
		}
		return newJSON(http.StatusAccepted, gen.RouterBatchAccepted{Accepted: acc.Accepted,
			SkippedPaused: acc.SkippedPaused, SkippedNoPassword: acc.SkippedNoPassword, SkippedTooSoon: acc.SkippedTooSoon})
	})
}

// GetRoutersCollectBatch — состояние последней пачки сборов.
func (s *Server) GetRoutersCollectBatch(_ context.Context, _ gen.GetRoutersCollectBatchRequestObject) (gen.GetRoutersCollectBatchResponseObject, error) {
	return newJSON(http.StatusOK, toBatchStatus(s.o.Routers.CollectBatchStatus()))
}

func toBatchStatus(b routers.BatchStatus) gen.RouterBatchStatus {
	out := gen.RouterBatchStatus{Running: b.Running, Total: b.Total, Checked: b.Checked, Ok: b.OK, Failed: b.Failed,
		Skipped: b.Skipped, StartedAt: formatOptTime(b.StartedAt), FinishedAt: formatOptTime(b.FinishedAt),
		StoppedReason: optString(b.StoppedReason)}
	if b.Kind != "" {
		kind := b.Kind
		out.Kind = &kind
	}
	return out
}

// GetRouterCollectStatus — последний прогон сбора роутера.
func (s *Server) GetRouterCollectStatus(ctx context.Context, req gen.GetRouterCollectStatusRequestObject) (gen.GetRouterCollectStatusResponseObject, error) {
	id := routerID(req.RouterId)
	run, err := s.o.Store.GetCollectRun(ctx, id)
	if errors.Is(err, store.ErrNoCollectRun) {
		run, err = domain.CollectRun{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := gen.RouterCollectStatus{RouterId: req.RouterId, Result: optString(run.Result), ErrorCode: optString(run.ErrorCode),
		StartedAt: formatOptTime(zeroToNil(run.StartedAt)), FinishedAt: formatOptTime(zeroToNil(run.FinishedAt)),
		SnapshotAt: formatOptTime(run.SnapshotAt), Sources: toCollectSources(run.Sources), Clients: run.Clients,
		ActiveClients: run.ActiveClients, Neighbors: run.Neighbors, ParseSkipped: run.ParseSkipped, Truncated: run.Truncated}
	return newJSON(http.StatusOK, out)
}

func zeroToNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func toCollectSources(in []domain.SourceReport) []gen.RouterCollectSource {
	out := make([]gen.RouterCollectSource, 0, len(in))
	for _, s := range in {
		out = append(out, gen.RouterCollectSource{Source: s.Source, Status: s.Status, ErrorCode: optString(s.ErrorCode),
			Records: s.Records, ParseSkipped: s.ParseSkipped})
	}
	return out
}

func toCollectResult(res routers.CollectOutcome) gen.RouterCollectResult {
	o, run := res.Outcome, res.Run
	out := gen.RouterCollectResult{Result: run.Result, ErrorCode: optString(run.ErrorCode), ErrorDetail: optString(o.ErrorDetail),
		State: res.Router.State, Sources: toCollectSources(run.Sources), Clients: run.Clients, ActiveClients: run.ActiveClients,
		Neighbors: run.Neighbors, ParseSkipped: run.ParseSkipped, Truncated: run.Truncated, SnapshotReplaced: res.SnapshotReplaced,
		CollectedAt: run.FinishedAt.UTC(), Identity: optString(res.Router.Identity), Model: optString(res.Router.Model),
		RosVersion: optString(res.Router.ROSVersion)}
	switch {
	case res.Router.HostKeyPending != "":
		out.Fingerprint = optString(res.Router.HostKeyPending)
	case o.Authenticated:
		out.Fingerprint = optString(o.Fingerprint)
	}
	if res.Router.UptimeSeconds != nil {
		u := int(*res.Router.UptimeSeconds)
		out.UptimeSeconds = &u
	}
	return out
}

// clientFilter разбирает общие параметры списков устройств. Источник и поиск проверяются здесь: неверное — 400 и 422.
func clientFilter(q *string, source *string, active *bool, cursor *string, limitP *gen.Limit) (store.ClientFilter, int, error) {
	f := store.ClientFilter{Active: active}
	limit, err := domain.PageLimit(limitP)
	if err != nil {
		return f, 0, err
	}
	if source != nil {
		if !domain.ValidClientSource(*source) {
			return f, 0, &domain.FieldError{Field: "source", Reason: "ожидается dhcp, arp или bridge"}
		}
		f.Source = *source
	}
	if q != nil && *q != "" {
		if f.Search, err = domain.ParseClientSearch(*q); err != nil {
			return f, 0, err
		}
	}
	if f.After, err = domain.ParseClientCursor(cursor); err != nil {
		return f, 0, err
	}
	f.Limit = limit + 1
	return f, limit, nil
}

// ListRouterClients — устройства роутера из последнего снимка, страница по возрастанию MAC.
func (s *Server) ListRouterClients(ctx context.Context, req gen.ListRouterClientsRequestObject) (gen.ListRouterClientsResponseObject, error) {
	p := req.Params
	var src *string
	if p.Source != nil {
		v := string(*p.Source)
		src = &v
	}
	f, limit, err := clientFilter(p.Q, src, p.Active, p.Cursor, p.Limit)
	if err != nil {
		return nil, err
	}
	f.RouterID = routerID(req.RouterId)
	f.After.RouterID = f.RouterID
	var present *string
	if p.Present != nil {
		v := string(*p.Present)
		present = &v
	}
	if f.Present, err = presentFilter(present); err != nil {
		return nil, err
	}
	if p.Interface != nil {
		f.Interface = *p.Interface
	}
	f.IncludeLocal = p.IncludeRouterInterfaces != nil && *p.IncludeRouterInterfaces
	hits, err := s.o.Store.ListRouterClients(ctx, f)
	if err != nil {
		return nil, err
	}
	out := gen.RouterClientList{Items: make([]gen.RouterClient, 0, len(hits))}
	if len(hits) > limit {
		hits = hits[:limit]
		c := domain.ClientCursor{RouterID: f.RouterID, MAC: hits[limit-1].MAC}.Encode()
		out.NextCursor = &c
	}
	for _, h := range hits {
		out.Items = append(out.Items, toClient(h.RouterClient))
	}
	return newJSON(http.StatusOK, out)
}

// SearchRouterClients — сквозной поиск устройства по снимкам всех роутеров.
func (s *Server) SearchRouterClients(ctx context.Context, req gen.SearchRouterClientsRequestObject) (gen.SearchRouterClientsResponseObject, error) {
	p := req.Params
	var src *string
	if p.Source != nil {
		v := string(*p.Source)
		src = &v
	}
	q := p.Q
	f, limit, err := clientFilter(&q, src, p.Active, p.Cursor, p.Limit)
	if err != nil {
		return nil, err
	}
	if f.Search.IsZero() {
		return nil, &domain.ClientQueryError{Reason: "нужна строка поиска"}
	}
	if p.RouterId != nil {
		f.RouterID = routerID(*p.RouterId)
	}
	var present *string
	if p.Present != nil {
		v := string(*p.Present)
		present = &v
	}
	if f.Present, err = presentFilter(present); err != nil {
		return nil, err
	}
	hits, err := s.o.Store.ListRouterClients(ctx, f)
	if err != nil {
		return nil, err
	}
	out := gen.RouterClientHitList{Items: make([]gen.RouterClientHit, 0, len(hits))}
	if len(hits) > limit {
		hits = hits[:limit]
		last := hits[limit-1]
		c := domain.ClientCursor{RouterID: last.RouterID, MAC: last.MAC}.Encode()
		out.NextCursor = &c
	}
	for _, h := range hits {
		var id openapi_types.UUID
		_ = id.UnmarshalText([]byte(h.RouterID))
		out.Items = append(out.Items, toClientHit(id, h))
	}
	return newJSON(http.StatusOK, out)
}

// ListRouterNeighbors — соседи роутера из последнего снимка.
func (s *Server) ListRouterNeighbors(ctx context.Context, req gen.ListRouterNeighborsRequestObject) (gen.ListRouterNeighborsResponseObject, error) {
	items, err := s.o.Store.ListRouterNeighbors(ctx, routerID(req.RouterId))
	if err != nil {
		return nil, err
	}
	out := gen.RouterNeighborList{Items: make([]gen.RouterNeighbor, 0, len(items))}
	for _, n := range items {
		out.Items = append(out.Items, gen.RouterNeighbor{Mac: n.MAC, Address: optString(n.Address), Identity: optString(n.Identity),
			Platform: optString(n.Platform), Board: optString(n.Board), Version: optString(n.Version), Interface: optString(n.Interface)})
	}
	return newJSON(http.StatusOK, out)
}

func toClient(c domain.RouterClient) gen.RouterClient {
	sources := c.Sources
	if sources == nil {
		sources = []string{}
	}
	return gen.RouterClient{Mac: c.MAC, LeaseAddress: optString(c.LeaseAddress), ArpAddress: optString(c.ARPAddress),
		IpMismatch: c.IPMismatch, Hostname: optString(c.Hostname), DhcpStatus: optString(c.DHCPStatus), DhcpDynamic: c.DHCPDynamic,
		ArpStatus: optString(c.ARPStatus), Interface: optString(c.Interface), Vid: c.VID, Sources: sources, Active: c.Active,
		LastSeenRouter: optString(c.LastSeenRouter), IsRouterInterface: c.IsRouterIface,
		FirstSeenAt: c.FirstSeenAt.UTC(), LastCollectedAt: c.LastCollectedAt.UTC(), Present: c.Present, GoneAt: formatOptTime(c.GoneAt)}
}

func toClientHit(id openapi_types.UUID, h store.ClientHit) gen.RouterClientHit {
	c := toClient(h.RouterClient)
	return gen.RouterClientHit{Mac: c.Mac, LeaseAddress: c.LeaseAddress, ArpAddress: c.ArpAddress, IpMismatch: c.IpMismatch,
		Hostname: c.Hostname, DhcpStatus: c.DhcpStatus, DhcpDynamic: c.DhcpDynamic, ArpStatus: c.ArpStatus, Interface: c.Interface,
		Vid: c.Vid, Sources: c.Sources, Active: c.Active, LastSeenRouter: c.LastSeenRouter, IsRouterInterface: c.IsRouterInterface,
		FirstSeenAt: c.FirstSeenAt, LastCollectedAt: c.LastCollectedAt, Present: c.Present, GoneAt: c.GoneAt,
		RouterId: id, RouterName: h.RouterName}
}
