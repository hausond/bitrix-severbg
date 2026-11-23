package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/routers"
)

// Запись на роутеры (шаг 10.19b/c). Порядок и защиты — в routers.Service (write.go). Здесь — разбор запроса,
// идемпотентность, перевод итога и ошибок в ответы.

// RouterWriter — действия записи на роутеры (реализация — routers.Service).
type RouterWriter interface {
	DHCPLease(ctx context.Context, who routers.Who, id string, req domain.DHCPLeaseRequest) (routers.WriteOutcome, error)
	SetClientComment(ctx context.Context, who routers.Who, id string, req domain.ClientCommentRequest) (routers.WriteOutcome, error)
	NATForward(ctx context.Context, who routers.Who, id string, req domain.NATForwardRequest) (routers.WriteOutcome, error)
	DisableServices(ctx context.Context, who routers.Who, id string, req domain.DisableServicesRequest) (routers.WriteOutcome, error)
	// Firewall filter и адресные списки (шаг 10.20).
	FilterRule(ctx context.Context, who routers.Who, id string, req domain.FilterRuleRequest) (routers.WriteOutcome, error)
	AddressEntry(ctx context.Context, who routers.Who, id string, req domain.AddrEntryRequest) (routers.WriteOutcome, error)
	InstallAccess(ctx context.Context, who routers.Who, id string) (routers.WriteOutcome, error)
	RestrictSSH(ctx context.Context, who routers.Who, id, confirm string, dryRun bool) (routers.WriteOutcome, error)
	ConfirmRestrictSSH(ctx context.Context, who routers.Who, id string) (routers.WriteOutcome, error)
	StartInstallBatch(ctx context.Context, who routers.Who, ids []string) (routers.BatchAccepted, error)
	InstallBatchStatus() routers.BatchStatus
}

// disabledRouterWriter — запись на роутеры не подключена: чтение работает, запись отвечает 501.
type disabledRouterWriter struct{}

func (disabledRouterWriter) DHCPLease(context.Context, routers.Who, string, domain.DHCPLeaseRequest) (routers.WriteOutcome, error) {
	return routers.WriteOutcome{}, routers.ErrWriteDisabled
}

func (disabledRouterWriter) SetClientComment(context.Context, routers.Who, string, domain.ClientCommentRequest) (routers.WriteOutcome, error) {
	return routers.WriteOutcome{}, routers.ErrWriteDisabled
}

func (disabledRouterWriter) NATForward(context.Context, routers.Who, string, domain.NATForwardRequest) (routers.WriteOutcome, error) {
	return routers.WriteOutcome{}, routers.ErrWriteDisabled
}

func (disabledRouterWriter) DisableServices(context.Context, routers.Who, string, domain.DisableServicesRequest) (routers.WriteOutcome, error) {
	return routers.WriteOutcome{}, routers.ErrWriteDisabled
}

func (disabledRouterWriter) FilterRule(context.Context, routers.Who, string, domain.FilterRuleRequest) (routers.WriteOutcome, error) {
	return routers.WriteOutcome{}, routers.ErrWriteDisabled
}

func (disabledRouterWriter) AddressEntry(context.Context, routers.Who, string, domain.AddrEntryRequest) (routers.WriteOutcome, error) {
	return routers.WriteOutcome{}, routers.ErrWriteDisabled
}

func (disabledRouterWriter) InstallAccess(context.Context, routers.Who, string) (routers.WriteOutcome, error) {
	return routers.WriteOutcome{}, routers.ErrWriteDisabled
}

func (disabledRouterWriter) RestrictSSH(context.Context, routers.Who, string, string, bool) (routers.WriteOutcome, error) {
	return routers.WriteOutcome{}, routers.ErrWriteDisabled
}

func (disabledRouterWriter) ConfirmRestrictSSH(context.Context, routers.Who, string) (routers.WriteOutcome, error) {
	return routers.WriteOutcome{}, routers.ErrWriteDisabled
}

func (disabledRouterWriter) StartInstallBatch(context.Context, routers.Who, []string) (routers.BatchAccepted, error) {
	return routers.BatchAccepted{}, routers.ErrWriteDisabled
}

func (disabledRouterWriter) InstallBatchStatus() routers.BatchStatus { return routers.BatchStatus{} }

// defaultRouterWriteTimeout — срок одного действия записи вместе с очередью: до трёх сеансов SSH (запись, проверка
// входа по ключу, откат) плюс ожидание предела параллельности.
const defaultRouterWriteTimeout = 240 * time.Second

