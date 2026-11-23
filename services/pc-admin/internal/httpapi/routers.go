package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/routers"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Routers — проверка связи с роутерами MikroTik (реализация — routers.Service).
type Routers interface {
	Check(ctx context.Context, who routers.Who, id string) (routers.Result, error)
	StartBatch(ctx context.Context, who routers.Who, ids []string) (routers.BatchAccepted, error)
	BatchStatus() routers.BatchStatus
	// Сбор устройств (шаг 10.18b).
	Collect(ctx context.Context, who routers.Who, id string) (routers.CollectOutcome, error)
	StartCollectBatch(ctx context.Context, who routers.Who, ids []string) (routers.BatchAccepted, error)
	CollectBatchStatus() routers.BatchStatus
	// Данные роутера как в Winbox, только чтение (шаг 10.19a).
	Refresh(ctx context.Context, who routers.Who, id string) (routers.CollectOutcome, error)
	StartRefreshBatch(ctx context.Context, who routers.Who, ids []string) (routers.BatchAccepted, error)
	RefreshBatchStatus() routers.BatchStatus
	SnapshotConfig(ctx context.Context, who routers.Who, id, reason string) (routers.ConfigOutcome, error)
	ViewLog(ctx context.Context, who routers.Who, id string, req domain.LogRequest) (routers.LogOutcome, error)
	// OwnedNAT — свои правила проброса (метка pcadmin:): выбор действия без номеров объектов.
	OwnedNAT(ctx context.Context, who routers.Who, id string) (routers.OwnedNATOutcome, error)
	// OwnedFilter — свои правила firewall filter (шаг 10.20).
	OwnedFilter(ctx context.Context, who routers.Who, id string) (routers.FilterOutcome, error)
	// AddressEntries — записи адресного списка по имени (шаг 10.20).
	AddressEntries(ctx context.Context, who routers.Who, id, list string) (routers.AddressListOutcome, error)
}

// disabledRouters — проверка роутеров не подключена: реестр работает, проверки отвечают 501.
type disabledRouters struct{}

func (disabledRouters) Check(context.Context, routers.Who, string) (routers.Result, error) {
	return routers.Result{}, notImplemented("проверка роутеров не подключена")
}

func (disabledRouters) StartBatch(context.Context, routers.Who, []string) (routers.BatchAccepted, error) {
	return routers.BatchAccepted{}, notImplemented("проверка роутеров не подключена")
}

func (disabledRouters) BatchStatus() routers.BatchStatus { return routers.BatchStatus{} }

func (disabledRouters) Collect(context.Context, routers.Who, string) (routers.CollectOutcome, error) {
	return routers.CollectOutcome{}, notImplemented("сбор с роутеров не подключён")
}

func (disabledRouters) StartCollectBatch(context.Context, routers.Who, []string) (routers.BatchAccepted, error) {
	return routers.BatchAccepted{}, notImplemented("сбор с роутеров не подключён")
}

func (disabledRouters) CollectBatchStatus() routers.BatchStatus { return routers.BatchStatus{} }

func (disabledRouters) Refresh(context.Context, routers.Who, string) (routers.CollectOutcome, error) {
	return routers.CollectOutcome{}, notImplemented("обновление данных роутеров не подключено")
}

func (disabledRouters) StartRefreshBatch(context.Context, routers.Who, []string) (routers.BatchAccepted, error) {
	return routers.BatchAccepted{}, notImplemented("обновление данных роутеров не подключено")
}

func (disabledRouters) RefreshBatchStatus() routers.BatchStatus { return routers.BatchStatus{} }

func (disabledRouters) SnapshotConfig(context.Context, routers.Who, string, string) (routers.ConfigOutcome, error) {
	return routers.ConfigOutcome{}, notImplemented("снятие конфигурации роутеров не подключено")
}

func (disabledRouters) ViewLog(context.Context, routers.Who, string, domain.LogRequest) (routers.LogOutcome, error) {
	return routers.LogOutcome{}, notImplemented("чтение журнала роутеров не подключено")
}

