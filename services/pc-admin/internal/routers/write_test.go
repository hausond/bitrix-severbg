package routers

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routerkeys"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/store"
)

// fakeWriter — поддельный исполнитель записи: запоминает вызовы, вызывает обратный вызов снимка, как настоящий.
type fakeWriter struct {
	mu       sync.Mutex
	calls    []string
	targets  []routeros.Target
	specs    []routeros.AccessSpec
	snapText string
	doSnap   bool
	// postText — снимок после записи (шаг 10.18c): не пусто — вызывается PostChange, как у настоящего сеанса.
	postText  string
	res       routeros.Result
	outcome   routeros.WriteOutcome
	err       error
	restrict  routeros.RestrictResult
	confirmFn func() (routeros.WriteOutcome, error)
	rollbacks int
}

func (f *fakeWriter) rec(name string, t routeros.Target) {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	f.targets = append(f.targets, t)
	f.mu.Unlock()
}

func (f *fakeWriter) run(name string, t routeros.Target, h routeros.WriteHooks) (routeros.WriteResult, error) {
	f.rec(name, t)
	if f.doSnap && h.Snapshot != nil {
		if err := h.Snapshot(context.Background(), f.snapText, f.res.Info); err != nil {
			return routeros.WriteResult{Result: f.res}, &routeros.SnapshotError{Err: err}
		}
	}
	if f.postText != "" && h.PostChange != nil {
		_ = h.PostChange(context.Background(), f.postText, f.res.Info)
	}
	return routeros.WriteResult{Result: f.res, WriteOutcome: f.outcome}, f.err
}

func (f *fakeWriter) DHCPLease(_ context.Context, t routeros.Target, _ domain.DHCPLeaseRequest, h routeros.WriteHooks) (routeros.WriteResult, error) {
	return f.run("dhcp", t, h)
}
func (f *fakeWriter) NATForward(_ context.Context, t routeros.Target, _ domain.NATForwardRequest, h routeros.WriteHooks) (routeros.WriteResult, error) {
	return f.run("nat", t, h)
}

func (f *fakeWriter) FilterRule(_ context.Context, t routeros.Target, _ domain.FilterRuleRequest, h routeros.WriteHooks) (routeros.WriteResult, error) {
	return f.run("filter", t, h)
}

func (f *fakeWriter) AddressEntry(_ context.Context, t routeros.Target, _ domain.AddrEntryRequest, h routeros.WriteHooks) (routeros.WriteResult, error) {
	return f.run("addr", t, h)
}
func (f *fakeWriter) DisableServices(_ context.Context, t routeros.Target, _ domain.DisableServicesRequest, h routeros.WriteHooks) (routeros.WriteResult, error) {
	return f.run("services", t, h)
}
func (f *fakeWriter) InstallAccess(_ context.Context, t routeros.Target, spec routeros.AccessSpec, h routeros.WriteHooks) (routeros.WriteResult, error) {
	f.mu.Lock()
	f.specs = append(f.specs, spec)
	f.mu.Unlock()
	return f.run("install", t, h)
}
func (f *fakeWriter) RollbackAccess(_ context.Context, t routeros.Target) (routeros.Result, error) {
	f.rec("rollback", t)
	f.mu.Lock()
	f.rollbacks++
	f.mu.Unlock()
	return f.res, nil
}
func (f *fakeWriter) RestrictSSH(_ context.Context, t routeros.Target, _ routeros.RestrictSpec, h routeros.WriteHooks) (routeros.RestrictResult, error) {
	f.rec("restrict", t)
	r := f.restrict
	r.Result = f.res
	return r, f.err
}
func (f *fakeWriter) ConfirmRestrict(_ context.Context, t routeros.Target, _ []string) (routeros.WriteResult, error) {
	f.rec("confirm", t)
	if f.confirmFn != nil {
		o, err := f.confirmFn()
		return routeros.WriteResult{Result: f.res, WriteOutcome: o}, err
	}
	return routeros.WriteResult{Result: f.res, WriteOutcome: routeros.WriteOutcome{Status: domain.WriteApplied}}, f.err
}

func (f *fakeWriter) names() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, ",")
}

