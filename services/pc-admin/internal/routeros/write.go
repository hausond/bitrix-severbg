package routeros

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Запись на роутеры (шаг 10.19b/c). Всё, что уходит на роутер, собирается здесь из проверенных значений
// (domain.*Request) и строго заданных шаблонов: пользовательский текст в команду не попадает. Порядок каждого
// действия — один SSH-сеанс:
//
//	вход → сведения о роутере → проверка (print) → [уже выполнено? сухой прогон?] → снимок конфигурации «до»
//	→ команда записи → проверка результата (print).
//
// Формат вывода RouterOS 6 и 7 разбирается терпимо; каждое место, где команда или вывод не подтверждены документацией,
// помечено «проверить на тестовом роутере».

// WriteOutcome — итог действия записи.
type WriteOutcome struct {
	// Status — domain.WriteApplied, WriteAlreadyApplied, WriteDryRun или WritePending.
	Status string
	// ObjectID — номер созданного объекта RouterOS (add), если роутер его напечатал.
	ObjectID string
	// Items — итог по каждому элементу (сервисы): applied, already_applied или absent.
	Items map[string]string
}

// WriteHooks — обратные вызовы, которые сервис подставляет в сеанс записи.
type WriteHooks struct {
	// Snapshot вызывается после проверки и до записи с текстом конфигурации `/export hide-sensitive`. Ошибка отменяет
	// запись: без снимка «до» на роутере ничего не меняется.
	Snapshot func(ctx context.Context, text string, info Info) error
	// PostChange вызывается в конце сеанса, если на роутер отправлялась хотя бы одна команда записи (в том числе с
	// неизвестным исходом), с текстом конфигурации после изменения (шаг 10.18c): ожидаемое изменение не должно
	// считаться внешним при следующем плановом снимке. Выполняется по возможности: ошибка снимка или сохранения на
	// итог операции не влияет. nil — снимок после записи не снимается.
	PostChange func(ctx context.Context, text string, info Info) error
	// Backup сохраняет скачанный бинарный бэкап (шаг 10.22). Ошибка отменяет бэкап: файл на роутере удаляется.
	Backup func(ctx context.Context, b BackupData) error
}

// SnapshotError — снимок конфигурации «до» не получен или не сохранён; запись не выполнялась.
type SnapshotError struct{ Err error }

func (e *SnapshotError) Error() string {
	return "снимок конфигурации до изменения не получен"
}

// Unwrap возвращает причину.
func (e *SnapshotError) Unwrap() error { return e.Err }

// UnknownOutcomeError — команда записи отправлена, ответа нет (обрыв, таймаут): результат неизвестен. Слепой повтор
// не выполняется: сначала «Обновить данные» и проверка состояния.
type UnknownOutcomeError struct{ Err error }

func (e *UnknownOutcomeError) Error() string {
	return "исход записи на роутере неизвестен"
}

// Unwrap возвращает причину обрыва.
func (e *UnknownOutcomeError) Unwrap() error { return e.Err }

// VerifyError — команда записи выполнена без ошибки, но проверка (print) не подтвердила результат. Откат не
// выполняется: состояние нужно посмотреть на роутере.
type VerifyError struct{}

func (*VerifyError) Error() string {
	return "проверка после записи не подтвердила результат"
}