func (disabledRouters) OwnedNAT(context.Context, routers.Who, string) (routers.OwnedNATOutcome, error) {
	return routers.OwnedNATOutcome{}, notImplemented("чтение правил NAT роутеров не подключено")
}

func (disabledRouters) OwnedFilter(context.Context, routers.Who, string) (routers.FilterOutcome, error) {
	return routers.FilterOutcome{}, notImplemented("чтение правил filter роутеров не подключено")
}

func (disabledRouters) AddressEntries(context.Context, routers.Who, string, string) (routers.AddressListOutcome, error) {
	return routers.AddressListOutcome{}, notImplemented("чтение адресных списков роутеров не подключено")
}

// defaultRouterCheckTimeout — срок одной проверки роутера вместе с очередью: сеанс SSH до 30 с, запас на ожидание
// общего предела параллельности.
const defaultRouterCheckTimeout = 90 * time.Second

// maxRouterQuery — предел длины подстроки поиска.
const maxRouterQuery = domain.MaxRouterNameLen

// secretsNotConfiguredError — у сервиса нет ключа шифрования, а запрос требует сохранить пароль (503).
type secretsNotConfiguredError struct{}

func (secretsNotConfiguredError) Error() string {
	return "ключ шифрования паролей не задан (PC_ADMIN_SECRET_KEY)"
}

// routerErr переводит ошибки хранилища, которым у роутеров отвечает свой код, в ошибки HTTP-слоя.
func routerErr(err error) error {
	if errors.Is(err, store.ErrSecretsDisabled) {
		return secretsNotConfiguredError{}
	}
	return err
}

func (s *Server) routerDefaultUser() string {
	if s.o.RouterDefaultUser == "" {
		return "admin"
	}
	return s.o.RouterDefaultUser
}

// routerID проверяет id из пути.
func routerID(id openapi_types.UUID) string { return id.String() }

func routerWho(a domain.AuditRecord) routers.Who {
	return routers.Who{Actor: a.Actor, Caller: a.Caller, RequestID: a.RequestID}
}

// passwordShape — вид пароля для отпечатка запроса под ключом идемпотентности: сам пароль в отпечаток (и в базу)
// не попадает, только признак и длина.
type passwordShape struct {
	Set bool `json:"set"`
	Len int  `json:"len"`
}

func shapeOf(p *string) passwordShape {
	if p == nil {
		return passwordShape{}
	}
	return passwordShape{Set: true, Len: len([]rune(*p))}
}

// ListRouters — страница списка роутеров по возрастанию id.
func (s *Server) ListRouters(ctx context.Context, req gen.ListRoutersRequestObject) (gen.ListRoutersResponseObject, error) {
	limit, err := domain.PageLimit(req.Params.Limit)
	if err != nil {
		return nil, err
	}
	after, err := domain.MachineCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	f := store.RouterFilter{AfterID: after, Limit: limit + 1}
	if st := req.Params.State; st != nil {
		switch *st {
		case domain.RouterUnchecked, domain.RouterOK, domain.RouterUnreachable, domain.RouterPaused, domain.RouterNoPass:
			f.State = *st
		default:
			return nil, &domain.FieldError{Field: "state", Reason: "неизвестное состояние"}
		}
	}
	if q := req.Params.Q; q != nil {
		if len([]rune(*q)) > maxRouterQuery {
			return nil, &domain.FieldError{Field: "q", Reason: "слишком длинная строка поиска"}
		}
		f.Query = *q
	}
	items, err := s.o.Store.ListRouters(ctx, f)
	if err != nil {
		return nil, err
	}
	out := gen.RouterList{Items: make([]gen.Router, 0, len(items))}
	if len(items) > limit {
		items = items[:limit]
		last := items[limit-1].ID
		out.NextCursor = &last
	}
	for _, r := range items {
		out.Items = append(out.Items, toRouter(r))
	}
	return newJSON(http.StatusOK, out)
}