// memKeys — хранилище ключей в памяти.
type memKeys struct {
	mu      sync.Mutex
	keys    map[string]string
	saveErr error
}

func (m *memKeys) Available() bool { return true }
func (m *memKeys) Save(id, pem string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saveErr != nil {
		return m.saveErr
	}
	if m.keys == nil {
		m.keys = map[string]string{}
	}
	m.keys[id] = pem
	return nil
}
func (m *memKeys) Load(id string) (ssh.Signer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pem, ok := m.keys[id]
	if !ok {
		return nil, routerkeys.ErrNoKey
	}
	return routerkeys.Signer(pem)
}
func (m *memKeys) Remove(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.keys, id)
	return nil
}
func (m *memKeys) has(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.keys[id]
	return ok
}

type wenv struct {
	*env
	w    *fakeWriter
	keys *memKeys
}

func newWEnv(t *testing.T, mod func(*Options)) *wenv {
	t.Helper()
	w := &fakeWriter{res: okResult(), doSnap: true, snapText: "/ip address\nadd address=192.0.2.1/24\n",
		outcome: routeros.WriteOutcome{Status: domain.WriteApplied}}
	keys := &memKeys{}
	g, _ := domain.NewGuard(domain.WriteAll)
	e := newEnv(t, func(o *Options) {
		o.Writer, o.Keys, o.Guard = w, keys, g
		o.EraseAfterKey, o.RevertTimeout, o.SourceAddrs = true, 5*time.Minute, []string{"192.0.2.5"}
		if mod != nil {
			mod(o)
		}
	})
	return &wenv{env: e, w: w, keys: keys}
}

// ready — роутер, прошедший проверку, с разрешённой записью.
func (e *wenv) ready(pw string) string {
	e.t.Helper()
	id := e.add(pw)
	if _, err := e.svc.Check(context.Background(), who, id); err != nil {
		e.t.Fatal(err)
	}
	f := false
	if _, err := e.st.UpdateRouter(context.Background(), id, domain.RouterPatch{ReadOnly: &f}, e.clock(), domain.AuditRecord{Actor: "t", Action: domain.ActionRouterUpdate, Result: domain.ResultOK}); err != nil {
		e.t.Fatal(err)
	}
	e.advance(2 * time.Minute)
	return id
}

var leaseReq = domain.DHCPLeaseRequest{Action: domain.LeaseMakeStatic, Address: "192.0.2.10", MAC: "AA:BB:CC:00:00:01"}

func TestWriteGuardOffAndReadOnly(t *testing.T) {
	// Режим off: отказ защиты, аудит denied, к роутеру ничего не отправлено, интервал не потрачен.
	off, _ := domain.NewGuard(domain.WriteOff)
	e := newWEnv(t, func(o *Options) { o.Guard = off })
	id := e.add(pwOne)
	_, err := e.svc.DHCPLease(context.Background(), who, id, leaseReq)
	var g *domain.GuardError
	if !errors.As(err, &g) || e.w.names() != "" || e.get(id).LastAttemptAt != nil {
		t.Fatalf("ошибка = %v, вызовы %q", err, e.w.names())
	}
	if acts := strings.Join(e.auditActions(id), ","); !strings.Contains(acts, "router_dhcp_lease:denied") {
		t.Fatalf("аудит: %s", acts)
	}

	// Режим all, но роутер read_only (по умолчанию).
	e2 := newWEnv(t, nil)
	id2 := e2.add(pwOne)
	if !e2.get(id2).ReadOnly {
		t.Fatal("новый роутер не read_only")
	}
	_, err = e2.svc.DHCPLease(context.Background(), who, id2, leaseReq)
	if !errors.As(err, &g) || e2.w.names() != "" {
		t.Fatalf("read_only: ошибка = %v, вызовы %q", err, e2.w.names())
	}
}

func TestWriteWithoutWriterOrOnUnknownRouter(t *testing.T) {
	e := newEnv(t, nil)
	id := e.add(pwOne)
	if _, err := e.svc.DHCPLease(context.Background(), who, id, leaseReq); !errors.Is(err, ErrWriteDisabled) {
		t.Fatalf("без исполнителя: %v", err)
	}
	we := newWEnv(t, nil)
	if _, err := we.svc.DHCPLease(context.Background(), who, "no-such", leaseReq); !errors.Is(err, store.ErrRouterNotFound) {
		t.Fatalf("нет роутера: %v", err)
	}
}