// Writer — действия записи на роутеры. Реализация — Client. Каждое — один SSH-сеанс.
type Writer interface {
	DHCPLease(ctx context.Context, t Target, req domain.DHCPLeaseRequest, h WriteHooks) (WriteResult, error)
	// ClientComment — смена comment аренды DHCP по MAC (название устройства). Без снимка конфигурации «до».
	ClientComment(ctx context.Context, t Target, req domain.ClientCommentRequest) (WriteResult, error)
	NATForward(ctx context.Context, t Target, req domain.NATForwardRequest, h WriteHooks) (WriteResult, error)
	DisableServices(ctx context.Context, t Target, req domain.DisableServicesRequest, h WriteHooks) (WriteResult, error)
	// FilterRule — правило firewall filter (шаг 10.20).
	FilterRule(ctx context.Context, t Target, req domain.FilterRuleRequest, h WriteHooks) (WriteResult, error)
	// AddressEntry — запись адресного списка (шаг 10.20).
	AddressEntry(ctx context.Context, t Target, req domain.AddrEntryRequest, h WriteHooks) (WriteResult, error)
	// Установка доступа по ключу и ограничение SSH (access.go).
	InstallAccess(ctx context.Context, t Target, spec AccessSpec, h WriteHooks) (WriteResult, error)
	RollbackAccess(ctx context.Context, t Target) (Result, error)
	RestrictSSH(ctx context.Context, t Target, spec RestrictSpec, h WriteHooks) (RestrictResult, error)
	ConfirmRestrict(ctx context.Context, t Target, sources []string) (WriteResult, error)
}

// WriteResult — итог записи вместе со сведениями о входе.
type WriteResult struct {
	Result
	WriteOutcome
}

var _ Writer = (*Client)(nil)

// rw — то, что нужно операциям записи от сеанса. Реализация — wsession; тесты подставляют заглушку.
type rw interface {
	// Read выполняет команду чтения; отказ роутера — *Error{CodeCommandFailed}.
	Read(cmd string) (string, error)
	// Write выполняет команду записи. Вывод — пусто или (если expectID) номер объекта вида «*1A»; любой другой вывод —
	// отказ (*Error{CodeCommandFailed}); обрыв после отправки — *UnknownOutcomeError.
	Write(cmd string, expectID bool) (string, error)
	// Snapshot снимает конфигурацию «до» и передаёт её в WriteHooks.Snapshot.
	Snapshot() error
	Info() Info
}

type wsession struct {
	c      *Client
	ctx    context.Context
	client *ssh.Client
	info   Info
	hooks  WriteHooks
	budget int
	// wrote — на роутер отправлена команда записи (даже если исход неизвестен).
	wrote bool
}

func (s *wsession) Info() Info { return s.info }

func (s *wsession) Read(cmd string) (string, error) {
	o, e, err := s.c.exec(s.ctx, s.client, cmd, s.budget)
	s.budget -= len(o) + len(e)
	if err != nil {
		return "", err
	}
	out := CleanOutput(o)
	if routerFailure(out) != failNone {
		return "", &Error{Code: CodeCommandFailed}
	}
	return out, nil
}

var objIDOutRe = regexp.MustCompile(`^\*[0-9A-Fa-f]{1,8}$`)

func (s *wsession) Write(cmd string, expectID bool) (string, error) {
	o, e, sent, err := s.c.execWrite(s.ctx, s.client, cmd)
	if sent {
		s.wrote = true
	}
	out := strings.TrimSpace(CleanOutput(o))
	switch {
	case err != nil && sent:
		var ee *ssh.ExitError
		if errors.As(err, &ee) && ee.ExitStatus() != 0 {
			return "", &Error{Code: CodeCommandFailed}
		}
		return "", &UnknownOutcomeError{Err: err}
	case err != nil:
		return "", &Error{Code: CodeCommandFailed, Err: err}
	case out == "" && strings.TrimSpace(CleanOutput(e)) == "":
		return "", nil
	case expectID && objIDOutRe.MatchString(out):
		return out, nil
	}
	return "", &Error{Code: CodeCommandFailed}
}

// execWrite — exec для команды записи: помимо вывода сообщает, была ли команда отправлена на роутер (sent). Ошибка
// до отправки (канал не открылся) — запись точно не выполнялась; после — исход неизвестен, пока роутер не ответил
// кодом выхода.
func (c *Client) execWrite(ctx context.Context, client *ssh.Client, cmd string) (out, errOut []byte, sent bool, _ error) {
	sess, err := client.NewSession()
	if err != nil {
		return nil, nil, false, err
	}
	defer sess.Close()
	cctx, cancel := context.WithTimeout(ctx, c.cfg.CmdTimeout)
	defer cancel()
	var tooLarge atomic.Bool
	ob := &capBuffer{max: 4 << 10, onFull: func() { tooLarge.Store(true); cancel() }}
	eb := &capBuffer{max: 4 << 10, onFull: func() {}}
	sess.Stdout, sess.Stderr = ob, eb
	if err := sess.Start(cmd); err != nil {
		return nil, nil, false, err
	}
	done := make(chan error, 1)
	go func() { done <- sess.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-cctx.Done():
		_ = sess.Close()
		<-done
		waitErr = cctx.Err()
	}
	if tooLarge.Load() && waitErr == nil {
		waitErr = errors.New("вывод команды записи слишком велик")
	}
	return ob.Bytes(), eb.Bytes(), true, waitErr
}