// GetRouter — роутер по id.
func (s *Server) GetRouter(ctx context.Context, req gen.GetRouterRequestObject) (gen.GetRouterResponseObject, error) {
	r, err := s.o.Store.GetRouter(ctx, routerID(req.RouterId))
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusOK, toRouter(r))
}

// CreateRouter добавляет роутер в реестр. К роутеру ничего не отправляется.
func (s *Server) CreateRouter(ctx context.Context, req gen.CreateRouterRequestObject) (gen.CreateRouterResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	b := req.Body
	if b == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	port, user := 0, ""
	if b.Port != nil {
		port = *b.Port
		if port == 0 {
			return nil, &domain.FieldError{Field: "port", Reason: "ожидается число от 1 до 65535"}
		}
	}
	if b.Username != nil {
		user = *b.Username
	}
	var pw domain.Secret
	if b.Password != nil {
		pw = domain.Secret(*b.Password)
	}
	spec, err := domain.NewRouterSpec(b.Name, b.Host, port, user, s.routerDefaultUser(), pw)
	if err != nil {
		return nil, err
	}
	// Пароль в отпечаток запроса не входит (см. passwordShape).
	fp := struct {
		Name, Host, Username string
		Port                 int
		Password             passwordShape
	}{spec.Name, spec.Host, spec.Username, spec.Port, shapeOf(b.Password)}
	m := mutation{op: domain.OpCreateRouter, key: req.Params.IdempotencyKey, target: spec.Host + ":" + strconv.Itoa(spec.Port), body: fp,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterCreate, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		now := s.o.Now().UTC()
		r := domain.Router{ID: reqid.New(), Name: spec.Name, Host: spec.Host, Port: spec.Port, Username: spec.Username,
			CreatedAt: now, UpdatedAt: now}
		if err := s.o.Store.CreateRouter(ctx, r, spec.Password, auditFor(a, r.ID)); err != nil {
			return jsonResponse{}, routerErr(err)
		}
		stored, err := s.o.Store.GetRouter(ctx, r.ID)
		if err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusCreated, toRouter(stored))
	})
}

// auditFor — запись аудита про роутер: в журнал идёт только id роутера.
func auditFor(a domain.AuditRecord, id string) domain.AuditRecord {
	a.MachineID = id
	return a
}

// UpdateRouter меняет название, адрес, порт и флаг устаревших алгоритмов SSH.
func (s *Server) UpdateRouter(ctx context.Context, req gen.UpdateRouterRequestObject) (gen.UpdateRouterResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	patch, err := domain.NormalizeRouterPatch(domain.RouterPatch{Name: req.Body.Name, Host: req.Body.Host,
		Port: req.Body.Port, LegacySSH: req.Body.LegacySsh, ReadOnly: req.Body.ReadOnly, PollEnabled: req.Body.PollEnabled})
	if err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	action := domain.ActionRouterUpdate
	if patch.OnlyPollEnabled() {
		// Правка одного переключателя опроса — отдельное действие аудита.
		action = domain.ActionRouterPollDisable
		if *patch.PollEnabled {
			action = domain.ActionRouterPollEnable
		}
	}
	m := mutation{op: domain.OpUpdateRouter, key: req.Params.IdempotencyKey, target: id, body: patch,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: action, MachineID: id,
			Result: domain.ResultOK, Detail: routerPatchedFields(patch)}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		if patch.PollEnabled != nil && *patch.PollEnabled {
			cur, err := s.o.Store.GetRouter(ctx, id)
			if err != nil {
				return jsonResponse{}, err
			}
			if !cur.PasswordSet && cur.Access == nil {
				return jsonResponse{}, routers.ErrNoPassword
			}
		}
		updated, err := s.o.Store.UpdateRouter(ctx, id, patch, s.o.Now(), a)
		if err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, toRouter(updated))
	})
}