func TestWriteValidatesBeforeAnything(t *testing.T) {
	e := newWEnv(t, nil)
	id := e.ready(pwOne)
	_, err := e.svc.DHCPLease(context.Background(), who, id, domain.DHCPLeaseRequest{Action: "run", Address: "192.0.2.10", MAC: "AA:BB:CC:00:00:01"})
	var fe *domain.FieldError
	if !errors.As(err, &fe) || e.w.names() != "" {
		t.Fatalf("ошибка = %v, вызовы %q", err, e.w.names())
	}
	// Порт SSH самого роутера пробросить нельзя.
	_, err = e.svc.NATForward(context.Background(), who, id, domain.NATForwardRequest{Action: domain.NATAdd, Protocol: "tcp",
		DstPortFrom: 22, DstPortTo: 22, ToAddress: "192.168.1.10"})
	if !errors.As(err, &fe) || e.w.names() != "" {
		t.Fatalf("порт 22: %v", err)
	}
	if _, err = e.svc.DisableServices(context.Background(), who, id, domain.DisableServicesRequest{Services: []string{"ssh"}}); !errors.As(err, &fe) {
		t.Fatalf("ssh отключить нельзя: %v", err)
	}
}

func TestDHCPLeaseSavesPreChangeSnapshotAndAudit(t *testing.T) {
	e := newWEnv(t, nil)
	id := e.ready(pwOne)
	out, err := e.svc.DHCPLease(context.Background(), who, id, leaseReq)
	if err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	if e.w.names() != "dhcp" || e.w.targets[0].Password != pwOne || e.w.targets[0].Signer != nil {
		t.Fatalf("вызовы %q", e.w.names())
	}
	snaps, err := e.st.ListConfigSnapshots(context.Background(), id)
	if err != nil || len(snaps) != 1 || snaps[0].Reason != domain.ConfigReasonPreChange {
		t.Fatalf("снимки: %+v %v", snaps, err)
	}
	acts := strings.Join(e.auditActions(id), ",")
	if !strings.Contains(acts, "router_dhcp_lease:ok") {
		t.Fatalf("аудит: %s", acts)
	}
	items, _ := e.st.ListAudit(context.Background(), store.AuditFilter{MachineID: id, Limit: 100})
	for _, it := range items {
		if it.Action == domain.ActionRouterDHCPLease && it.Detail != "ok; applied" {
			t.Fatalf("подробности аудита: %q", it.Detail)
		}
	}
	// Тот же интервал защищает и запись: следующая попытка сразу — слишком рано.
	var soon *TooSoonError
	if _, err = e.svc.DHCPLease(context.Background(), who, id, leaseReq); !errors.As(err, &soon) {
		t.Fatalf("повтор сразу: %v", err)
	}
}

func TestWriteFailureKindsKeepRouterHealthy(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		detail string
	}{
		{"отказ", &domain.WriteRefusal{Code: domain.RefuseNotFound}, "refused_not_found"},
		{"обрыв", &routeros.UnknownOutcomeError{Err: errors.New("x")}, "outcome_unknown"},
		{"проверка", &routeros.VerifyError{}, "verify_failed"},
		{"команда", &routeros.Error{Code: routeros.CodeCommandFailed}, "command_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newWEnv(t, nil)
			id := e.ready(pwOne)
			e.w.err = tc.err
			e.w.outcome = routeros.WriteOutcome{}
			_, err := e.svc.DHCPLease(context.Background(), who, id, leaseReq)
			if !errors.Is(err, tc.err) {
				t.Fatalf("ошибка = %v", err)
			}
			if r := e.get(id); r.State != domain.RouterOK {
				t.Fatalf("состояние роутера после отказа записи: %s", r.State)
			}
			items, _ := e.st.ListAudit(context.Background(), store.AuditFilter{MachineID: id, Limit: 100})
			found := false
			for _, it := range items {
				if it.Action == domain.ActionRouterDHCPLease && it.Result == domain.ResultError && it.Detail == tc.detail {
					found = true
				}
			}
			if !found {
				t.Fatalf("нет записи аудита с %q", tc.detail)
			}
		})
	}
}