// Snapshot снимает `/export hide-sensitive` (те же команды, что у снятия конфигурации по запросу) и передаёт текст
// в WriteHooks.Snapshot. Без обратного вызова запись не выполняется.
func (s *wsession) Snapshot() error {
	if s.hooks.Snapshot == nil {
		return &SnapshotError{Err: errors.New("не задан сохранитель снимков")}
	}
	var text string
	var last error = &Error{Code: CodeCommandFailed}
	for _, cmd := range ExportCommands(s.info.Version) {
		o, _, err := s.c.execWith(s.ctx, s.client, cmd, s.c.cfg.ExportMaxBytes, s.c.cfg.ExportTimeout)
		if err != nil {
			last = err
			var re *Error
			if errors.As(err, &re) && re.Code == CodeCommandFailed {
				continue
			}
			return &SnapshotError{Err: err}
		}
		out := CleanOutput(o)
		if routerFailure(out) != failNone || strings.TrimSpace(out) == "" {
			last = &Error{Code: CodeCommandFailed}
			continue
		}
		text = out
		last = nil
		break
	}
	if last != nil {
		return &SnapshotError{Err: last}
	}
	if err := s.hooks.Snapshot(s.ctx, text, s.info); err != nil {
		return &SnapshotError{Err: err}
	}
	return nil
}

// writeSession — вход, сведения о роутере и fn с сеансом записи. Срок — снимок плюс обычный сеанс.
func (c *Client) writeSession(ctx context.Context, t Target, h WriteHooks, fn func(x *wsession) error) (Result, error) {
	timeout := 2*c.cfg.ExportTimeout + c.cfg.SessionTimeout + c.cfg.DialTimeout
	return c.session(ctx, t, timeout, func(sctx context.Context, client *ssh.Client, res *Result) error {
		x := &wsession{c: c, ctx: sctx, client: client, info: res.Info, hooks: h, budget: c.cfg.MaxOutput * 4}
		err := fn(x)
		if x.wrote && h.PostChange != nil && sctx.Err() == nil {
			x.snapshotAfter()
		}
		return err
	})
}

// snapshotAfter — снимок конфигурации после записи (по возможности, ошибки не возвращаются).
func (s *wsession) snapshotAfter() {
	text, err := s.c.exportText(s.ctx, s.client, s.info.Version)
	if err != nil {
		return
	}
	_ = s.hooks.PostChange(s.ctx, text, s.info)
}

// recs — записи terse из вывода (пустые отбрасываются).
func recs(out string) []record {
	var rs []record
	for _, r := range splitRecords(out) {
		if len(r.kv) > 0 {
			rs = append(rs, r)
		}
	}
	return rs
}

// refuse — отказ записи до выполнения команды.
func refuse(code, detail string) error { return &domain.WriteRefusal{Code: code, Detail: detail} }

// DHCPLease выполняет действие над арендой DHCP.
func (c *Client) DHCPLease(ctx context.Context, t Target, req domain.DHCPLeaseRequest, h WriteHooks) (WriteResult, error) {
	var out WriteOutcome
	res, err := c.writeSession(ctx, t, h, func(x *wsession) (err error) { out, err = doDHCPLease(x, req); return })
	return WriteResult{Result: res, WriteOutcome: out}, err
}

