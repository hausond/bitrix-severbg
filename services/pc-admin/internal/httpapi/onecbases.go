package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/onecbases"
)

// Базы 1С (шаг 10.17a). Чтение идёт из базы сервиса и по SSH не ходит; по SSH ходят только сбор с одной машины и
// сбор со всех (чтение с машин), они пишутся в аудит без значений. Каталог баз — данные сервиса: правки пишутся в
// аудит с именами полей. Ответственный за машину и имена профилей Windows в ответы этого раздела не входят.

// errFoundBaseNotFound — группы найденных баз с таким ключом нет (404).
var errFoundBaseNotFound = errors.New("найденной базы с таким ключом нет")

func toOnecBasesState(st domain.OneCBasesState) gen.OnecBasesState {
	return gen.OnecBasesState{
		MachineId: st.MachineID, CollectedAt: formatOptTime(st.CollectedAt), AttemptedAt: formatOptTime(st.AttemptedAt),
		Count: st.Count, Truncated: st.Truncated, UserProfilesWithList: st.UserProfilesWithList,
		CommonListsFound: st.CommonListsFound, UnsupportedCommonPaths: st.UnsupportedCommonPaths,
		DroppedSensitiveKeys: st.DroppedSensitiveKeys, ErrorCode: optString(st.ErrorCode),
	}
}

