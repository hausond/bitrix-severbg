package routers

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routerkeys"
	"bitrix-auto/services/pc-admin/internal/routeros"
)

// Запись на роутеры (шаг 10.19b/c). Порядок любого действия записи:
//
//	защита записи (режим, read_only) → защиты 10.18 (пауза, пароль, интервал, один сеанс) → SSH-сеанс:
//	проверка, снимок «до», команда, проверка результата → итог и аудит.
//
// Отказ защиты записи пишется в аудит как denied; к роутеру при этом ничего не отправляется и интервал не расходуется.

// Отказы и ошибки записи.
var (
	// ErrWriteDisabled — запись на роутеры не подключена (нет исполнителя).
	ErrWriteDisabled = errors.New("запись на роутеры не подключена")
	// ErrKeysNotConfigured — каталог ключей роутеров или ключ шифрования не заданы: доступ по ключу установить нельзя.
	ErrKeysNotConfigured = errors.New("каталог ключей роутеров не настроен")
)

// KeyStore — хранилище закрытых ключей сервиса (реализация — routerkeys.Store).
type KeyStore interface {
	Available() bool
	Save(routerID, privatePEM string) error
	Load(routerID string) (ssh.Signer, error)
	Remove(routerID string) error
}

var _ KeyStore = (*routerkeys.Store)(nil)

// AccessVerifyError — после установки доступа вход по ключу новым подключением не удался. Установленное на роутере
// удалено (Cleaned), пароль администратора в реестре не тронут.
type AccessVerifyError struct{ Cleaned bool }

func (e *AccessVerifyError) Error() string {
	return "вход по ключу не подтверждён"
}

// RestrictVerifyError — после ограничения SSH вход по ключу не удался: роутер сам вернёт прежний адрес в Until.
type RestrictVerifyError struct{ Until time.Time }

func (e *RestrictVerifyError) Error() string {
	return "вход по ключу после ограничения не подтверждён; роутер вернёт прежний адрес сам"
}

// WriteOutcome — итог действия записи.
type WriteOutcome struct {
	Router   domain.Router
	Status   string
	ObjectID string
	Items    map[string]string
	// Только у установки доступа и ограничения SSH.
	KeyType         string
	Fingerprint     string
	PasswordErased  bool
	RestrictUntil   *time.Time
	PriorSSHAddress string
}

// writeKind — короткая метка итога для аудита и метрик: без значений.
func writeKind(err error) string {
	var (
		ref  *domain.WriteRefusal
		snap *routeros.SnapshotError
		unk  *routeros.UnknownOutcomeError
		ver  *routeros.VerifyError
		re   *routeros.Error
		av   *AccessVerifyError
		rv   *RestrictVerifyError
		mr   *domain.MaintRefusal
		fe   *routeros.FetchError
		fu   *routeros.FirmwareUnconfirmedError
	)
	switch {
	case err == nil:
		return "ok"
	case errors.As(err, &ref):
		return "refused_" + ref.Code
	case errors.As(err, &mr):
		return "refused_" + mr.Code
	case errors.As(err, &fe):
		return "fetch_failed"
	case errors.As(err, &fu):
		return "firmware_unconfirmed"
	case errors.As(err, &snap):
		return "snapshot_failed"
	case errors.As(err, &unk):
		return "outcome_unknown"
	case errors.As(err, &ver):
		return "verify_failed"
	case errors.As(err, &av), errors.As(err, &rv):
		return "login_verify_failed"
	case errors.As(err, &re):
		return string(re.Code)
	}
	return "failed"
}

// begin — общее начало записи: исполнитель есть, защита записи разрешает, роутер свободен, защиты 10.18 пройдены.
// Возвращает роутер, прошедший защиты, и функцию освобождения (замок и место в очереди параллельности).
func (s *Service) begin(ctx context.Context, who Who, id, action string, skipInterval bool) (prepared, func(), error) {
	return s.beginWith(ctx, who, id, action, skipInterval, true)
}