// ClientComment меняет comment аренды DHCP устройства (по MAC). Снимок конфигурации не снимается: меняется один
// текстовый параметр одной аренды.
func (c *Client) ClientComment(ctx context.Context, t Target, req domain.ClientCommentRequest) (WriteResult, error) {
	var out WriteOutcome
	res, err := c.writeSession(ctx, t, WriteHooks{}, func(x *wsession) (err error) { out, err = doClientComment(x, req); return })
	return WriteResult{Result: res, WriteOutcome: out}, err
}

// NATForward выполняет действие над правилом проброса.
func (c *Client) NATForward(ctx context.Context, t Target, req domain.NATForwardRequest, h WriteHooks) (WriteResult, error) {
	var out WriteOutcome
	res, err := c.writeSession(ctx, t, h, func(x *wsession) (err error) { out, err = doNATForward(x, req); return })
	return WriteResult{Result: res, WriteOutcome: out}, err
}

// DisableServices отключает лишние сервисы RouterOS.
func (c *Client) DisableServices(ctx context.Context, t Target, req domain.DisableServicesRequest, h WriteHooks) (WriteResult, error) {
	var out WriteOutcome
	res, err := c.writeSession(ctx, t, h, func(x *wsession) (err error) { out, err = doDisableServices(x, req); return })
	return WriteResult{Result: res, WriteOutcome: out}, err
}

// ---- DHCP ----

// leaseProps — колонки аренды без «.id»: RouterOS 7.14+ отвечает «input does not match any value of value-name» на «.id»
// в proplist (проверено на живом роутере 2026-11-13). Аренда задаётся парой «адрес + MAC», номера объектов `*1A` не
// используются ни в чтении, ни в записи.
const leaseProps = "proplist=address,mac-address,server,dynamic,disabled"

func leaseByAddrCmd(addr string) string {
	return "/ip dhcp-server lease print terse without-paging " + leaseProps + " where address=" + addr
}

// leaseByMACCmd — аренды устройства по MAC; адрес нужной сверяется в коде (составной фильтр where на живых RouterOS
// не проверен). Комментарии аренд не читаются.
func leaseByMACCmd(mac string) string {
	return "/ip dhcp-server lease print terse without-paging " + leaseProps + " where mac-address=" + mac
}

func dhcpServerCmd(name string) string {
	return "/ip dhcp-server print terse without-paging proplist=name where name=" + name
}
func leaseAddCmd(r domain.DHCPLeaseRequest) string {
	return "/ip dhcp-server lease add address=" + r.Address + " mac-address=" + r.MAC + " server=" + r.Server
}

// leaseSelector — выбор аренды для команд записи: по MAC и адресу (номера объектов не используются).
func leaseSelector(addr, mac string) string {
	return "[find where mac-address=" + mac + " address=" + addr + "]"
}
func leaseVerbCmd(verb, addr, mac string) string {
	return "/ip dhcp-server lease " + verb + " numbers=" + leaseSelector(addr, mac)
}

// leaseCommentByMACCmd — аренда по MAC с комментарием. «.id» в proplist RouterOS 7 не принимает, поэтому идентификатор
// не читается: запись идёт через find по тому же MAC.
func leaseCommentByMACCmd(mac string) string {
	return "/ip dhcp-server lease print terse without-paging proplist=address,mac-address,comment,dynamic,disabled where mac-address=" + mac
}
func leaseSetCommentCmd(mac, comment string) string {
	return "/ip dhcp-server lease set numbers=[find where mac-address=" + mac + "] comment=\"" + comment + "\""
}

// oneRec — первая запись вывода.
func oneRec(x rw, cmd string) (record, bool, error) {
	out, err := x.Read(cmd)
	if err != nil {
		return record{}, false, err
	}
	rs := recs(out)
	if len(rs) == 0 {
		return record{}, false, nil
	}
	return rs[0], true, nil
}

// leaseByAddrMAC — аренды с таким адресом и MAC: читаются по MAC, адрес сверяется в коде. Возвращает первую запись и
// их число (0 — аренды нет, больше одной — отказ: непонятно, какую менять).
func leaseByAddrMAC(x rw, addr, mac string) (record, int, error) {
	out, err := x.Read(leaseByMACCmd(mac))
	if err != nil {
		return record{}, 0, err
	}
	hit, n := record{}, 0
	for _, r := range recs(out) {
		if r.kv["address"] == addr {
			hit, n = r, n+1
		}
	}
	return hit, n, nil
}