func (s *Server) routerWriteTimeout() time.Duration {
	if s.o.RouterRefreshTimeout > 0 {
		return s.o.RouterRefreshTimeout
	}
	return defaultRouterWriteTimeout
}

// routerWriteErr оборачивает ошибки записи, итог которых сервис уже записал в аудит сам (отказ защиты записи,
// отказ в ходе сеанса, снимок, проверка, обрыв, итог подключения). Обрыв после отправки команды оборачивается в
// remote.OutcomeUnknownError: ключ идемпотентности сохраняется с ответом 504, слепого повтора нет.
func routerWriteErr(err error) error {
	var (
		timeoutErr *routers.TimeoutError
		secretsErr *routers.SecretsError
		guard      *domain.GuardError
		ref        *domain.WriteRefusal
		snap       *routeros.SnapshotError
		ver        *routeros.VerifyError
		unk        *routeros.UnknownOutcomeError
		av         *routers.AccessVerifyError
		rv         *routers.RestrictVerifyError
		re         *routeros.Error
		maint      *domain.MaintRefusal
		fetch      *routeros.FetchError
		fwUnconf   *routeros.FirmwareUnconfirmedError
	)
	switch {
	case err == nil:
		return nil
	case errors.As(err, &unk):
		return &remote.AuditedError{Err: &remote.OutcomeUnknownError{Err: err}}
	case errors.As(err, &ref):
		if ref.Audited {
			return &remote.AuditedError{Err: err}
		}
		return err
	case errors.As(err, &maint):
		if maint.Audited {
			return &remote.AuditedError{Err: err}
		}
		return err
	case errors.As(err, &fetch), errors.As(err, &fwUnconf):
		return &remote.AuditedError{Err: err}
	case errors.As(err, &guard), errors.As(err, &snap), errors.As(err, &ver), errors.As(err, &av), errors.As(err, &rv),
		errors.As(err, &timeoutErr), errors.As(err, &secretsErr), errors.As(err, &re):
		return &remote.AuditedError{Err: err}
	}
	return err
}

// toWriteResult — итог действия записи в модель контракта.
func toWriteResult(o routers.WriteOutcome) gen.RouterWriteResult {
	out := gen.RouterWriteResult{Status: o.Status, Router: toRouter(o.Router),
		ObjectId: optString(o.ObjectID), KeyType: optString(o.KeyType), Fingerprint: optString(o.Fingerprint),
		PriorSshAddress: optString(o.PriorSSHAddress)}
	if len(o.Items) > 0 {
		items := o.Items
		out.Items = &items
	}
	if o.KeyType != "" {
		erased := o.PasswordErased
		out.PasswordErased = &erased
	}
	if o.RestrictUntil != nil {
		u := o.RestrictUntil.UTC()
		out.RestrictUntil = &u
	}
	return out
}

func boolOr(p *bool) bool { return p != nil && *p }

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// runRouterWrite выполняет действие записи под ключом идемпотентности. В аудит и журнал значения запроса (адреса,
// MAC, порты, имена) не попадают.
func (s *Server) runRouterWrite(ctx context.Context, m mutation, call func(ctx context.Context, who routers.Who) (routers.WriteOutcome, error)) (jsonResponse, error) {
	m.timeout = s.routerWriteTimeout()
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		out, err := call(ctx, routerWho(a))
		if err != nil {
			return jsonResponse{}, routerWriteErr(err)
		}
		return newJSON(http.StatusOK, toWriteResult(out))
	})
}

// RouterDhcpLease — действие над арендой DHCP роутера.
func (s *Server) RouterDhcpLease(ctx context.Context, req gen.RouterDhcpLeaseRequestObject) (gen.RouterDhcpLeaseResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	lr := domain.DHCPLeaseRequest{Action: req.Body.Action, Address: deref(req.Body.Address),
		MAC: deref(req.Body.MacAddress), Server: deref(req.Body.Server), DryRun: boolOr(req.Body.DryRun)}
	checked, err := lr.Validate()
	if err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	m := mutation{op: domain.OpRouterDHCPLease, key: req.Params.IdempotencyKey, target: id, body: checked,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterDHCPLease, MachineID: id, Result: domain.ResultOK}}
	return s.runRouterWrite(ctx, m, func(ctx context.Context, who routers.Who) (routers.WriteOutcome, error) {
		return s.o.RouterWrite.DHCPLease(ctx, who, id, checked)
	})
}