// routerPatchedFields — имена изменённых полей для аудита (значения в журнал не попадают).
func routerPatchedFields(p domain.RouterPatch) string {
	out := "поля:"
	for _, f := range []struct {
		set  bool
		name string
	}{{p.Name != nil, "name"}, {p.Host != nil, "host"}, {p.Port != nil, "port"}, {p.LegacySSH != nil, "legacy_ssh"}} {
		if f.set {
			out += " " + f.name
		}
	}
	if p.ReadOnly != nil {
		// Значение — не секрет, а смена защиты записи: нужна в журнале.
		out += " read_only=" + strconv.FormatBool(*p.ReadOnly)
	}
	if p.PollEnabled != nil {
		out += " poll_enabled=" + strconv.FormatBool(*p.PollEnabled)
	}
	return out
}

// DeleteRouter удаляет роутер из реестра (на самом роутере ничего не меняется).
func (s *Server) DeleteRouter(ctx context.Context, req gen.DeleteRouterRequestObject) (gen.DeleteRouterResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	m := mutation{op: domain.OpDeleteRouter, key: req.Params.IdempotencyKey, target: id, body: struct{}{},
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterDelete, MachineID: id, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		if err := s.o.Store.DeleteRouter(ctx, id, s.o.Now(), a); err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusNoContent, nil)
	})
}

// PutRouterCredentials задаёт логин и пароль роутера. Пароль только на запись. К роутеру ничего не отправляется.
func (s *Server) PutRouterCredentials(ctx context.Context, req gen.PutRouterCredentialsRequestObject) (gen.PutRouterCredentialsResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	b := req.Body
	if b == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	var user *string
	if b.Username != nil {
		if err := domain.CheckRouterUser("username", *b.Username); err != nil {
			return nil, err
		}
		v := *b.Username
		user = &v
	}
	var pw *domain.Secret
	if b.Password != nil {
		if err := domain.CheckPassword("password", *b.Password); err != nil {
			return nil, err
		}
		v := domain.Secret(*b.Password)
		pw = &v
	}
	if user == nil && pw == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нужен логин или пароль"}
	}
	id := routerID(req.RouterId)
	fp := struct {
		Username *string
		Password passwordShape
	}{user, shapeOf(b.Password)}
	m := mutation{op: domain.OpPutRouterCredentials, key: req.Params.IdempotencyKey, target: id, body: fp,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterCredentials, MachineID: id,
			Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		updated, err := s.o.Store.SetRouterCredentials(ctx, id, user, pw, s.o.Now(), a)
		if err != nil {
			return jsonResponse{}, routerErr(err)
		}
		return newJSON(http.StatusOK, toRouter(updated))
	})
}

// AcceptRouterHostKey принимает новый отпечаток ключа роутера, предъявленный при проверке.
func (s *Server) AcceptRouterHostKey(ctx context.Context, req gen.AcceptRouterHostKeyRequestObject) (gen.AcceptRouterHostKeyResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	fingerprint := req.Body.Fingerprint
	if err := domain.CheckFingerprint("fingerprint", fingerprint); err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	m := mutation{op: domain.OpAcceptRouterHostKey, key: req.Params.IdempotencyKey, target: id, body: req.Body,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterHostKeyAccept, MachineID: id,
			Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		updated, err := s.o.Store.AcceptRouterHostKey(ctx, id, fingerprint, s.o.Now(), a)
		if err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, toRouter(updated))
	})
}

// CheckRouter проверяет связь с роутером: один вход и команды чтения.
func (s *Server) CheckRouter(ctx context.Context, req gen.CheckRouterRequestObject) (gen.CheckRouterResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	timeout := s.o.RouterCheckTimeout
	if timeout <= 0 {
		timeout = defaultRouterCheckTimeout
	}
	m := mutation{op: domain.OpCheckRouter, key: req.Params.IdempotencyKey, target: id, body: struct{}{}, timeout: timeout,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterCheck, MachineID: id, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		res, err := s.o.Routers.Check(ctx, routerWho(a), id)
		if err != nil {
			var timeoutErr *routers.TimeoutError
			var secretsErr *routers.SecretsError
			if errors.As(err, &timeoutErr) || errors.As(err, &secretsErr) {
				// Итог проверки сервис уже записал в базу и аудит.
				return jsonResponse{}, &remote.AuditedError{Err: err}
			}
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, toCheckResult(res))
	})
}