func isDynamic(r record) bool  { return r.yes("dynamic", 'D') }
func isDisabled(r record) bool { return r.yes("disabled", 'X') }

func doDHCPLease(x rw, req domain.DHCPLeaseRequest) (WriteOutcome, error) {
	already := func(st string) (WriteOutcome, error) { return WriteOutcome{Status: st}, nil }
	var (
		cmd    string
		verify func() (bool, error)
	)
	if req.Action == domain.LeaseAdd {
		if _, ok, err := oneRec(x, dhcpServerCmd(req.Server)); err != nil {
			return WriteOutcome{}, err
		} else if !ok {
			return WriteOutcome{}, refuse(domain.RefuseNotFound, "DHCP-сервер с таким именем не найден")
		}
		byAddr, err := x.Read(leaseByAddrCmd(req.Address))
		if err != nil {
			return WriteOutcome{}, err
		}
		byMAC, err := x.Read(leaseByMACCmd(req.MAC))
		if err != nil {
			return WriteOutcome{}, err
		}
		all := append(recs(byAddr), recs(byMAC)...)
		if len(all) > 0 {
			same := true
			for _, r := range all {
				same = same && r.kv["address"] == req.Address && strings.EqualFold(r.kv["mac-address"], req.MAC) &&
					r.kv["server"] == req.Server && !isDynamic(r)
			}
			if same {
				return already(domain.WriteAlreadyApplied)
			}
			return WriteOutcome{}, refuse(domain.RefuseConflict, "адрес или MAC уже заняты другой арендой")
		}
		return runWrite(x, req.DryRun, leaseAddCmd(req), true, func() (bool, error) {
			out, err := x.Read(leaseByAddrCmd(req.Address))
			if err != nil {
				return false, err
			}
			for _, r := range recs(out) {
				if strings.EqualFold(r.kv["mac-address"], req.MAC) && !isDynamic(r) {
					return true, nil
				}
			}
			return false, nil
		})
	}
	rec, hits, err := leaseByAddrMAC(x, req.Address, req.MAC)
	if err != nil {
		return WriteOutcome{}, err
	}
	switch {
	case hits == 0:
		if req.Action == domain.LeaseDelete {
			return already(domain.WriteAlreadyApplied)
		}
		return WriteOutcome{}, refuse(domain.RefuseNotFound, "аренда с таким адресом и MAC не найдена")
	case hits > 1:
		return WriteOutcome{}, refuse(domain.RefuseConflict, "на роутере несколько аренд с таким адресом и MAC: правка в Winbox")
	}
	switch req.Action {
	case domain.LeaseMakeStatic:
		if !isDynamic(rec) {
			return already(domain.WriteAlreadyApplied)
		}
		cmd = leaseVerbCmd("make-static", req.Address, req.MAC)
		verify = func() (bool, error) {
			r, n, err := leaseByAddrMAC(x, req.Address, req.MAC)
			return n == 1 && !isDynamic(r), err
		}
	case domain.LeaseDisable, domain.LeaseEnable:
		want := req.Action == domain.LeaseDisable
		if isDisabled(rec) == want {
			return already(domain.WriteAlreadyApplied)
		}
		cmd = leaseVerbCmd(req.Action, req.Address, req.MAC)
		verify = func() (bool, error) {
			r, n, err := leaseByAddrMAC(x, req.Address, req.MAC)
			return n == 1 && isDisabled(r) == want, err
		}
	case domain.LeaseDelete:
		cmd = leaseVerbCmd("remove", req.Address, req.MAC)
		verify = func() (bool, error) {
			_, n, err := leaseByAddrMAC(x, req.Address, req.MAC)
			return n == 0, err
		}
	}
	return runWrite(x, req.DryRun, cmd, false, verify)
}