// ListMachineOnecBases — последний сохранённый снимок баз машины; по SSH не ходит.
func (s *Server) ListMachineOnecBases(ctx context.Context, req gen.ListMachineOnecBasesRequestObject) (gen.ListMachineOnecBasesResponseObject, error) {
	if !domain.ValidMachineID(req.MachineId) {
		return nil, &domain.FieldError{Field: "machine_id", Reason: "ожидается UUID"}
	}
	if _, err := s.o.Store.GetMachine(ctx, req.MachineId); err != nil {
		return nil, err
	}
	state, err := s.o.Store.GetOneCBasesState(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	items, err := s.o.Store.ListMachineOneCBases(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	out := gen.OnecMachineBases{State: toOnecBasesState(state), Items: make([]gen.OnecMachineBase, 0, len(items))}
	for _, b := range items {
		out.Items = append(out.Items, gen.OnecMachineBase{
			Source: gen.OnecMachineBaseSource(b.Source), Name: b.Name, Kind: gen.OnecBaseKind(b.Kind), Srvr: b.Srvr, Ref: b.Ref,
			FilePath: b.FilePath, WsUrl: b.WSURL, Folder: b.Folder, Guid: b.GUID, OrderInList: b.OrderInList, App: b.App,
			VersionHint: b.VersionHint, Profiles: b.Profiles,
		})
	}
	return newJSON(http.StatusOK, out)
}

// RefreshMachineOnecBases собирает списки баз 1С одной машины по SSH (чтение).
func (s *Server) RefreshMachineOnecBases(ctx context.Context, req gen.RefreshMachineOnecBasesRequestObject) (gen.RefreshMachineOnecBasesResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if !domain.ValidMachineID(req.MachineId) {
		return nil, &domain.FieldError{Field: "machine_id", Reason: "ожидается UUID"}
	}
	m, err := s.o.Store.GetMachine(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	// Сбор доводится до конца, даже если вызывающий отключился: сроки задают таймауты SSH-клиента.
	state, err := s.o.Remote.CollectOneCBases(context.WithoutCancel(ctx), who(ctx, req.Params.XActor), m)
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusOK, toOnecBasesState(state))
}

// RefreshAllOnecBases запускает сбор баз 1С со всех подходящих машин в фоне.
func (s *Server) RefreshAllOnecBases(ctx context.Context, req gen.RefreshAllOnecBasesRequestObject) (gen.RefreshAllOnecBasesResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	n, err := s.o.Remote.CollectAllOneCBases(who(ctx, req.Params.XActor))
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusAccepted, gen.RefreshStarted{Machines: n})
}

// ListFoundOnecBases — сводка «найденные базы» по сохранённым снимкам; по SSH не ходит.
func (s *Server) ListFoundOnecBases(ctx context.Context, req gen.ListFoundOnecBasesRequestObject) (gen.ListFoundOnecBasesResponseObject, error) {
	p := req.Params
	kind := ""
	if p.Kind != nil {
		kind = string(*p.Kind)
		if !domain.ValidBaseKind(kind) {
			return nil, &domain.FieldError{Field: "kind", Reason: "ожидается server, file, web или other"}
		}
	}
	query, err := domain.OneCBaseQuery(p.Q)
	if err != nil {
		return nil, err
	}
	limit, err := domain.PageLimit(p.Limit)
	if err != nil {
		return nil, err
	}
	offset, err := domain.OffsetCursor(p.Cursor)
	if err != nil {
		return nil, err
	}
	rows, err := s.o.Store.ListAllOneCBases(ctx)
	if err != nil {
		return nil, err
	}
	catalog, err := s.o.Store.ListOneCBaseCatalog(ctx)
	if err != nil {
		return nil, err
	}
	inCatalog := make(map[string]bool, len(catalog))
	for _, c := range catalog {
		inCatalog[c.Key()] = true
	}
	sum, err := s.o.Store.OneCBasesCollectionSummary(ctx)
	if err != nil {
		return nil, err
	}
	page, next := listPage(domain.GroupFoundBases(rows, kind, query), offset, limit)
	out := gen.FoundOnecBaseList{
		NextCursor: next, Items: make([]gen.OnecFoundBase, 0, len(page)),
		Collection: gen.OnecCollection{
			Running: s.o.Remote.OneCBasesRunning(), MachinesTotal: sum.Total, MachinesOk: sum.OK, MachinesError: sum.Error,
			MachinesNoData: max(sum.Total-sum.OK-sum.Error, 0), LastCollectedAt: formatOptTime(sum.LastCollectedAt),
		},
	}
	for _, f := range page {
		item := gen.OnecFoundBase{
			Key: f.Key, Kind: gen.OnecBaseKind(f.Kind), Srvr: f.Srvr, Ref: f.Ref, FilePath: f.FilePath, WsUrl: f.WSURL,
			Machines: f.Machines, ClientServer: f.ClientServer(), InCatalog: f.ClientServer() && inCatalog[f.Key],
			Names: make([]gen.OnecFoundName, 0, len(f.Names)), Sources: make([]gen.OnecFoundBaseSources, 0, len(f.Sources)),
			Guids: append([]string{}, f.GUIDs...),
		}
		for _, n := range f.Names {
			item.Names = append(item.Names, gen.OnecFoundName{Name: n.Name, Machines: n.Machines})
		}
		for _, src := range f.Sources {
			item.Sources = append(item.Sources, gen.OnecFoundBaseSources(src))
		}
		out.Items = append(out.Items, item)
	}
	return newJSON(http.StatusOK, out)
}

// ListFoundOnecBaseMachines — на каких машинах найдена база с ключом key.
func (s *Server) ListFoundOnecBaseMachines(ctx context.Context, req gen.ListFoundOnecBaseMachinesRequestObject) (gen.ListFoundOnecBaseMachinesResponseObject, error) {
	if err := domain.BaseKeyOK(req.Params.Key); err != nil {
		return nil, err
	}
	items, err := s.o.Store.FoundBaseMachines(ctx, req.Params.Key)
	if err != nil {
		return nil, err
	}
	out := gen.FoundOnecBaseMachineList{Items: make([]gen.FoundOnecBaseMachine, 0, len(items))}
	for _, m := range items {
		fm := gen.FoundOnecBaseMachine{Id: m.ID, Name: m.Name, Ip: m.IP, Group: m.Group,
			Sources: make([]gen.FoundOnecBaseMachineSources, 0, len(m.Sources))}
		for _, src := range m.Sources {
			fm.Sources = append(fm.Sources, gen.FoundOnecBaseMachineSources(src))
		}
		out.Items = append(out.Items, fm)
	}
	return newJSON(http.StatusOK, out)
}

func toCatalogItem(c domain.OneCBaseCatalogItem, found int) gen.OnecBaseCatalogItem {
	return gen.OnecBaseCatalogItem{
		Id: c.ID, Name: c.Name, Kind: gen.OnecBaseCatalogItemKind(domain.BaseKindServer), Srvr: c.Srvr, Ref: c.Ref,
		Folder: c.Folder, OrderInList: c.OrderInList, Guid: c.GUID, Enabled: c.Enabled, MachinesFound: found,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt, CreatedBy: c.CreatedBy,
	}
}

// catalogItem собирает запись каталога с числом машин, где такая база найдена сейчас.
func (s *Server) catalogItem(ctx context.Context, c domain.OneCBaseCatalogItem) (gen.OnecBaseCatalogItem, error) {
	counts, err := s.o.Store.OneCBaseMachineCounts(ctx)
	if err != nil {
		return gen.OnecBaseCatalogItem{}, err
	}
	return toCatalogItem(c, counts[c.Key()]), nil
}

// ListOnecBaseCatalog — записи каталога баз.
func (s *Server) ListOnecBaseCatalog(ctx context.Context, _ gen.ListOnecBaseCatalogRequestObject) (gen.ListOnecBaseCatalogResponseObject, error) {
	items, err := s.o.Store.ListOneCBaseCatalog(ctx)
	if err != nil {
		return nil, err
	}
	counts, err := s.o.Store.OneCBaseMachineCounts(ctx)
	if err != nil {
		return nil, err
	}
	out := gen.OnecBaseCatalogList{Items: make([]gen.OnecBaseCatalogItem, 0, len(items)), Limit: domain.MaxOneCBaseCatalog}
	for _, c := range items {
		out.Items = append(out.Items, toCatalogItem(c, counts[c.Key()]))
	}
	return newJSON(http.StatusOK, out)
}

func newCatalogItem(spec domain.OneCBaseSpec, guid, actor string, now time.Time) domain.OneCBaseCatalogItem {
	if guid == "" {
		guid = domain.StableBaseGUID(spec.Srvr, spec.Ref)
	}
	return domain.OneCBaseCatalogItem{
		ID: reqid.New(), Name: spec.Name, Srvr: spec.Srvr, Ref: spec.Ref, Folder: spec.Folder, OrderInList: spec.OrderInList,
		GUID: guid, Enabled: spec.Enabled, CreatedAt: now, UpdatedAt: now, CreatedBy: actor,
	}
}

// CreateOnecBase добавляет базу в каталог вручную.
func (s *Server) CreateOnecBase(ctx context.Context, req gen.CreateOnecBaseRequestObject) (gen.CreateOnecBaseResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	b := req.Body
	if b == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	folder, order, enabled := "", 0, true
	if b.Folder != nil {
		folder = *b.Folder
	}
	if b.OrderInList != nil {
		order = *b.OrderInList
	}
	if b.Enabled != nil {
		enabled = *b.Enabled
	}
	spec, err := domain.NewOneCBaseSpec(b.Name, b.Srvr, b.Ref, folder, order, enabled)
	if err != nil {
		return nil, err
	}
	m := mutation{op: domain.OpCreateOnecBase, key: req.Params.IdempotencyKey, target: "onec_base", body: b,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionOneCBaseCreate, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		return s.createCatalog(ctx, a, spec, "")
	})
}