func TestWriteSnapshotFailureIsReported(t *testing.T) {
	// Сохранить снимок нельзя (база без ключа шифрования): запись отменяется до команды.
	e := newWEnv(t, nil)
	id := e.ready(pwOne)
	e.open(nil)
	e.svc.o.Store = e.st
	e.advance(2 * time.Minute)
	_, err := e.svc.DHCPLease(context.Background(), who, id, leaseReq)
	var se *routeros.SnapshotError
	if err == nil || !(errors.As(err, &se) || errors.Is(err, ErrNoPassword) || errors.Is(err, store.ErrSecretsDisabled)) {
		t.Fatalf("ошибка = %v", err)
	}
}

func TestWriteAuthFailedPausesRouter(t *testing.T) {
	e := newWEnv(t, nil)
	id := e.ready(pwOne)
	e.w.res = routeros.Result{Fingerprint: fpOld}
	e.w.err = &routeros.Error{Code: routeros.CodeAuthFailed}
	e.w.doSnap = false
	_, _ = e.svc.DHCPLease(context.Background(), who, id, leaseReq)
	if r := e.get(id); r.State != domain.RouterPaused {
		t.Fatalf("после отказа входа состояние %s", r.State)
	}
}

// ---- Доступ по ключу ----

func TestInstallAccessSuccessErasesPassword(t *testing.T) {
	e := newWEnv(t, nil)
	id := e.ready(pwOne)
	out, err := e.svc.InstallAccess(context.Background(), who, id)
	if err != nil || out.Status != domain.WriteApplied || out.KeyType != routerkeys.TypeEd25519 || !out.PasswordErased {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	r := e.get(id)
	if r.Access == nil || r.Access.Username != "pcadmin" || r.Access.Fingerprint != out.Fingerprint || r.PasswordSet {
		t.Fatalf("роутер после установки: %+v", r)
	}
	if !e.keys.has(id) {
		t.Fatal("закрытый ключ не сохранён")
	}
	// Проверочный вход — новым подключением по ключу, без пароля.
	last := e.chk.last()
	if last.Signer == nil || last.Username != "pcadmin" || last.Password != "" {
		t.Fatalf("проверочный вход: %+v", last)
	}
	// Пароль из реестра отправлен на роутер только администратору; пароль пользователя pcadmin — случайный.
	if len(e.w.specs) != 1 || len(e.w.specs[0].Password.Reveal()) != 32 || e.w.specs[0].Password.Reveal() == pwOne {
		t.Fatalf("спецификация: %+v", e.w.specs)
	}
	// Дальше роутер опрашивается по ключу: проверка идёт без пароля.
	e.advance(2 * time.Minute)
	if _, err := e.svc.Check(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	if l := e.chk.last(); l.Signer == nil || l.Username != "pcadmin" || l.Password != "" {
		t.Fatalf("проверка после установки: %+v", l)
	}
	// Секреты не попали ни в журнал, ни в метрики, ни в аудит.
	pwNew := e.w.specs[0].Password.Reveal()
	items, _ := e.st.ListAudit(context.Background(), store.AuditFilter{MachineID: id, Limit: 100})
	var all strings.Builder
	for _, it := range items {
		all.WriteString(it.Action + it.Detail + it.Actor)
	}
	for _, hay := range []string{e.logs.String(), all.String()} {
		for _, secret := range []string{pwNew, pwOne, "PRIVATE KEY", e.w.specs[0].PublicKey} {
			if strings.Contains(hay, secret) {
				t.Fatalf("секрет в журнале или аудите: %.20q", secret)
			}
		}
	}
}

func TestInstallAccessKeepsPasswordWhenConfigured(t *testing.T) {
	e := newWEnv(t, func(o *Options) { o.EraseAfterKey = false })
	id := e.ready(pwOne)
	out, err := e.svc.InstallAccess(context.Background(), who, id)
	if err != nil || out.PasswordErased || !e.get(id).PasswordSet {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
}

func TestInstallAccessLoginFailureRollsBack(t *testing.T) {
	e := newWEnv(t, nil)
	id := e.ready(pwOne)
	base := e.chk.fn
	e.chk.fn = func(t routeros.Target) (routeros.Result, error) {
		if t.Signer != nil {
			return routeros.Result{}, &routeros.Error{Code: routeros.CodeAuthFailed}
		}
		return base(t)
	}
	_, err := e.svc.InstallAccess(context.Background(), who, id)
	var av *AccessVerifyError
	if !errors.As(err, &av) || !av.Cleaned {
		t.Fatalf("ошибка = %v", err)
	}
	r := e.get(id)
	if r.Access != nil || !r.PasswordSet || e.keys.has(id) || e.w.rollbacks != 1 {
		t.Fatalf("после неудачной проверки: доступ %v, пароль %v, ключ %v, откатов %d", r.Access, r.PasswordSet, e.keys.has(id), e.w.rollbacks)
	}
	if r.State != domain.RouterOK {
		t.Fatalf("состояние %s", r.State)
	}
	// Откат выполнялся под администратором по паролю.
	if rb := e.w.targets[len(e.w.targets)-1]; rb.Signer != nil || rb.Password != pwOne {
		t.Fatalf("цель отката: %+v", rb)
	}
}

func TestInstallAccessKeySaveFailureRollsBack(t *testing.T) {
	e := newWEnv(t, nil)
	id := e.ready(pwOne)
	e.keys.saveErr = errors.New("диск")
	_, err := e.svc.InstallAccess(context.Background(), who, id)
	var av *AccessVerifyError
	if !errors.As(err, &av) || e.w.rollbacks != 1 || e.get(id).Access != nil {
		t.Fatalf("ошибка = %v", err)
	}
}

func TestInstallAccessRefusals(t *testing.T) {
	// Хранилище ключей недоступно.
	e := newWEnv(t, func(o *Options) { o.Keys = nil })
	id := e.ready(pwOne)
	if _, err := e.svc.InstallAccess(context.Background(), who, id); !errors.Is(err, ErrKeysNotConfigured) {
		t.Fatalf("без хранилища: %v", err)
	}
	// Версия RouterOS неизвестна — роутер не проверялся.
	e = newWEnv(t, nil)
	id = e.add(pwOne)
	f := false
	_, _ = e.st.UpdateRouter(context.Background(), id, domain.RouterPatch{ReadOnly: &f}, e.clock(), domain.AuditRecord{Actor: "t", Action: domain.ActionRouterUpdate, Result: domain.ResultOK})
	var ref *domain.WriteRefusal
	if _, err := e.svc.InstallAccess(context.Background(), who, id); !errors.As(err, &ref) || ref.Code != domain.RefuseConflict {
		t.Fatalf("без версии: %v", err)
	}
	// Повторная установка.
	e = newWEnv(t, nil)
	id = e.ready(pwOne)
	if _, err := e.svc.InstallAccess(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.InstallAccess(context.Background(), who, id); !errors.As(err, &ref) || ref.Code != domain.RefuseExists {
		t.Fatalf("повторная установка: %v", err)
	}
	// Защита записи действует и на установку.
	off, _ := domain.NewGuard(domain.WriteOff)
	e = newWEnv(t, func(o *Options) { o.Guard = off })
	id = e.ready(pwOne)
	var g *domain.GuardError
	if _, err := e.svc.InstallAccess(context.Background(), who, id); !errors.As(err, &g) {
		t.Fatalf("режим off: %v", err)
	}
}

func TestCredentialsChangeDropsKeyAccess(t *testing.T) {
	e := newWEnv(t, nil)
	id := e.ready(pwOne)
	if _, err := e.svc.InstallAccess(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	pw := domain.Secret(pwTwo)
	if _, err := e.st.SetRouterCredentials(context.Background(), id, nil, &pw, e.clock(), domain.AuditRecord{Actor: "t", Action: domain.ActionRouterCredentials, Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	if r := e.get(id); r.Access != nil || !r.PasswordSet {
		t.Fatalf("после смены учётных данных: %+v", r)
	}
}

// ---- Ограничение SSH ----

func installed(t *testing.T, e *wenv) string {
	t.Helper()
	id := e.ready(pwOne)
	if _, err := e.svc.InstallAccess(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	e.advance(2 * time.Minute)
	return id
}

func TestRestrictAndConfirm(t *testing.T) {
	e := newWEnv(t, nil)
	id := installed(t, e)
	until := e.clock().Add(5 * time.Minute)
	e.w.restrict = routeros.RestrictResult{WriteOutcome: routeros.WriteOutcome{Status: domain.WritePending}, Prior: "10.0.0.0/8", Until: until}

	if _, err := e.svc.RestrictSSH(context.Background(), who, id, "да", false); err == nil {
		t.Fatal("слово подтверждения не проверено")
	}
	out, err := e.svc.RestrictSSH(context.Background(), who, id, domain.RestrictConfirmWord, false)
	if err != nil || out.Status != domain.WritePending || out.RestrictUntil == nil || !out.RestrictUntil.Equal(until) {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	r := e.get(id)
	if r.Access.RestrictState != domain.RestrictPending || r.Access.RestrictUntil == nil {
		t.Fatalf("состояние ограничения: %+v", r.Access)
	}
	if last := e.w.targets[len(e.w.targets)-1]; last.Signer == nil || last.Password != "" {
		t.Fatalf("ограничение должно идти по ключу: %+v", last)
	}

	// Подтверждение идёт сразу (интервал на него не действует) и снимает ожидание.
	out, err = e.svc.ConfirmRestrictSSH(context.Background(), who, id)
	if err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("подтверждение: %+v %v", out, err)
	}
	if r := e.get(id); r.Access.RestrictState != domain.RestrictConfirmed || r.Access.RestrictUntil != nil {
		t.Fatalf("после подтверждения: %+v", r.Access)
	}
}

func TestRestrictLoginCheckFailureKeepsPending(t *testing.T) {
	e := newWEnv(t, nil)
	id := installed(t, e)
	until := e.clock().Add(5 * time.Minute)
	e.w.restrict = routeros.RestrictResult{WriteOutcome: routeros.WriteOutcome{Status: domain.WritePending}, Until: until}
	e.chk.fn = func(routeros.Target) (routeros.Result, error) {
		return routeros.Result{}, &routeros.Error{Code: routeros.CodeTimeout}
	}
	_, err := e.svc.RestrictSSH(context.Background(), who, id, domain.RestrictConfirmWord, false)
	var rv *RestrictVerifyError
	if !errors.As(err, &rv) || !rv.Until.Equal(until) {
		t.Fatalf("ошибка = %v", err)
	}
	if r := e.get(id); r.Access.RestrictState != domain.RestrictPending {
		t.Fatalf("ожидание не записано: %+v", r.Access)
	}
}

func TestRestrictRequiresAccessAndRefusalsPropagate(t *testing.T) {
	e := newWEnv(t, nil)
	id := e.ready(pwOne)
	var ref *domain.WriteRefusal
	if _, err := e.svc.RestrictSSH(context.Background(), who, id, domain.RestrictConfirmWord, false); !errors.As(err, &ref) || ref.Code != domain.RefuseNotConfigured {
		t.Fatalf("без доступа по ключу: %v", err)
	}
	e = newWEnv(t, nil)
	id = installed(t, e)
	e.w.err = &domain.WriteRefusal{Code: domain.RefuseSourceNotIn}
	if _, err := e.svc.RestrictSSH(context.Background(), who, id, domain.RestrictConfirmWord, false); !errors.As(err, &ref) || ref.Code != domain.RefuseSourceNotIn {
		t.Fatalf("отказ исполнителя: %v", err)
	}
	if r := e.get(id); r.Access.RestrictState != domain.RestrictNone {
		t.Fatalf("состояние при отказе: %+v", r.Access)
	}
}

func TestConfirmAfterRevertResetsState(t *testing.T) {
	e := newWEnv(t, nil)
	id := installed(t, e)
	until := e.clock().Add(time.Minute)
	_, _ = e.st.SetRouterRestrict(context.Background(), id, domain.RestrictPending, &until, e.clock(), domain.AuditRecord{Actor: "t", Action: domain.ActionRouterRestrictSSH, Result: domain.ResultOK})
	e.w.confirmFn = func() (routeros.WriteOutcome, error) {
		return routeros.WriteOutcome{}, &domain.WriteRefusal{Code: domain.RefuseReverted}
	}
	var ref *domain.WriteRefusal
	if _, err := e.svc.ConfirmRestrictSSH(context.Background(), who, id); !errors.As(err, &ref) || ref.Code != domain.RefuseReverted {
		t.Fatalf("ошибка = %v", err)
	}
	if r := e.get(id); r.Access.RestrictState != domain.RestrictNone || r.Access.RestrictUntil != nil {
		t.Fatalf("после отката: %+v", r.Access)
	}
}

// ---- Пачка установки ----

func TestInstallBatchStopsOnFirstFailureAndSkipsInstalled(t *testing.T) {
	e := newWEnv(t, nil)
	a, b, c, done := e.ready(pwOne), e.ready(pwOne), e.ready(pwOne), e.ready(pwOne)
	if _, err := e.svc.InstallAccess(context.Background(), who, done); err != nil {
		t.Fatal(err)
	}
	e.advance(2 * time.Minute)
	// Второй роутер в пачке даёт сбой: вход по ключу не проходит.
	fail := b
	base := e.chk.fn
	e.chk.fn = func(t routeros.Target) (routeros.Result, error) {
		if t.Signer != nil && t.Host == e.get(fail).Host {
			return routeros.Result{}, &routeros.Error{Code: routeros.CodeAuthFailed}
		}
		return base(t)
	}
	acc, err := e.svc.StartInstallBatch(context.Background(), who, []string{a, b, c, done})
	if err != nil || acc.Accepted != 3 || acc.SkippedInstalled != 1 {
		t.Fatalf("приём: %+v %v", acc, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for e.svc.InstallBatchStatus().Running && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	st := e.svc.InstallBatchStatus()
	if st.Running || st.StoppedReason != StopInstallFailed || st.OK != 1 || st.Failed != 1 || st.Skipped != 1 {
		t.Fatalf("состояние пачки: %+v", st)
	}
	if e.get(c).Access != nil || e.get(a).Access == nil {
		t.Fatal("пачка обработала не те роутеры")
	}
}

func TestInstallBatchLimitAndPrerequisites(t *testing.T) {
	e := newWEnv(t, nil)
	ids := make([]string, domain.MaxInstallBatch+1)
	for i := range ids {
		ids[i] = "x"
	}
	var fe *domain.FieldError
	if _, err := e.svc.StartInstallBatch(context.Background(), who, ids); !errors.As(err, &fe) {
		t.Fatalf("предел пачки: %v", err)
	}
	e2 := newWEnv(t, func(o *Options) { o.Keys = nil })
	if _, err := e2.svc.StartInstallBatch(context.Background(), who, []string{"x"}); !errors.Is(err, ErrKeysNotConfigured) {
		t.Fatalf("без ключей: %v", err)
	}
}

func (f *fakeWriter) ClientComment(_ context.Context, t routeros.Target, _ domain.ClientCommentRequest) (routeros.WriteResult, error) {
	f.rec("comment", t)
	return routeros.WriteResult{Result: f.res, WriteOutcome: f.outcome}, f.err
}

const commentMAC = "AA:BB:CC:00:00:01"

// seedClient кладёт в сохранённый список роутера одно устройство с названием из host-name.
func (e *wenv) seedClient(id string) {
	e.t.Helper()
	snap := &domain.RouterSnapshot{Clients: []domain.RouterClient{{MAC: commentMAC, LeaseAddress: "192.0.2.10", Hostname: "host-example",
		DHCPStatus: "bound", Sources: []string{"dhcp"}, FirstSeenAt: e.clock(), LastCollectedAt: e.clock()}}}
	run := domain.CollectRun{Result: domain.CollectOK, StartedAt: e.clock(), FinishedAt: e.clock(),
		Sources: []domain.SourceReport{{Source: domain.SourceDHCP, Status: domain.SourceOK, Records: 1}}}
	out := domain.RouterCheckOutcome{OK: true, Authenticated: true, Fingerprint: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}
	if _, _, err := e.st.SaveRouterCollect(context.Background(), id, domain.RouterCollectSave{Outcome: out, Run: run, Snapshot: snap}, e.clock(),
		domain.AuditRecord{Actor: "t", Action: domain.ActionRouterCollect, Result: domain.ResultOK}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *wenv) clientName(id string) string {
	e.t.Helper()
	hits, err := e.st.ListRouterClients(context.Background(), store.ClientFilter{RouterID: id, Limit: 10})
	if err != nil || len(hits) != 1 {
		e.t.Fatalf("список устройств: %+v %v", hits, err)
	}
	return hits[0].Hostname
}

// Смена названия не зависит от защиты записи (режим off и read_only), не снимает конфигурацию и не упирается в
// интервал между попытками; название обновляется и в сохранённом списке.
func TestClientCommentBypassesWriteGuard(t *testing.T) {
	off, _ := domain.NewGuard(domain.WriteOff)
	e := newWEnv(t, func(o *Options) { o.Guard, o.CommentEditAllowed, o.StoreHostnames = off, true, true })
	id := e.add(pwOne) // read_only по умолчанию
	e.seedClient(id)
	req := domain.ClientCommentRequest{MAC: "aa:bb:cc:00:00:01", Comment: "Кв. 15"}
	out, err := e.svc.SetClientComment(context.Background(), who, id, req)
	if err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	if e.w.names() != "comment" || e.w.targets[0].Password != pwOne {
		t.Fatalf("вызовы %q", e.w.names())
	}
	if snaps, _ := e.st.ListConfigSnapshots(context.Background(), id); len(snaps) != 0 {
		t.Fatalf("снимок конфигурации не нужен: %+v", snaps)
	}
	if got := e.clientName(id); got != "Кв. 15" {
		t.Fatalf("название в списке: %q", got)
	}
	// Сразу вторая правка того же роутера: слишком рано не бывает.
	req.Comment = "Кв. 16"
	if _, err = e.svc.SetClientComment(context.Background(), who, id, req); err != nil {
		t.Fatalf("повторная правка: %v", err)
	}
	if acts := strings.Join(e.auditActions(id), ","); !strings.Contains(acts, "router_client_comment:ok") {
		t.Fatalf("аудит: %s", acts)
	}
	// Очистка названия убирает его из списка до следующего сбора.
	req.Comment = ""
	if _, err = e.svc.SetClientComment(context.Background(), who, id, req); err != nil || e.clientName(id) != "" {
		t.Fatalf("очистка: %v, %q", err, e.clientName(id))
	}
}

// На машине с ролью dev (CommentEditAllowed=false) на роутеры не пишем.
func TestClientCommentDeniedOnDevRole(t *testing.T) {
	e := newWEnv(t, nil)
	id := e.add(pwOne)
	_, err := e.svc.SetClientComment(context.Background(), who, id, domain.ClientCommentRequest{MAC: commentMAC, Comment: "x"})
	var g *domain.GuardError
	if !errors.As(err, &g) || e.w.names() != "" || e.get(id).LastAttemptAt != nil {
		t.Fatalf("ошибка = %v, вызовы %q", err, e.w.names())
	}
	if acts := strings.Join(e.auditActions(id), ","); !strings.Contains(acts, "router_client_comment:denied") {
		t.Fatalf("аудит: %s", acts)
	}
}

func TestClientCommentValidatesAndKeepsListOnFailure(t *testing.T) {
	e := newWEnv(t, func(o *Options) { o.CommentEditAllowed, o.StoreHostnames = true, true })
	id := e.add(pwOne)
	e.seedClient(id)
	var fe *domain.FieldError
	if _, err := e.svc.SetClientComment(context.Background(), who, id, domain.ClientCommentRequest{MAC: commentMAC, Comment: `x"; /system reset-configuration`}); !errors.As(err, &fe) || e.w.names() != "" {
		t.Fatalf("недопустимое название: %v %q", err, e.w.names())
	}
	e.w.err = &domain.WriteRefusal{Code: domain.RefuseNotFound, Detail: "нет аренды"}
	if _, err := e.svc.SetClientComment(context.Background(), who, id, domain.ClientCommentRequest{MAC: commentMAC, Comment: "Кв. 1"}); err == nil {
		t.Fatal("отказ роутера не передан")
	}
	if got := e.clientName(id); got != "host-example" {
		t.Fatalf("список изменился после отказа: %q", got)
	}
}