// CheckRoutersBatch принимает пачку проверок и запускает её в фоне (роутеры — по одному).
func (s *Server) CheckRoutersBatch(ctx context.Context, req gen.CheckRoutersBatchRequestObject) (gen.CheckRoutersBatchResponseObject, error) {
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
	m := mutation{op: domain.OpCheckRoutersBatch, key: req.Params.IdempotencyKey, target: "batch", body: ids,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterCheckBulk, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		acc, err := s.o.Routers.StartBatch(ctx, routerWho(a), ids)
		if err != nil {
			return jsonResponse{}, err
		}
		a.Detail = "принято: " + strconv.Itoa(acc.Accepted) + ", пропущено: " +
			strconv.Itoa(acc.SkippedPaused+acc.SkippedNoPassword+acc.SkippedTooSoon)
		if err := s.o.Store.AppendAudit(ctx, a, s.o.Now()); err != nil {
			s.log.ErrorContext(ctx, "запуск пачки проверок роутеров не записан в аудит", "err", err.Error())
		}
		return newJSON(http.StatusAccepted, gen.RouterBatchAccepted{Accepted: acc.Accepted,
			SkippedPaused: acc.SkippedPaused, SkippedNoPassword: acc.SkippedNoPassword, SkippedTooSoon: acc.SkippedTooSoon})
	})
}

// GetRoutersCheckBatch — состояние последней пачки проверок.
func (s *Server) GetRoutersCheckBatch(_ context.Context, _ gen.GetRoutersCheckBatchRequestObject) (gen.GetRoutersCheckBatchResponseObject, error) {
	return newJSON(http.StatusOK, toBatchStatus(s.o.Routers.BatchStatus()))
}