// RouterClientComment — смена названия устройства (comment аренды DHCP). Защита записи на него не распространяется.
func (s *Server) RouterClientComment(ctx context.Context, req gen.RouterClientCommentRequestObject) (gen.RouterClientCommentResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	cr := domain.ClientCommentRequest{MAC: req.Body.Mac, Comment: req.Body.Comment, DryRun: boolOr(req.Body.DryRun)}
	checked, err := cr.Validate()
	if err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	m := mutation{op: domain.OpRouterClientComment, key: req.Params.IdempotencyKey, target: id, body: checked,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterClientComment, MachineID: id, Result: domain.ResultOK}}
	return s.runRouterWrite(ctx, m, func(ctx context.Context, who routers.Who) (routers.WriteOutcome, error) {
		return s.o.RouterWrite.SetClientComment(ctx, who, id, checked)
	})
}

// RouterNatForward — проброс порта на роутере.
func (s *Server) RouterNatForward(ctx context.Context, req gen.RouterNatForwardRequestObject) (gen.RouterNatForwardResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	nr := domain.NATForwardRequest{Action: req.Body.Action, RuleLabel: deref(req.Body.Label), Protocol: deref(req.Body.Protocol),
		ToAddress: deref(req.Body.ToAddress), InInterface: deref(req.Body.InInterface), DryRun: boolOr(req.Body.DryRun)}
	if req.Body.ToPort != nil {
		nr.ToPort = *req.Body.ToPort
	}
	if dp := deref(req.Body.DstPort); dp != "" {
		from, to, err := domain.ParsePortRange("dst_port", dp)
		if err != nil {
			return nil, err
		}
		nr.DstPortFrom, nr.DstPortTo = from, to
	}
	id := routerID(req.RouterId)
	// Полная проверка (в т. ч. защищённые порты, среди которых порт SSH роутера) — в сервисе; здесь тело нужно
	// только для отпечатка запроса под ключом идемпотентности.
	m := mutation{op: domain.OpRouterNATForward, key: req.Params.IdempotencyKey, target: id, body: nr,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterNATForward, MachineID: id, Result: domain.ResultOK}}
	return s.runRouterWrite(ctx, m, func(ctx context.Context, who routers.Who) (routers.WriteOutcome, error) {
		return s.o.RouterWrite.NATForward(ctx, who, id, nr)
	})
}

// ListRouterOwnedNat — свои правила проброса (метка pcadmin:): выбор действия в панели без номеров объектов.
func (s *Server) ListRouterOwnedNat(ctx context.Context, req gen.ListRouterOwnedNatRequestObject) (gen.ListRouterOwnedNatResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	out, err := s.o.Routers.OwnedNAT(ctx, routerWhoCtx(ctx, req.Params.XActor), routerID(req.RouterId))
	if err != nil {
		return nil, routerErr(err)
	}
	res := gen.RouterOwnedNat{Rules: make([]gen.RouterNatRule, 0, len(out.Rules)), ErrorCode: optString(out.ErrorCode)}
	for _, r := range out.Rules {
		res.Rules = append(res.Rules, gen.RouterNatRule{
			Label: r.Label, Chain: r.Chain, Action: r.Action, Protocol: r.Protocol, DstPort: r.DstPort,
			ToAddresses: r.ToAddresses, ToPorts: r.ToPorts, InInterface: r.InInterface, Disabled: r.Disabled,
		})
	}
	return newJSON(http.StatusOK, res)
}

// DisableRouterServices — отключение лишних сервисов RouterOS.
func (s *Server) DisableRouterServices(ctx context.Context, req gen.DisableRouterServicesRequestObject) (gen.DisableRouterServicesResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	dr := domain.DisableServicesRequest{Services: req.Body.Services, DryRun: boolOr(req.Body.DryRun)}
	checked, err := dr.Validate()
	if err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	m := mutation{op: domain.OpDisableRouterServices, key: req.Params.IdempotencyKey, target: id, body: checked,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterDisableServices, MachineID: id, Result: domain.ResultOK}}
	return s.runRouterWrite(ctx, m, func(ctx context.Context, who routers.Who) (routers.WriteOutcome, error) {
		return s.o.RouterWrite.DisableServices(ctx, who, id, checked)
	})
}

