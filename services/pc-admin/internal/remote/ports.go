package remote

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"bitrix-auto/services/pc-admin/internal/catalog"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/sshx"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Порты и брандмауэр (этап б, часть 1). Опросы — команды чтения (ports_listening, firewall_rules): по
// образцу списка ПО они заменяют сохранённый снимок целиком только при успехе. Запись — port_close и
// service_start: защита, защитный список, аудит «начато», выполнение, проверка, аудит результата.

// ErrPortsBulkRunning — опрос портов всех машин уже идёт.
var ErrPortsBulkRunning = errors.New("опрос портов всех машин уже идёт")

// ConflictError — действие не выполнено, потому что состояние машины не то, которого ждали (409 conflict):
// владелец порта изменился, порт уже закрыт, у процесса есть служба. Текст — без имён процессов и служб.
type ConflictError struct{ Detail string }

func (e *ConflictError) Error() string { return e.Detail }

// CommandError — команда записи завершилась ошибкой на машине; исход известен: действие не выполнено
// (скрипт останавливается до остановки службы или процесса) либо отказ самой остановки.
type CommandError struct {
	Err error
	// Code — короткий код причины (без вывода скрипта).
	Code string
}

func (e *CommandError) Error() string {
	return "команда завершилась с ошибкой на машине"
}

// Unwrap возвращает исходную ошибку.
func (e *CommandError) Unwrap() error { return e.Err }

// commandStore — часть базы, нужная снимкам портов и брандмауэра.
type commandStore interface {
	ReplacePorts(ctx context.Context, machineID string, at time.Time, inv domain.PortInventory) error
	MarkPortsError(ctx context.Context, machineID, code string) error
	GetPortsState(ctx context.Context, machineID string) (domain.PortsState, error)
	ReplaceFirewall(ctx context.Context, machineID string, at time.Time, snap domain.FirewallSnapshot) error
	MarkFirewallError(ctx context.Context, machineID, code string) error
	GetFirewallState(ctx context.Context, machineID string) (domain.FirewallState, error)
}

// runRead выполняет команду чтения и возвращает итог SSH-запуска: код причины неудачи (пусто — ответ получен) и
// сообщение исключения скрипта (для диагностики; не вывод скрипта).
func (s *Service) runRead(ctx context.Context, m domain.Machine, auth sshx.Auth, pw string, cmd catalog.Command) (res sshx.Result, code, scriptMsg string) {
	res, err := s.o.Transport.Run(cmd.Own(ctx), target(m, auth, pw, m.SSHHostKeySHA256), cmd.Script, nil)
	s.pinHostKey(ctx, m, res)
	if err == nil {
		return res, "", ""
	}
	code = codeOf(err)
	if code == string(sshx.CodeScriptFailed) {
		scriptMsg = sshx.ScriptMessage(res.Stderr)
	}
	return res, code, scriptMsg
}

// --- порты ---------------------------------------------------------------------------------------

// RefreshPorts опрашивает порты одной машины по SSH (команда ports_listening, чтение) и заменяет снимок.
// Недоступная машина — не ошибка: прежний снимок остаётся, причина записывается в состояние. Режимом записи и
// read_only опрос не ограничен.
func (s *Service) RefreshPorts(ctx context.Context, who Who, m domain.Machine) (domain.PortsState, error) {
	auth, pw, ok := s.authFor(m)
	if !ok {
		return domain.PortsState{}, ErrNotConfigured
	}
	unlock, err := s.locks.lock(ctx, m.ID)
	if err != nil {
		return domain.PortsState{}, err
	}
	defer unlock()
	res, err := s.pollPorts(ctx, who, m, auth, pw)
	if err != nil {
		return domain.PortsState{}, err
	}
	if res.canceled {
		return domain.PortsState{}, context.Cause(ctx)
	}
	return s.o.Store.GetPortsState(ctx, m.ID)
}