// beginWith — begin; guarded=false — действие без защиты записи (режим и read_only): единственная проверка — роль
// машины (на dev на роутеры не пишем). Так устроена смена названия устройства из списка устройств.
func (s *Service) beginWith(ctx context.Context, who Who, id, action string, skipInterval, guarded bool) (prepared, func(), error) {
	p, rel, unlock, err := s.beginSplit(ctx, who, id, action, skipInterval, guarded)
	if err != nil {
		return prepared{}, nil, err
	}
	return p, func() { rel(); unlock() }, nil
}

// beginSplit — beginWith с раздельным освобождением: место в очереди параллельности (rel) и замок роутера (unlock).
// Тяжёлая операция обслуживания отпускает очередь после запуска, а замок роутера держит до конца ожидания возврата.
func (s *Service) beginSplit(ctx context.Context, who Who, id, action string, skipInterval, guarded bool) (prepared, func(), func(), error) {
	if s.o.Writer == nil {
		return prepared{}, nil, nil, ErrWriteDisabled
	}
	r, err := s.o.Store.GetRouter(ctx, id)
	if err != nil {
		return prepared{}, nil, nil, err
	}
	var gerr error
	if guarded {
		gerr = s.o.Guard.AllowRouterWrite(r)
	} else if !s.o.CommentEditAllowed {
		gerr = &domain.GuardError{Reason: "роль машины dev: запись на роутеры разрешена только на эталоне и боевом сервере"}
	}
	if gerr != nil {
		rec := domain.AuditRecord{Actor: who.Actor, Caller: who.Caller, RequestID: who.RequestID, Action: action, MachineID: id,
			Result: domain.ResultDenied, Detail: "denied"}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if aerr := s.o.Store.AppendAudit(sctx, rec, s.o.Now()); aerr != nil {
			s.o.Logger.ErrorContext(ctx, "отказ записи на роутер не записан в аудит", "router_id", id, "err", aerr.Error())
		}
		s.o.Metrics.Inc(metricActions, action, "denied")
		return prepared{}, nil, nil, gerr
	}
	mu := s.lockFor(id)
	if !mu.TryLock() {
		return prepared{}, nil, nil, ErrRefreshInProgress
	}
	p, err := s.prepareWith(ctx, who, id, action, skipInterval)
	if err != nil {
		mu.Unlock()
		return prepared{}, nil, nil, err
	}
	if err := s.acquire(ctx); err != nil {
		mu.Unlock()
		return prepared{}, nil, nil, err
	}
	return p, s.release, mu.Unlock, nil
}

// hooks — обратные вызовы сеанса: снимок «до» сохраняется в базу до записи на роутер.
func (s *Service) hooks(id string) routeros.WriteHooks {
	return routeros.WriteHooks{Snapshot: func(ctx context.Context, text string, info routeros.Info) error {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, err := s.o.Store.SaveRouterSnapshot(sctx, id, domain.ConfigSave{Reason: domain.ConfigReasonPreChange, Content: text,
			ROSVersion: info.Version, Keep: s.keep()}, s.o.Now())
		return err
	}, PostChange: func(ctx context.Context, text string, info routeros.Info) error {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, err := s.o.Store.SaveRouterSnapshot(sctx, id, domain.ConfigSave{Reason: domain.ConfigReasonPostChange, Content: text,
			ROSVersion: info.Version, Keep: s.keep()}, s.o.Now())
		if err != nil {
			s.o.Logger.WarnContext(ctx, "снимок конфигурации после записи не сохранён", "router_id", id)
		}
		return err
	}}
}