// runWrite — общий хвост действия: сухой прогон, снимок «до», команда записи, проверка результата.
func runWrite(x rw, dryRun bool, cmd string, expectID bool, verify func() (bool, error)) (WriteOutcome, error) {
	if dryRun {
		return WriteOutcome{Status: domain.WriteDryRun}, nil
	}
	if err := x.Snapshot(); err != nil {
		return WriteOutcome{}, err
	}
	id, err := x.Write(cmd, expectID)
	if err != nil {
		return WriteOutcome{}, err
	}
	ok, err := verify()
	if err != nil {
		var re *Error
		if errors.As(err, &re) && re.Code == CodeCommandFailed {
			return WriteOutcome{}, &VerifyError{}
		}
		return WriteOutcome{}, err
	}
	if !ok {
		return WriteOutcome{}, &VerifyError{}
	}
	return WriteOutcome{Status: domain.WriteApplied, ObjectID: id}, nil
}

// ---- NAT ----

// natProps — колонки правила без «.id»: RouterOS 7.14+ его в proplist не принимает. Правило опознаётся меткой сервиса
// pcadmin:<8 hex>, которая детерминирована от параметров; номера объектов `*1A` не используются.
const natProps = "proplist=chain,action,protocol,dst-port,to-addresses,to-ports,in-interface,disabled,comment"

func natByLabelCmd(label string) string {
	return "/ip firewall nat print terse without-paging " + natProps + ` where comment="` + label + `"`
}

// NatOwnedListCmd — правила только с меткой сервиса: чужие комментарии не читаются и не возвращаются.
const NatOwnedListCmd = "/ip firewall nat print terse without-paging " + natProps + ` where comment~"^pcadmin:"`

func ifaceCmd(name string) string {
	return "/interface print terse without-paging proplist=name where name=" + name
}
func natAddCmd(r domain.NATForwardRequest) string {
	cmd := "/ip firewall nat add chain=dstnat action=dst-nat protocol=" + r.Protocol + " dst-port=" + r.DstPortString() +
		" to-addresses=" + r.ToAddress
	if r.ToPort > 0 {
		cmd += " to-ports=" + strconv.Itoa(r.ToPort)
	}
	if r.InInterface != "" {
		cmd += " in-interface=" + r.InInterface
	}
	return cmd + " comment=" + r.Label()
}

// natVerbCmd — действие над правилом по метке (номера объектов не используются).
func natVerbCmd(verb, label string) string {
	return "/ip firewall nat " + verb + ` numbers=[find where comment="` + label + `"]`
}

func natMatches(r record, q domain.NATForwardRequest) bool {
	toPort := r.kv["to-ports"]
	return r.kv["chain"] == "dstnat" && r.kv["action"] == "dst-nat" && r.kv["protocol"] == q.Protocol &&
		r.kv["dst-port"] == q.DstPortString() && r.kv["to-addresses"] == q.ToAddress &&
		(toPort == "" && q.ToPort == 0 || toPort == strconv.Itoa(q.ToPort)) && r.kv["in-interface"] == q.InInterface
}