// pollPorts выполняет ports_listening и сохраняет результат. Вывод скрипта, имена процессов и число
// портов в журнал, аудит и метрики не попадают.
func (s *Service) pollPorts(ctx context.Context, who Who, m domain.Machine, auth sshx.Auth, pw string) (snapshotPoll, error) {
	start := s.o.Now()
	inv, code, msg := s.collectPorts(ctx, m, auth, pw)
	if code == string(sshx.CodeCanceled) {
		return snapshotPoll{canceled: true}, nil
	}
	var saveErr error
	if code != "" {
		saveErr = s.o.Store.MarkPortsError(context.WithoutCancel(ctx), m.ID, code)
	} else {
		saveErr = s.o.Store.ReplacePorts(context.WithoutCancel(ctx), m.ID, start.UTC(), inv)
	}
	s.recordPoll(ctx, m.ID, domain.PollPorts, start, code)
	return s.finishSnapshot(ctx, who, m, snapshotDone{cmd: catalog.PortsListening, action: domain.ActionPortsRefresh,
		detail: "опрос портов", start: start, code: code, scriptMsg: msg, saveErr: saveErr})
}

// collectPorts запускает ports_listening и разбирает ответ. code пуст — inv заполнен.
func (s *Service) collectPorts(ctx context.Context, m domain.Machine, auth sshx.Auth, pw string) (inv domain.PortInventory, code, scriptMsg string) {
	res, code, scriptMsg := s.runRead(ctx, m, auth, pw, catalog.PortsListening)
	if code != "" {
		return inv, code, scriptMsg
	}
	inv, err := domain.ParsePortsListening(res.Stdout)
	if err != nil {
		return domain.PortInventory{}, domain.StatusErrBadOutput, ""
	}
	return inv, "", ""
}

// snapshotDone — итог опроса снимка для журнала, аудита и метрик.
type snapshotDone struct {
	cmd       catalog.Command
	action    string
	detail    string
	start     time.Time
	code      string
	scriptMsg string
	saveErr   error
}

// finishSnapshot пишет метрику, аудит и журнал опроса снимка. Не сохранилось состояние — аудит с кодом save_failed.
func (s *Service) finishSnapshot(ctx context.Context, who Who, m domain.Machine, d snapshotDone) (snapshotPoll, error) {
	if d.saveErr != nil && !errors.Is(d.saveErr, store.ErrNotFound) {
		s.o.Logger.ErrorContext(ctx, "снимок машины не сохранён", "machine_id", m.ID, "command", d.cmd.Name, "request_id", who.RequestID)
		s.observe(d.cmd.Name, codeSaveFailed, d.start)
		s.audit(ctx, who, m.ID, d.action, false, codeSaveFailed, "")
		return snapshotPoll{code: codeSaveFailed}, d.saveErr
	}
	s.observe(d.cmd.Name, d.code, d.start)
	detail := d.detail
	if d.code != "" && d.scriptMsg != "" {
		detail = d.code + ": " + d.scriptMsg
	}
	s.audit(ctx, who, m.ID, d.action, d.code == "", d.code, detail)
	s.logPoll(ctx, who, d.code == "", "опрос машины", "machine_id", m.ID, "command", d.cmd.Name, "ok", d.code == "",
		"error_code", d.code, "script_error", d.scriptMsg, "request_id", who.RequestID)
	return snapshotPoll{code: d.code}, d.saveErr
}

// RefreshAllPorts запускает опрос портов всех машин реестра в фоне и возвращает, сколько машин будет опрошено.
// Пока предыдущий опрос портов идёт — ErrPortsBulkRunning. Машины без способа войти пропускаются с причиной
// ssh_not_configured; опрашивать некого — ErrNotConfigured. Машины read_only опрашиваются: команда только читает.
func (s *Service) RefreshAllPorts(who Who) (int, error) {
	machines, err := s.allMachines(s.bg)
	if err != nil {
		return 0, err
	}
	pollable := make([]domain.Machine, 0, len(machines))
	var skipped []domain.Machine
	for _, m := range machines {
		if _, _, ok := s.authFor(m); ok {
			pollable = append(pollable, m)
		} else {
			skipped = append(skipped, m)
		}
	}
	if len(pollable) == 0 {
		return 0, ErrNotConfigured
	}
	if !s.portsRunning.CompareAndSwap(false, true) {
		return 0, ErrPortsBulkRunning
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.portsRunning.Store(false)
		for _, m := range skipped {
			err := s.o.Store.MarkPortsError(s.bg, m.ID, domain.SoftwareErrNotConfigured)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				s.o.Logger.ErrorContext(s.bg, "причина пропуска опроса портов не записана", "machine_id", m.ID, "request_id", who.RequestID)
			}
		}
		s.pollAllPorts(who, pollable, len(skipped))
	}()
	return len(pollable), nil
}