// finish записывает итог сеанса (состояние роутера как при проверке связи) и аудит. Отказ самой операции (вход и
// сведения о роутере прошли) роутер не «ломает»: состояние обновляется как после удачной проверки.
func (s *Service) finish(ctx context.Context, p prepared, id, action string, res routeros.Result, err error, status string) (domain.Router, bool, error) {
	outc := outcome(res, err)
	timedOut := false
	if err != nil {
		if _, ok := commandFailure(res, err); ok || isOperationError(err) {
			outc = outcome(res, nil)
		} else if outc.ErrorCode == domain.RouterErrTimeout {
			timedOut = true
		}
	}
	detail := writeKind(err)
	if err == nil {
		detail = "ok; " + status
	}
	var ref *domain.WriteRefusal
	if errors.As(err, &ref) {
		ref.Audited = true
	}
	var mref *domain.MaintRefusal
	if errors.As(err, &mref) {
		mref.Audited = true
	}
	rec := p.rec
	rec.Action = action
	rec.Result = domain.ResultOK
	if err != nil {
		rec.Result = domain.ResultError
	}
	rec.Detail = detail
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	router, _, serr := s.o.Store.SaveRouterConfig(sctx, id, outc, nil, s.o.Now(), rec)
	if serr != nil {
		return domain.Router{}, false, serr
	}
	label := writeKind(err)
	if err == nil {
		label = status
	}
	s.o.Metrics.Inc(metricActions, action, label)
	s.o.Logger.InfoContext(ctx, "запись на роутер", "router_id", id, "action", action, "result", label)
	return router, timedOut, nil
}

// isOperationError — ошибка операции записи (отказ, снимок, проверка, обрыв), а не отказ подключения.
func isOperationError(err error) bool {
	var (
		ref  *domain.WriteRefusal
		snap *routeros.SnapshotError
		unk  *routeros.UnknownOutcomeError
		ver  *routeros.VerifyError
		av   *AccessVerifyError
		rv   *RestrictVerifyError
		mr   *domain.MaintRefusal
		fe   *routeros.FetchError
		fu   *routeros.FirmwareUnconfirmedError
	)
	return errors.As(err, &ref) || errors.As(err, &snap) || errors.As(err, &unk) || errors.As(err, &ver) ||
		errors.As(err, &av) || errors.As(err, &rv) || errors.As(err, &mr) || errors.As(err, &fe) || errors.As(err, &fu)
}

// result собирает итог вызова: таймаут подключения — *TimeoutError (итог записан); остальные ошибки возвращаются как
// есть (вызывающий отвечает по типу ошибки).
func result(router domain.Router, err error, timedOut bool, o WriteOutcome) (WriteOutcome, error) {
	o.Router = router
	switch {
	case err == nil:
		return o, nil
	case timedOut:
		return o, &TimeoutError{Err: err}
	}
	return o, err
}

// DHCPLease выполняет действие над арендой DHCP роутера.
func (s *Service) DHCPLease(ctx context.Context, who Who, id string, req domain.DHCPLeaseRequest) (WriteOutcome, error) {
	req, err := req.Validate()
	if err != nil {
		return WriteOutcome{}, err
	}
	return s.simple(ctx, who, id, domain.ActionRouterDHCPLease, func(p prepared) (routeros.WriteResult, error) {
		return s.o.Writer.DHCPLease(ctx, p.target(), req, s.hooks(id))
	})
}

// NATForward выполняет действие над правилом проброса портов.
func (s *Service) NATForward(ctx context.Context, who Who, id string, req domain.NATForwardRequest) (WriteOutcome, error) {
	r, err := s.o.Store.GetRouter(ctx, id)
	if err != nil {
		return WriteOutcome{}, err
	}
	req, err = req.Validate(r.Port)
	if err != nil {
		return WriteOutcome{}, err
	}
	return s.simple(ctx, who, id, domain.ActionRouterNATForward, func(p prepared) (routeros.WriteResult, error) {
		return s.o.Writer.NATForward(ctx, p.target(), req, s.hooks(id))
	})
}

// SetClientComment меняет название устройства — comment его аренды DHCP на роутере (по MAC). Защита записи (режим и
// read_only) на это действие не распространяется (решение владельца); остаются роль машины, пароль и пауза роутера,
// проверка существования аренды и проверка результата. Снимок конфигурации «до» не снимается. После успеха название
// обновляется и в сохранённом списке устройств.
func (s *Service) SetClientComment(ctx context.Context, who Who, id string, req domain.ClientCommentRequest) (WriteOutcome, error) {
	req, err := req.Validate()
	if err != nil {
		return WriteOutcome{}, err
	}
	p, done, err := s.beginWith(ctx, who, id, domain.ActionRouterClientComment, true, false)
	if err != nil {
		return WriteOutcome{}, err
	}
	res, cerr := s.o.Writer.ClientComment(ctx, p.target(), req)
	done()
	out := WriteOutcome{Status: res.Status, ObjectID: res.ObjectID, Items: res.Items}
	router, timedOut, ferr := s.finish(ctx, p, id, domain.ActionRouterClientComment, res.Result, cerr, res.Status)
	if ferr != nil {
		return WriteOutcome{}, ferr
	}
	if cerr == nil && s.o.StoreHostnames && (res.Status == domain.WriteApplied || res.Status == domain.WriteAlreadyApplied) {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if uerr := s.o.Store.SetRouterClientName(sctx, id, req.MAC, req.Comment); uerr != nil {
			s.o.Logger.WarnContext(ctx, "название устройства не обновлено в списке", "router_id", id, "err", uerr.Error())
		}
	}
	return result(router, cerr, timedOut, out)
}