func doNATForward(x rw, req domain.NATForwardRequest) (WriteOutcome, error) {
	already := func(st string) (WriteOutcome, error) { return WriteOutcome{Status: st}, nil }
	if req.Action == domain.NATAdd {
		if req.InInterface != "" {
			if _, ok, err := oneRec(x, ifaceCmd(req.InInterface)); err != nil {
				return WriteOutcome{}, err
			} else if !ok {
				return WriteOutcome{}, refuse(domain.RefuseNotFound, "интерфейс с таким именем не найден")
			}
		}
		out, err := x.Read(natByLabelCmd(req.Label()))
		if err != nil {
			return WriteOutcome{}, err
		}
		if rs := recs(out); len(rs) > 0 {
			for _, r := range rs {
				if !natMatches(r, req) {
					return WriteOutcome{}, refuse(domain.RefuseConflict, "правило с такой меткой уже есть и отличается от запрошенного")
				}
			}
			return already(domain.WriteAlreadyApplied)
		}
		return runWrite(x, req.DryRun, natAddCmd(req), true, func() (bool, error) {
			out, err := x.Read(natByLabelCmd(req.Label()))
			if err != nil {
				return false, err
			}
			rs := recs(out)
			return len(rs) == 1 && natMatches(rs[0], req), nil
		})
	}
	out, err := x.Read(natByLabelCmd(req.RuleLabel))
	if err != nil {
		return WriteOutcome{}, err
	}
	rs := recs(out)
	switch {
	case len(rs) == 0:
		if req.Action == domain.NATDelete {
			return already(domain.WriteAlreadyApplied)
		}
		return WriteOutcome{}, refuse(domain.RefuseNotFound, "правило с такой меткой не найдено")
	case len(rs) > 1:
		return WriteOutcome{}, refuse(domain.RefuseConflict, "на роутере несколько правил с такой меткой: правка в Winbox")
	}
	rec := rs[0]
	switch req.Action {
	case domain.NATDisable, domain.NATEnable:
		want := req.Action == domain.NATDisable
		if isDisabled(rec) == want {
			return already(domain.WriteAlreadyApplied)
		}
		return runWrite(x, req.DryRun, natVerbCmd(req.Action, req.RuleLabel), false, func() (bool, error) {
			r, ok, err := oneRec(x, natByLabelCmd(req.RuleLabel))
			return ok && isDisabled(r) == want, err
		})
	default: // delete
		return runWrite(x, req.DryRun, natVerbCmd("remove", req.RuleLabel), false, func() (bool, error) {
			_, ok, err := oneRec(x, natByLabelCmd(req.RuleLabel))
			return !ok, err
		})
	}
}

// OwnedNATResult — правила dstnat с меткой сервиса и сведения о входе.
type OwnedNATResult struct {
	Result
	Rules []domain.NATRule
}

// OwnedNAT читает правила NAT с меткой сервиса: один сеанс, только свои правила. Фильтр — по метке; записи, где
// комментарий не совпал с шаблоном, отбрасываются (чужие комментарии не возвращаются).
func (c *Client) OwnedNAT(ctx context.Context, t Target) (OwnedNATResult, error) {
	var rules []domain.NATRule
	res, err := c.session(ctx, t, c.cfg.SessionTimeout+c.cfg.DialTimeout, func(sctx context.Context, client *ssh.Client, r *Result) error {
		s := &wsession{c: c, ctx: sctx, client: client, info: r.Info, budget: c.cfg.MaxOutput}
		out, err := s.Read(NatOwnedListCmd)
		if err != nil {
			return err
		}
		for _, rec := range recs(out) {
			label := rec.kv["comment"]
			if domain.CheckNATLabel("label", label) != nil {
				continue
			}
			rules = append(rules, domain.NATRule{
				Label:       label,
				Chain:       rec.kv["chain"],
				Action:      rec.kv["action"],
				Protocol:    rec.kv["protocol"],
				DstPort:     rec.kv["dst-port"],
				ToAddresses: rec.kv["to-addresses"],
				ToPorts:     rec.kv["to-ports"],
				InInterface: rec.kv["in-interface"],
				Disabled:    isDisabled(rec),
			})
		}
		return nil
	})
	return OwnedNATResult{Result: res, Rules: rules}, err
}

// ---- Сервисы ----

func serviceGetCmd(name string) string {
	return "/ip service print terse without-paging proplist=name,disabled where name=" + name
}
func serviceDisableCmd(name string) string { return "/ip service set " + name + " disabled=yes" }