func (s *Service) pollAllPorts(who Who, machines []domain.Machine, skipped int) {
	started := s.o.Now()
	var (
		wg     sync.WaitGroup
		ok     atomic.Int64
		failed atomic.Int64
	)
	for _, m := range machines {
		auth, pw, can := s.authFor(m)
		if !can {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, lerr := s.locks.lock(s.bg, m.ID)
			if lerr != nil {
				return
			}
			defer unlock()
			res, err := s.pollPorts(s.bg, who, m, auth, pw)
			switch {
			case res.canceled:
			case err != nil || res.code != "":
				failed.Add(1)
			default:
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	s.o.Logger.InfoContext(s.bg, "опрос портов всех машин завершён", "machines", len(machines), "ok", ok.Load(),
		"failed", failed.Load(), "skipped", skipped, "duration_ms", s.o.Now().Sub(started).Milliseconds(),
		"request_id", who.RequestID)
}

// --- брандмауэр ----------------------------------------------------------------------------------

// RefreshFirewall опрашивает брандмауэр одной машины по SSH (команда firewall_rules, чтение, свой срок до 60 с) и
// заменяет снимок профилей и правил. Недоступная машина — не ошибка: прежний снимок остаётся, причина в состоянии.
func (s *Service) RefreshFirewall(ctx context.Context, who Who, m domain.Machine) (domain.FirewallState, error) {
	auth, pw, ok := s.authFor(m)
	if !ok {
		return domain.FirewallState{}, ErrNotConfigured
	}
	unlock, err := s.locks.lock(ctx, m.ID)
	if err != nil {
		return domain.FirewallState{}, err
	}
	defer unlock()
	res, err := s.pollFirewall(ctx, who, m, auth, pw)
	if err != nil {
		return domain.FirewallState{}, err
	}
	if res.canceled {
		return domain.FirewallState{}, context.Cause(ctx)
	}
	return s.o.Store.GetFirewallState(ctx, m.ID)
}

// pollFirewall выполняет firewall_rules и сохраняет результат (как pollPorts).
func (s *Service) pollFirewall(ctx context.Context, who Who, m domain.Machine, auth sshx.Auth, pw string) (snapshotPoll, error) {
	start := s.o.Now()
	res, code, msg := s.runRead(ctx, m, auth, pw, catalog.FirewallRules)
	var snap domain.FirewallSnapshot
	if code == "" {
		var err error
		if snap, err = domain.ParseFirewallRules(res.Stdout); err != nil {
			code = domain.StatusErrBadOutput
		}
	}
	if code == string(sshx.CodeCanceled) {
		return snapshotPoll{canceled: true}, nil
	}
	var saveErr error
	if code != "" {
		saveErr = s.o.Store.MarkFirewallError(context.WithoutCancel(ctx), m.ID, code)
	} else {
		saveErr = s.o.Store.ReplaceFirewall(context.WithoutCancel(ctx), m.ID, start.UTC(), snap)
	}
	s.recordPoll(ctx, m.ID, domain.PollFirewall, start, code)
	return s.finishSnapshot(ctx, who, m, snapshotDone{cmd: catalog.FirewallRules, action: domain.ActionFirewallRefresh,
		detail: "опрос брандмауэра", start: start, code: code, scriptMsg: msg, saveErr: saveErr})
}

// --- запись: закрыть порт, запустить службу ---------------------------------------------------------

// portLabel — запись о действии для аудита: протокол, порт, действие и имя службы (значения прошли проверку формы).
func portLabel(r domain.PortCloseRequest) string {
	l := fmt.Sprintf("%s/%d %s", r.Protocol, r.Port, r.Action)
	if r.ServiceName != "" {
		l += " " + r.ServiceName
	}
	return l
}

// ClosePort закрывает порт остановкой службы или процесса, который его держит (команда записи port_close).
//
// Порядок: защита (режим all, машина без read_only) → защитный список → запись «начато» в аудит → запуск скрипта
// (он заново находит владельца порта и отказывает, если процесс или служба не те) → повторное чтение портов и
// проверка, что порт больше не слушается → обновление снимка → запись результата в аудит.
// Все ошибки возвращаются как *AuditedError: в аудите они уже есть. Обрыв после отправки команды —
// *OutcomeUnknownError (слепой повтор запрещён).
func (s *Service) ClosePort(ctx context.Context, who Who, m domain.Machine, req domain.PortCloseRequest) (domain.PortCloseOutcome, error) {
	label := portLabel(req)
	act := domain.ActionPortClose
	if err := s.o.Guard.AllowWrite(m); err != nil {
		s.auditAction(ctx, who, m.ID, act, domain.ResultDenied, "запрещено защитой: "+label)
		return domain.PortCloseOutcome{}, &AuditedError{Err: err}
	}
	if err := req.CheckProtected(); err != nil {
		s.auditAction(ctx, who, m.ID, act, domain.ResultDenied, "защитный список: "+label)
		return domain.PortCloseOutcome{}, &AuditedError{Err: err}
	}
	auth, pw, ok := s.authFor(m)
	if !ok {
		s.auditAction(ctx, who, m.ID, act, domain.ResultError, "SSH не настроен")
		return domain.PortCloseOutcome{}, &AuditedError{Err: ErrNotConfigured}
	}
	unlock, err := s.locks.lock(ctx, m.ID)
	if err != nil {
		return domain.PortCloseOutcome{}, err
	}
	defer unlock()
	inv, err := catalog.PortClose.Invoke(map[string]string{
		catalog.ParamProtocol: req.Protocol, catalog.ParamPort: fmt.Sprint(req.Port), catalog.ParamExpectedProcess: req.ExpectedProcess,
		catalog.ParamAction: req.Action, catalog.ParamServiceName: req.ServiceName,
	})
	if err != nil {
		s.auditAction(ctx, who, m.ID, act, domain.ResultError, "параметры команды не прошли проверку")
		return domain.PortCloseOutcome{}, &AuditedError{Err: fmt.Errorf("закрытие порта: %w", err)}
	}
	s.auditAction(ctx, who, m.ID, act, domain.ResultOK, "начато: "+label)

	start := s.o.Now()
	res, err := s.o.Transport.Run(inv.Command.Own(ctx), target(m, auth, pw, m.SSHHostKeySHA256), inv.Command.Script, inv.Params)
	s.pinHostKey(ctx, m, res)
	if err != nil {
		code := codeOf(err)
		s.observe(inv.Command.Name, code, start)
		return domain.PortCloseOutcome{}, &AuditedError{Err: s.writeFailure(ctx, who, m.ID, act, err, code)}
	}
	cmd, perr := domain.ParseCommandResult(res.Stdout)
	if perr != nil {
		// Скрипт завершился с кодом 0, но ответа нет: остановка могла состояться.
		s.observe(inv.Command.Name, domain.StatusErrBadOutput, start)
		s.auditAction(ctx, who, m.ID, act, domain.ResultError, "исход неизвестен: "+domain.StatusErrBadOutput)
		return domain.PortCloseOutcome{}, &AuditedError{Err: &OutcomeUnknownError{Err: perr}}
	}
	if cmd.Status != domain.CmdStopped {
		s.observe(inv.Command.Name, "refused_"+cmd.Status, start)
		return domain.PortCloseOutcome{}, &AuditedError{Err: s.closeRefusal(ctx, who, m.ID, act, cmd)}
	}
	s.observe(inv.Command.Name, "", start)

	outcome := s.verifyClosed(ctx, m, auth, pw, req)
	s.auditCloseResult(ctx, who, m.ID, label, outcome)
	s.o.Logger.InfoContext(ctx, "порт закрыт остановкой", "machine_id", m.ID, "outcome", outcome.Outcome, "actor", who.Actor,
		"request_id", who.RequestID)
	return outcome, nil
}

// verifyClosed повторно читает порты машины (тем же способом входа), обновляет снимок и проверяет, слушается ли порт.
func (s *Service) verifyClosed(ctx context.Context, m domain.Machine, auth sshx.Auth, pw string, req domain.PortCloseRequest) domain.PortCloseOutcome {
	out := domain.PortCloseOutcome{Outcome: domain.OutcomeUnknown}
	start := s.o.Now()
	inv, code, _ := s.collectPorts(ctx, m, auth, pw)
	s.observe(catalog.PortsListening.Name, code, start)
	if code != "" {
		out.Reason = code
		if err := s.o.Store.MarkPortsError(context.WithoutCancel(ctx), m.ID, code); err != nil && !errors.Is(err, store.ErrNotFound) {
			s.o.Logger.ErrorContext(ctx, "причина неудачи проверки порта не записана", "machine_id", m.ID)
		}
		return out
	}
	if err := s.o.Store.ReplacePorts(context.WithoutCancel(ctx), m.ID, start.UTC(), inv); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.o.Logger.ErrorContext(ctx, "снимок портов после закрытия не сохранён", "machine_id", m.ID)
	}
	switch {
	case inv.ListensPort(req.Protocol, req.Port):
		out.Outcome = domain.OutcomeStillOpen
	case inv.Truncated:
		out.Reason = "snapshot_truncated" // снимок обрезан: «порта нет» может быть неверным
	default:
		out.Outcome = domain.OutcomeClosed
	}
	return out
}

func (s *Service) auditCloseResult(ctx context.Context, who Who, machineID, label string, o domain.PortCloseOutcome) {
	switch o.Outcome {
	case domain.OutcomeClosed:
		s.auditAction(ctx, who, machineID, domain.ActionPortClose, domain.ResultOK, "порт закрыт: "+label)
	case domain.OutcomeStillOpen:
		s.auditAction(ctx, who, machineID, domain.ActionPortClose, domain.ResultError, "остановка выполнена, порт остался открытым: "+label)
	default:
		s.auditAction(ctx, who, machineID, domain.ActionPortClose, domain.ResultOK,
			"остановка выполнена, проверка порта не удалась ("+o.Reason+"): "+label)
	}
}

// closeRefusal переводит отказ скрипта в ошибку и пишет аудит. Исход известен: ничего не остановлено.
func (s *Service) closeRefusal(ctx context.Context, who Who, machineID, action string, cmd domain.CommandResult) error {
	switch cmd.Status {
	case domain.CmdOwnerChanged:
		s.auditAction(ctx, who, machineID, action, domain.ResultError, "владелец порта изменился: "+cmd.Detail)
		return &ConflictError{Detail: "владелец порта изменился: процесс или служба не совпадают с ожидаемыми; обновите порты"}
	case domain.CmdNotListening:
		s.auditAction(ctx, who, machineID, action, domain.ResultError, "порт не слушается")
		return &ConflictError{Detail: "порт уже не слушается на машине; обновите порты"}
	case domain.CmdHasService:
		s.auditAction(ctx, who, machineID, action, domain.ResultError, "у процесса есть служба")
		return &ConflictError{Detail: "процесс принадлежит службе: закройте порт остановкой службы"}
	case domain.CmdProtected:
		s.auditAction(ctx, who, machineID, action, domain.ResultDenied, "защитный список (проверка на машине): "+cmd.Detail)
		return &domain.GuardError{Reason: "защитный список: порт, процесс или служба защищены (проверка на машине)"}
	case domain.CmdNotFound:
		s.auditAction(ctx, who, machineID, action, domain.ResultError, "службы нет на машине")
		return &ConflictError{Detail: "службы с таким именем нет на машине"}
	}
	s.auditAction(ctx, who, machineID, action, domain.ResultError, "отказ команды: "+cmd.Status+" "+cmd.Detail)
	return &CommandError{Code: cmd.Status}
}

// writeFailure выбирает ошибку записи по тому, что известно об исходе: команда отправлена, но ответа нет
// (обрыв, таймаут, чрезмерный вывод) — исход неизвестен; скрипт вернул ошибку или команда не дошла — действие
// не выполнено.
func (s *Service) writeFailure(ctx context.Context, who Who, machineID, action string, err error, code string) error {
	var se *sshx.Error
	if errors.As(err, &se) && se.Sent && se.Code != sshx.CodeScriptFailed {
		s.auditAction(ctx, who, machineID, action, domain.ResultError, "исход неизвестен: "+code)
		return &OutcomeUnknownError{Err: err}
	}
	s.auditAction(ctx, who, machineID, action, domain.ResultError, code)
	if errors.As(err, &se) && se.Code == sshx.CodeScriptFailed {
		return &CommandError{Err: err, Code: code}
	}
	return err
}

// StartService запускает службу по имени (команда записи service_start) — откат закрытия порта. Порядок защиты и
// аудита — как у ClosePort. После запуска снимок портов обновляется без шума: неудача обновления запуск не отменяет.
func (s *Service) StartService(ctx context.Context, who Who, m domain.Machine, name string) (state string, err error) {
	act := domain.ActionServiceStart
	label := "start " + name
	if err := s.o.Guard.AllowWrite(m); err != nil {
		s.auditAction(ctx, who, m.ID, act, domain.ResultDenied, "запрещено защитой: "+label)
		return "", &AuditedError{Err: err}
	}
	if err := domain.CheckServiceStart(name); err != nil {
		s.auditAction(ctx, who, m.ID, act, domain.ResultDenied, "защитный список: "+label)
		return "", &AuditedError{Err: err}
	}
	auth, pw, ok := s.authFor(m)
	if !ok {
		s.auditAction(ctx, who, m.ID, act, domain.ResultError, "SSH не настроен")
		return "", &AuditedError{Err: ErrNotConfigured}
	}
	unlock, err := s.locks.lock(ctx, m.ID)
	if err != nil {
		return "", err
	}
	defer unlock()
	inv, err := catalog.ServiceStart.Invoke(map[string]string{catalog.ParamServiceName: name})
	if err != nil {
		s.auditAction(ctx, who, m.ID, act, domain.ResultError, "параметры команды не прошли проверку")
		return "", &AuditedError{Err: fmt.Errorf("запуск службы: %w", err)}
	}
	s.auditAction(ctx, who, m.ID, act, domain.ResultOK, "начато: "+label)

	start := s.o.Now()
	res, err := s.o.Transport.Run(inv.Command.Own(ctx), target(m, auth, pw, m.SSHHostKeySHA256), inv.Command.Script, inv.Params)
	s.pinHostKey(ctx, m, res)
	if err != nil {
		code := codeOf(err)
		s.observe(inv.Command.Name, code, start)
		return "", &AuditedError{Err: s.writeFailure(ctx, who, m.ID, act, err, code)}
	}
	cmd, perr := domain.ParseCommandResult(res.Stdout)
	if perr != nil {
		s.observe(inv.Command.Name, domain.StatusErrBadOutput, start)
		s.auditAction(ctx, who, m.ID, act, domain.ResultError, "исход неизвестен: "+domain.StatusErrBadOutput)
		return "", &AuditedError{Err: &OutcomeUnknownError{Err: perr}}
	}
	if cmd.Status != domain.CmdStarted && cmd.Status != domain.CmdAlreadyRunning {
		s.observe(inv.Command.Name, "refused_"+cmd.Status, start)
		return "", &AuditedError{Err: s.closeRefusal(ctx, who, m.ID, act, cmd)}
	}
	s.observe(inv.Command.Name, "", start)
	s.auditAction(ctx, who, m.ID, act, domain.ResultOK, "служба запущена: "+name+" ("+cmd.Status+")")
	s.refreshPortsQuietly(ctx, m, auth, pw)
	return cmd.Status, nil
}

// refreshPortsQuietly обновляет снимок портов после запуска службы: ошибки только в журнал, без аудита.
func (s *Service) refreshPortsQuietly(ctx context.Context, m domain.Machine, auth sshx.Auth, pw string) {
	start := s.o.Now()
	inv, code, _ := s.collectPorts(ctx, m, auth, pw)
	s.observe(catalog.PortsListening.Name, code, start)
	if code != "" {
		return
	}
	if err := s.o.Store.ReplacePorts(context.WithoutCancel(ctx), m.ID, start.UTC(), inv); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.o.Logger.ErrorContext(ctx, "снимок портов после запуска службы не сохранён", "machine_id", m.ID)
	}
}

// auditAction пишет запись об обращении к машине. Значений полей запроса, списков и вывода скриптов в ней нет:
// для записи — протокол, порт, действие и имя службы (прошли проверку формы).
func (s *Service) auditAction(ctx context.Context, who Who, machineID, action, result, detail string) {
	rec := domain.AuditRecord{Actor: who.Actor, Caller: who.Caller, Action: action, MachineID: machineID, Result: result,
		Detail: detail, RequestID: who.RequestID}
	if err := s.o.Store.AppendAudit(context.WithoutCancel(ctx), rec, s.o.Now()); err != nil {
		s.o.Logger.ErrorContext(ctx, "запись об обращении к машине не попала в аудит", "machine_id", machineID, "action", action,
			"err", err.Error())
	}
}