// DisableServices отключает лишние сервисы RouterOS.
func (s *Service) DisableServices(ctx context.Context, who Who, id string, req domain.DisableServicesRequest) (WriteOutcome, error) {
	req, err := req.Validate()
	if err != nil {
		return WriteOutcome{}, err
	}
	return s.simple(ctx, who, id, domain.ActionRouterDisableServices, func(p prepared) (routeros.WriteResult, error) {
		return s.o.Writer.DisableServices(ctx, p.target(), req, s.hooks(id))
	})
}

// simple — действия одним вызовом исполнителя.
func (s *Service) simple(ctx context.Context, who Who, id, action string, call func(p prepared) (routeros.WriteResult, error)) (WriteOutcome, error) {
	p, done, err := s.begin(ctx, who, id, action, false)
	if err != nil {
		return WriteOutcome{}, err
	}
	res, cerr := call(p)
	done()
	out := WriteOutcome{Status: res.Status, ObjectID: res.ObjectID, Items: res.Items}
	router, timedOut, ferr := s.finish(ctx, p, id, action, res.Result, cerr, res.Status)
	if ferr != nil {
		return WriteOutcome{}, ferr
	}
	return result(router, cerr, timedOut, out)
}

// ---- Доступ по ключу ----

const accessPasswordLen = 32

const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// randomPassword — случайный пароль пользователя pcadmin: 32 знака [A-Za-z0-9]. Нигде не сохраняется.
func randomPassword() (domain.Secret, error) {
	b := make([]byte, accessPasswordLen)
	max := big.NewInt(int64(len(alnum)))
	for i := range b {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", fmt.Errorf("случайный пароль: %w", err)
		}
		b[i] = alnum[n.Int64()]
	}
	return domain.Secret(b), nil
}