func doDisableServices(x rw, req domain.DisableServicesRequest) (WriteOutcome, error) {
	items := map[string]string{}
	var todo []string
	for _, name := range req.Services {
		rec, found, err := oneRec(x, serviceGetCmd(name))
		if err != nil {
			return WriteOutcome{}, err
		}
		switch {
		case !found:
			items[name] = "absent"
		case isDisabled(rec):
			items[name] = domain.WriteAlreadyApplied
		default:
			items[name] = domain.WriteApplied
			todo = append(todo, name)
		}
	}
	if len(todo) == 0 {
		return WriteOutcome{Status: domain.WriteAlreadyApplied, Items: items}, nil
	}
	if req.DryRun {
		return WriteOutcome{Status: domain.WriteDryRun, Items: items}, nil
	}
	if err := x.Snapshot(); err != nil {
		return WriteOutcome{}, err
	}
	for _, name := range todo {
		if _, err := x.Write(serviceDisableCmd(name), false); err != nil {
			return WriteOutcome{Items: items}, err
		}
	}
	for _, name := range todo {
		rec, found, err := oneRec(x, serviceGetCmd(name))
		if err != nil || !found || !isDisabled(rec) {
			return WriteOutcome{Items: items}, &VerifyError{}
		}
	}
	return WriteOutcome{Status: domain.WriteApplied, Items: items}, nil
}

// doClientComment — смена comment аренды DHCP: аренда ищется по MAC (одна), совпадающий комментарий — already_applied.
// Название подставляется в команду только после проверки domain.CheckClientComment и только в кавычках.
func doClientComment(x rw, req domain.ClientCommentRequest) (WriteOutcome, error) {
	out, err := x.Read(leaseCommentByMACCmd(req.MAC))
	if err != nil {
		return WriteOutcome{}, err
	}
	rs := recs(out)
	switch {
	case len(rs) == 0:
		return WriteOutcome{}, refuse(domain.RefuseNotFound, "у устройства нет аренды DHCP на этом роутере")
	case len(rs) > 1:
		return WriteOutcome{}, refuse(domain.RefuseConflict, "у устройства несколько аренд DHCP: название меняется в Winbox")
	}
	if rs[0].kv["comment"] == req.Comment {
		return WriteOutcome{Status: domain.WriteAlreadyApplied}, nil
	}
	return runWriteNoSnapshot(x, req.DryRun, leaseSetCommentCmd(req.MAC, req.Comment), func() (bool, error) {
		o, err := x.Read(leaseCommentByMACCmd(req.MAC))
		if err != nil {
			return false, err
		}
		vs := recs(o)
		return len(vs) == 1 && vs[0].kv["comment"] == req.Comment, nil
	}, "")
}

// runWriteNoSnapshot — runWrite без снимка конфигурации «до» (для безобидных правок одного текстового поля).
func runWriteNoSnapshot(x rw, dryRun bool, cmd string, verify func() (bool, error), objectID string) (WriteOutcome, error) {
	if dryRun {
		return WriteOutcome{Status: domain.WriteDryRun, ObjectID: objectID}, nil
	}
	if _, err := x.Write(cmd, false); err != nil {
		return WriteOutcome{}, err
	}
	ok, err := verify()
	if err != nil {
		var re *Error
		if errors.As(err, &re) && re.Code == CodeCommandFailed {
			return WriteOutcome{}, &VerifyError{}
		}
		return WriteOutcome{}, err
	}
	if !ok {
		return WriteOutcome{}, &VerifyError{}
	}
	return WriteOutcome{Status: domain.WriteApplied, ObjectID: objectID}, nil
}

// ---- Firewall filter и address-list (шаг 10.20) ----

// FilterRule выполняет действие над своим правилом firewall filter.
func (c *Client) FilterRule(ctx context.Context, t Target, req domain.FilterRuleRequest, h WriteHooks) (WriteResult, error) {
	var out WriteOutcome
	res, err := c.writeSession(ctx, t, h, func(x *wsession) (err error) { out, err = doFilterRule(x, req); return })
	return WriteResult{Result: res, WriteOutcome: out}, err
}

// AddressEntry добавляет или удаляет запись адресного списка.
func (c *Client) AddressEntry(ctx context.Context, t Target, req domain.AddrEntryRequest, h WriteHooks) (WriteResult, error) {
	var out WriteOutcome
	res, err := c.writeSession(ctx, t, h, func(x *wsession) (err error) { out, err = doAddrEntry(x, req); return })
	return WriteResult{Result: res, WriteOutcome: out}, err
}