func (s *Server) createCatalog(ctx context.Context, a domain.AuditRecord, spec domain.OneCBaseSpec, guid string) (jsonResponse, error) {
	c := newCatalogItem(spec, guid, a.Actor, s.o.Now().UTC())
	a.Detail = "id=" + c.ID + " fields=name,srvr,ref,folder,order_in_list,enabled"
	if err := s.o.Store.CreateOneCBaseCatalog(ctx, c, a); err != nil {
		return jsonResponse{}, err
	}
	item, err := s.catalogItem(ctx, c)
	if err != nil {
		return jsonResponse{}, err
	}
	return newJSON(http.StatusCreated, item)
}

// CreateOnecBaseFromFound создаёт запись каталога из найденной клиент-серверной базы.
func (s *Server) CreateOnecBaseFromFound(ctx context.Context, req gen.CreateOnecBaseFromFoundRequestObject) (gen.CreateOnecBaseFromFoundResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	b := req.Body
	if b == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	if err := domain.BaseKeyOK(b.Key); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(b.Key, domain.BaseKindServer+"|") {
		return nil, &domain.FieldError{Field: "key", Reason: "в каталог попадают только клиент-серверные базы"}
	}
	m := mutation{op: domain.OpCreateOnecBaseFromFound, key: req.Params.IdempotencyKey, target: "onec_base", body: b,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionOneCBaseCreate, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		rows, err := s.o.Store.ListAllOneCBases(ctx)
		if err != nil {
			return jsonResponse{}, err
		}
		var found *domain.FoundBase
		for _, g := range domain.GroupFoundBases(rows, domain.BaseKindServer, "") {
			if g.Key == b.Key {
				found = &g
				break
			}
		}
		if found == nil {
			return jsonResponse{}, errFoundBaseNotFound
		}
		name := ""
		switch {
		case b.Name != nil && strings.TrimSpace(*b.Name) != "":
			name = strings.TrimSpace(*b.Name)
		case len(found.Names) > 0:
			name = found.Names[0].Name
		}
		folder := ""
		if b.Folder != nil {
			folder = strings.TrimSpace(*b.Folder)
		}
		spec, err := domain.NewOneCBaseSpec(name, found.Srvr, found.Ref, folder, min(max(found.ServerOrder, 0), 100000), true)
		if err != nil {
			return jsonResponse{}, err
		}
		guid := ""
		if len(found.GUIDs) == 1 {
			guid = found.GUIDs[0]
		}
		return s.createCatalog(ctx, a, spec, guid)
	})
}