// InstallAccess устанавливает доступ сервиса к роутеру по ключу: пользователь pcadmin с группой минимальных прав,
// проверка входа по ключу новым подключением, запись в реестр и (по настройке) стирание пароля администратора. Пока
// вход по ключу не проверен, реестр не меняется; при неудаче созданное на роутере удаляется.
func (s *Service) InstallAccess(ctx context.Context, who Who, id string) (WriteOutcome, error) {
	if s.o.Keys == nil || !s.o.Keys.Available() {
		return WriteOutcome{}, ErrKeysNotConfigured
	}
	if s.o.Writer == nil {
		return WriteOutcome{}, ErrWriteDisabled
	}
	cur, err := s.o.Store.GetRouter(ctx, id)
	if err != nil {
		return WriteOutcome{}, err
	}
	if cur.Access != nil {
		return WriteOutcome{}, &domain.WriteRefusal{Code: domain.RefuseExists, Detail: "доступ по ключу уже установлен"}
	}
	if cur.ROSVersion == "" {
		return WriteOutcome{}, &domain.WriteRefusal{Code: domain.RefuseConflict, Detail: "версия RouterOS неизвестна: сначала проверьте роутер"}
	}
	p, done, err := s.begin(ctx, who, id, domain.ActionRouterInstallAccess, false)
	if err != nil {
		return WriteOutcome{}, err
	}
	defer done()

	fail := func(res routeros.Result, cerr error) (WriteOutcome, error) {
		router, timedOut, ferr := s.finish(ctx, p, id, domain.ActionRouterInstallAccess, res, cerr, "")
		if ferr != nil {
			return WriteOutcome{}, ferr
		}
		return result(router, cerr, timedOut, WriteOutcome{})
	}
	key, err := routerkeys.Generate(routerkeys.TypeFor(cur.ROSVersion))
	if err != nil {
		return fail(routeros.Result{}, err)
	}
	pw, err := randomPassword()
	if err != nil {
		return fail(routeros.Result{}, err)
	}
	spec := routeros.AccessSpec{PublicKey: key.Authorized, KeyType: key.Type, Fingerprint: key.Fingerprint, Password: pw, Sources: s.o.SourceAddrs}
	res, cerr := s.o.Writer.InstallAccess(ctx, p.passwordTarget(), spec, s.hooks(id))
	if cerr != nil {
		return fail(res.Result, cerr)
	}

	// Закрытый ключ — в хранилище до проверки входа: вход по нему и есть проверка. Не удалось сохранить — удалить
	// созданное на роутере.
	cleanup := func() bool {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		defer cancel()
		_, rerr := s.o.Writer.RollbackAccess(rctx, p.passwordTarget())
		_ = s.o.Keys.Remove(id)
		return rerr == nil
	}
	if err := s.o.Keys.Save(id, key.PrivatePEM); err != nil {
		return fail(res.Result, &AccessVerifyError{Cleaned: cleanup()})
	}
	signer, err := routerkeys.Signer(key.PrivatePEM)
	if err != nil {
		return fail(res.Result, &AccessVerifyError{Cleaned: cleanup()})
	}
	keyTarget := p.passwordTarget()
	keyTarget.Username, keyTarget.Password, keyTarget.Signer = domain.AccessUser, "", signer
	if _, verr := s.o.Checker.Check(ctx, keyTarget); verr != nil {
		return fail(res.Result, &AccessVerifyError{Cleaned: cleanup()})
	}

	now := s.o.Now()
	rec := p.rec
	rec.Action, rec.Result = domain.ActionRouterInstallAccess, domain.ResultOK
	rec.Detail = "ok; key_type=" + key.Type + "; password_erased=" + fmt.Sprint(s.o.EraseAfterKey)
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	router, serr := s.o.Store.SaveRouterAccess(sctx, id, domain.RouterAccess{Username: domain.AccessUser, KeyType: key.Type,
		Fingerprint: key.Fingerprint, InstalledAt: now}, s.o.EraseAfterKey, now, rec)
	if serr != nil {
		// Доступ на роутере установлен, но в реестр не записан: ключ остаётся в хранилище, повтор установки отклонит
		// роутер (пользователь pcadmin уже есть). Администратор удаляет pcadmin вручную.
		return WriteOutcome{}, serr
	}
	s.o.Metrics.Inc(metricActions, domain.ActionRouterInstallAccess, domain.WriteApplied)
	s.o.Logger.InfoContext(ctx, "доступ к роутеру по ключу установлен", "router_id", id, "key_type", key.Type)
	return WriteOutcome{Router: router, Status: domain.WriteApplied, KeyType: key.Type, Fingerprint: key.Fingerprint,
		PasswordErased: s.o.EraseAfterKey}, nil
}

// ---- Ограничение SSH ----