// ImportRouters добавляет роутеры из CSV (адрес, название, пароль, логин). Значений из файла в ответе нет — только
// номера строк и коды.
func (s *Server) ImportRouters(ctx context.Context, req gen.ImportRoutersRequestObject) (gen.ImportRoutersResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	raw, err := io.ReadAll(io.LimitReader(req.Body, domain.MaxRouterImportBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > domain.MaxRouterImportBytes {
		return nil, errImportTooLarge
	}
	rows, issues, total, err := domain.ParseRoutersCSV(raw)
	if err != nil {
		return nil, err
	}
	dryRun := req.Params.DryRun != nil && *req.Params.DryRun
	update := req.Params.Update != nil && *req.Params.Update
	// Без ключа шифрования пароли сохранить нельзя: отказ до любых записей. Пробный прогон ключа не требует.
	if !dryRun && !s.o.Store.SecretsEnabled() {
		for _, r := range rows {
			if domain.UsablePassword(r.Password) {
				return nil, secretsNotConfiguredError{}
			}
		}
	}
	// Пароли в отпечаток запроса не входят: только их длина.
	type shape struct {
		Line                 int
		Name, Host, Username string
		Port, PasswordLen    int
	}
	fp := make([]shape, 0, len(rows))
	for _, r := range rows {
		fp = append(fp, shape{r.Line, r.Name, r.Host, r.Username, r.Port, len([]rune(r.Password.Reveal()))})
	}
	m := mutation{op: domain.OpImportRouters, key: req.Params.IdempotencyKey,
		target: strconv.FormatBool(dryRun) + strconv.FormatBool(update), body: fp,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterImport, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		now := s.o.Now().UTC()
		out, err := s.o.Store.ImportRouters(ctx, rows, s.routerDefaultUser(), dryRun, update, now, reqid.New,
			func(o domain.RouterImportOutcome) domain.AuditRecord {
				a.Detail = "добавлено: " + strconv.Itoa(o.Created) + ", обновлено: " + strconv.Itoa(o.Updated) +
					", пропущено: " + strconv.Itoa(o.Skipped)
				return a
			})
		if err != nil {
			return jsonResponse{}, routerErr(err)
		}
		res := gen.RouterImportResult{DryRun: dryRun, Rows: total, Created: out.Created, Updated: out.Updated,
			Skipped: out.Skipped, Errors: make([]gen.RouterImportError, 0, len(issues))}
		for _, i := range issues {
			e := gen.RouterImportError{Line: i.Line, Code: i.Code}
			if i.Reason != "" {
				reason := i.Reason
				e.Reason = &reason
			}
			res.Errors = append(res.Errors, e)
		}
		return newJSON(http.StatusOK, res)
	})
}

// Значения признака пароля в ответе (контракт: none | set).
const (
	pwStateNone = "none"
	pwStateSet  = "set"
)

// toRouter переводит роутер в модель контракта. Пароля нет ни в роутере, ни в ответе: только признак.
func toRouter(r domain.Router) gen.Router {
	var id openapi_types.UUID
	_ = id.UnmarshalText([]byte(r.ID))
	out := gen.Router{
		Id: id, Name: r.Name, Host: r.Host, Port: r.Port, Username: r.Username, LegacySsh: r.LegacySSH,
		PasswordState: pwStateNone, State: r.State,
		CredentialsUpdatedAt: formatOptTime(r.CredentialsUpdatedAt),
		HostKeyFingerprint:   optString(r.HostKeyFingerprint), HostKeyPending: optString(r.HostKeyPending),
		PausedReason:  optString(r.PausedReason),
		LastAttemptAt: formatOptTime(r.LastAttemptAt), LastOkAt: formatOptTime(r.LastOKAt),
		LastErrorCode: optString(r.LastErrorCode), LastErrorDetail: optString(r.LastErrorDetail),
		Identity: optString(r.Identity), BoardName: optString(r.BoardName), Model: optString(r.Model),
		RosVersion: optString(r.ROSVersion),
		CreatedAt:  r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
		ClientsCount: r.ClientsCount, ActiveClientsCount: r.ActiveClientsCount, NeighborsCount: r.NeighborsCount,
		LastCollectedAt: formatOptTime(r.LastCollectedAt), CollectResult: optString(r.CollectResult),
		PollEnabled: r.PollEnabled, LastPolledAt: formatOptTime(r.LastPolledAt), NextDueAt: formatOptTime(r.NextDueAt),
		PollErrorCode: optString(r.PollErrorCode),
	}
	if r.PasswordSet {
		out.PasswordState = pwStateSet
	}
	out.ReadOnly = r.ReadOnly
	out.AccessMode, out.RestrictSsh = domain.AuthPwd, domain.RestrictNone
	if a := r.Access; a != nil {
		out.AccessMode = domain.AuthKey
		out.AccessFingerprint = optString(a.Fingerprint)
		if a.RestrictState != "" {
			out.RestrictSsh = a.RestrictState
		}
		out.RestrictUntil = formatOptTime(a.RestrictUntil)
	}
	if r.UptimeSeconds != nil {
		u := int(*r.UptimeSeconds)
		out.UptimeSeconds = &u
	}
	return out
}

func toCheckResult(res routers.Result) gen.RouterCheckResult {
	o := res.Outcome
	out := gen.RouterCheckResult{Outcome: "failed", State: res.Router.State,
		ErrorCode: optString(o.ErrorCode), ErrorDetail: optString(o.ErrorDetail),
		Identity: optString(res.Router.Identity), Model: optString(res.Router.Model),
		RosVersion: optString(res.Router.ROSVersion)}
	if o.OK {
		out.Outcome = "ok"
	}
	// Отпечаток показываем, когда он важен администратору: запомнен этой проверкой или не совпал с запомненным.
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