// UpdateOnecBase меняет присланные поля записи каталога.
func (s *Server) UpdateOnecBase(ctx context.Context, req gen.UpdateOnecBaseRequestObject) (gen.UpdateOnecBaseResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if !domain.ValidMachineID(req.BaseId) {
		return nil, &domain.FieldError{Field: "base_id", Reason: "ожидается UUID"}
	}
	b := req.Body
	if b == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	patch := domain.OneCBasePatch{Name: b.Name, Srvr: b.Srvr, Ref: b.Ref, Folder: b.Folder, OrderInList: b.OrderInList, Enabled: b.Enabled}
	if err := domain.CheckOneCBasePatch(patch); err != nil {
		return nil, err
	}
	m := mutation{op: domain.OpUpdateOnecBase, key: req.Params.IdempotencyKey, target: req.BaseId, body: b,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionOneCBaseUpdate, Result: domain.ResultOK,
			Detail: "id=" + req.BaseId + " fields=" + strings.Join(patch.Fields(), ",")}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		c, err := s.o.Store.UpdateOneCBaseCatalog(ctx, req.BaseId, patch, s.o.Now().UTC(), a)
		if err != nil {
			return jsonResponse{}, err
		}
		item, err := s.catalogItem(ctx, c)
		if err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, item)
	})
}

// DeleteOnecBase удаляет запись каталога (на машинах и в снимках ничего не меняется).
func (s *Server) DeleteOnecBase(ctx context.Context, req gen.DeleteOnecBaseRequestObject) (gen.DeleteOnecBaseResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if !domain.ValidMachineID(req.BaseId) {
		return nil, &domain.FieldError{Field: "base_id", Reason: "ожидается UUID"}
	}
	m := mutation{op: domain.OpDeleteOnecBase, key: req.Params.IdempotencyKey, target: req.BaseId, body: struct{}{},
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionOneCBaseDelete, Result: domain.ResultOK,
			Detail: "id=" + req.BaseId}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		if err := s.o.Store.DeleteOneCBaseCatalog(ctx, req.BaseId, s.o.Now().UTC(), a); err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusNoContent, nil)
	})
}

// VerifyMachineOnecBases читает по SSH факты об общем списке баз 1С на машине (чтение).
func (s *Server) VerifyMachineOnecBases(ctx context.Context, req gen.VerifyMachineOnecBasesRequestObject) (gen.VerifyMachineOnecBasesResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if !domain.ValidMachineID(req.MachineId) {
		return nil, &domain.FieldError{Field: "machine_id", Reason: "ожидается UUID"}
	}
	m, err := s.o.Store.GetMachine(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	bs, err := s.bases()
	if err != nil {
		return nil, err
	}
	out, err := bs.Verify(context.WithoutCancel(ctx), who(ctx, req.Params.XActor), m)
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusOK, toOnecBasesVerify(m.ID, s.o.Now(), out))
}

func toOnecBasesVerify(machineID string, at time.Time, vo onecbases.VerifyOutcome) gen.OnecBasesVerify {
	res := vo.Result
	out := gen.OnecBasesVerify{
		MachineId: machineID, CheckedAt: at.UTC(), Reachable: res.Code == "", ErrorCode: optString(res.Code),
		Match: vo.Match, DeployState: gen.OnecBasesDeployState(vo.State),
		Confs: make([]gen.OnecBasesVerifyConf, 0, len(res.Facts.Confs)),
		List: gen.OnecBasesVerifyList{
			Exists: res.Facts.List.Exists, Readable: res.Facts.List.Readable, Size: int(res.Facts.List.Size),
			Sha256: res.Facts.List.SHA256, Encoding: res.Facts.List.Encoding, UsersCanRead: res.Facts.List.UsersCanRead,
		},
	}
	for _, c := range res.Facts.Confs {
		out.Confs = append(out.Confs, gen.OnecBasesVerifyConf{
			Arch: gen.OnecBasesVerifyConfArch(c.Arch), RootExists: c.RootExists, ConfExists: c.ConfExists,
			PlatformVersions: c.PlatformVersions, CfgExists: c.CfgExists, CfgReadable: c.CfgReadable, CfgSize: int(c.CfgSize),
			CfgSha256: c.CfgSHA256, CfgEncoding: c.CfgEncoding, CfgEol: c.CfgEOL, CfgKeys: c.CfgKeys,
			CommonInfoBases: c.CommonInfoBases, CommonInfoBasesLines: c.CommonInfoBasesLn,
		})
	}
	return out
}