// InstallRouterAccess — установка доступа сервиса к роутеру по ключу.
func (s *Server) InstallRouterAccess(ctx context.Context, req gen.InstallRouterAccessRequestObject) (gen.InstallRouterAccessResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	m := mutation{op: domain.OpInstallRouterAccess, key: req.Params.IdempotencyKey, target: id, body: struct{}{},
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterInstallAccess, MachineID: id, Result: domain.ResultOK}}
	return s.runRouterWrite(ctx, m, func(ctx context.Context, who routers.Who) (routers.WriteOutcome, error) {
		return s.o.RouterWrite.InstallAccess(ctx, who, id)
	})
}

// RestrictRouterSsh — ограничение SSH адресами сервиса с таймером отката.
func (s *Server) RestrictRouterSsh(ctx context.Context, req gen.RestrictRouterSshRequestObject) (gen.RestrictRouterSshResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	if req.Body.Confirm != domain.RestrictConfirmWord {
		return nil, &domain.FieldError{Field: "confirm", Reason: "ожидается слово подтверждения " + domain.RestrictConfirmWord}
	}
	dry := boolOr(req.Body.DryRun)
	id := routerID(req.RouterId)
	m := mutation{op: domain.OpRestrictRouterSSH, key: req.Params.IdempotencyKey, target: id, body: struct {
		Confirm string `json:"confirm"`
		DryRun  bool   `json:"dry_run"`
	}{req.Body.Confirm, dry},
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterRestrictSSH, MachineID: id, Result: domain.ResultOK}}
	return s.runRouterWrite(ctx, m, func(ctx context.Context, who routers.Who) (routers.WriteOutcome, error) {
		return s.o.RouterWrite.RestrictSSH(ctx, who, id, req.Body.Confirm, dry)
	})
}

// ConfirmRouterSsh — подтверждение ограничения SSH (снятие таймера отката).
func (s *Server) ConfirmRouterSsh(ctx context.Context, req gen.ConfirmRouterSshRequestObject) (gen.ConfirmRouterSshResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	m := mutation{op: domain.OpConfirmRouterSSH, key: req.Params.IdempotencyKey, target: id, body: struct{}{},
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterRestrictConfirm, MachineID: id, Result: domain.ResultOK}}
	return s.runRouterWrite(ctx, m, func(ctx context.Context, who routers.Who) (routers.WriteOutcome, error) {
		return s.o.RouterWrite.ConfirmRestrictSSH(ctx, who, id)
	})
}

// InstallRoutersAccess принимает пачку установки доступа (до 10 роутеров, по одному, стоп на первом сбое).
func (s *Server) InstallRoutersAccess(ctx context.Context, req gen.InstallRoutersAccessRequestObject) (gen.InstallRoutersAccessResponseObject, error) {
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
	if len(ids) > domain.MaxInstallBatch {
		return nil, &domain.FieldError{Field: "ids", Reason: "в пачке установки доступа не больше " + strconv.Itoa(domain.MaxInstallBatch) + " роутеров"}
	}
	m := mutation{op: domain.OpInstallRoutersAccess, key: req.Params.IdempotencyKey, target: "batch", body: ids,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterInstallBulk, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		acc, err := s.o.RouterWrite.StartInstallBatch(ctx, routerWho(a), ids)
		if err != nil {
			return jsonResponse{}, err
		}
		a.Detail = "принято: " + strconv.Itoa(acc.Accepted) + ", пропущено: " +
			strconv.Itoa(acc.SkippedPaused+acc.SkippedNoPassword+acc.SkippedTooSoon+acc.SkippedInstalled)
		if err := s.o.Store.AppendAudit(ctx, a, s.o.Now()); err != nil {
			s.log.ErrorContext(ctx, "запуск пачки установки доступа не записан в аудит", "err", err.Error())
		}
		skipped := acc.SkippedInstalled
		return newJSON(http.StatusAccepted, gen.RouterBatchAccepted{Accepted: acc.Accepted, SkippedPaused: acc.SkippedPaused,
			SkippedNoPassword: acc.SkippedNoPassword, SkippedTooSoon: acc.SkippedTooSoon, SkippedInstalled: &skipped})
	})
}

// GetRoutersInstallBatch — состояние последней пачки установки доступа.
func (s *Server) GetRoutersInstallBatch(_ context.Context, _ gen.GetRoutersInstallBatchRequestObject) (gen.GetRoutersInstallBatchResponseObject, error) {
	return newJSON(http.StatusOK, toBatchStatus(s.o.RouterWrite.InstallBatchStatus()))
}