// RestrictSSH ограничивает адрес SSH на роутере адресами сервиса. Нужны установленный доступ по ключу и
// PC_ADMIN_ROUTER_SOURCE_ADDRS. Роутер сам вернёт прежний адрес через PC_ADMIN_ROUTER_REVERT_TIMEOUT, пока
// ограничение не подтверждено (ConfirmRestrictSSH).
func (s *Service) RestrictSSH(ctx context.Context, who Who, id, confirm string, dryRun bool) (WriteOutcome, error) {
	if confirm != domain.RestrictConfirmWord {
		return WriteOutcome{}, &domain.FieldError{Field: "confirm", Reason: "ожидается слово подтверждения " + domain.RestrictConfirmWord}
	}
	cur, err := s.o.Store.GetRouter(ctx, id)
	if err != nil {
		return WriteOutcome{}, err
	}
	if cur.Access == nil {
		return WriteOutcome{}, &domain.WriteRefusal{Code: domain.RefuseNotConfigured, Detail: "сначала установите доступ по ключу"}
	}
	p, done, err := s.begin(ctx, who, id, domain.ActionRouterRestrictSSH, false)
	if err != nil {
		return WriteOutcome{}, err
	}
	defer done()
	timeout := s.o.RevertTimeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	res, cerr := s.o.Writer.RestrictSSH(ctx, p.target(), routeros.RestrictSpec{Sources: s.o.SourceAddrs, Timeout: timeout, DryRun: dryRun}, s.hooks(id))
	out := WriteOutcome{Status: res.Status, PriorSSHAddress: res.Prior}
	router, timedOut, ferr := s.finish(ctx, p, id, domain.ActionRouterRestrictSSH, res.Result, cerr, res.Status)
	if ferr != nil {
		return WriteOutcome{}, ferr
	}
	if cerr != nil {
		return result(router, cerr, timedOut, out)
	}
	if res.Status == domain.WriteDryRun {
		return WriteOutcome{Router: router, Status: res.Status, PriorSSHAddress: res.Prior}, nil
	}

	// Таймер на роутере уже идёт: фиксируем ожидание подтверждения, затем проверяем вход новым подключением.
	until := res.Until
	rec := p.rec
	rec.Action, rec.Result, rec.Detail = domain.ActionRouterRestrictSSH, domain.ResultOK, "pending_confirmation"
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	router, serr := s.o.Store.SetRouterRestrict(sctx, id, domain.RestrictPending, &until, s.o.Now(), rec)
	if serr != nil {
		return WriteOutcome{}, serr
	}
	if _, verr := s.o.Checker.Check(ctx, p.target()); verr != nil {
		return WriteOutcome{Router: router}, &RestrictVerifyError{Until: until}
	}
	return WriteOutcome{Router: router, Status: domain.WritePending, RestrictUntil: &until, PriorSSHAddress: res.Prior}, nil
}

// ConfirmRestrictSSH подтверждает ограничение: снимает таймер отката на роутере. Таймер уже сработал — отказ
// revert_happened, в реестре ограничение сбрасывается.
func (s *Service) ConfirmRestrictSSH(ctx context.Context, who Who, id string) (WriteOutcome, error) {
	cur, err := s.o.Store.GetRouter(ctx, id)
	if err != nil {
		return WriteOutcome{}, err
	}
	if cur.Access == nil {
		return WriteOutcome{}, &domain.WriteRefusal{Code: domain.RefuseNotConfigured, Detail: "доступ по ключу не установлен"}
	}
	p, done, err := s.begin(ctx, who, id, domain.ActionRouterRestrictConfirm, true)
	if err != nil {
		return WriteOutcome{}, err
	}
	defer done()
	res, cerr := s.o.Writer.ConfirmRestrict(ctx, p.target(), s.o.SourceAddrs)
	var ref *domain.WriteRefusal
	state := domain.RestrictConfirmed
	switch {
	case cerr == nil:
	case errors.As(cerr, &ref) && ref.Code == domain.RefuseReverted:
		state = domain.RestrictNone
	default:
		router, timedOut, ferr := s.finish(ctx, p, id, domain.ActionRouterRestrictConfirm, res.Result, cerr, "")
		if ferr != nil {
			return WriteOutcome{}, ferr
		}
		return result(router, cerr, timedOut, WriteOutcome{})
	}
	rec := p.rec
	rec.Action, rec.Result, rec.Detail = domain.ActionRouterRestrictConfirm, domain.ResultOK, "ok; "+res.Status
	if cerr != nil {
		rec.Result, rec.Detail = domain.ResultError, writeKind(cerr)
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	router, serr := s.o.Store.SetRouterRestrict(sctx, id, state, nil, s.o.Now(), rec)
	if serr != nil {
		return WriteOutcome{}, serr
	}
	s.o.Metrics.Inc(metricActions, domain.ActionRouterRestrictConfirm, writeKind(cerr))
	if cerr != nil {
		ref.Audited = true
		return WriteOutcome{Router: router}, cerr
	}
	return WriteOutcome{Router: router, Status: res.Status}, nil
}
