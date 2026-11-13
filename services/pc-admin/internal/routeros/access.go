package routeros

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Доступ сервиса к роутеру по ключу и ограничение SSH (шаг 10.19c). Загрузка ключа — только командами RouterOS
// (SFTP и SCP не используются): файл с открытым ключом создаётся командой /file, импортируется в пользователя и
// сразу удаляется. Подтверждено документацией: `/user ssh-keys import public-key-file=… user=…` (файл — в корне
// роутера), `/system scheduler` (interval=0 — разовый запуск), `/ip service set … address=…`. НЕ подтверждено,
// проверить на тестовом роутере: создание файла с содержимым командой /file (RouterOS 7 — `add … contents=`, 6 —
// `print file=` и `set … contents=`; в обоих случаях получается имя с суффиксом .txt), запасной путь
// `/user ssh-keys add … key=`, права группы (достаточно ли ssh,read,write для /export и записи в /ip), формат
// столбцов `/user ssh-keys print`, `/user active print` и `/system clock print`.

const (
	// AccessPolicy — права группы сервиса: вход по SSH, чтение и запись. Без policy, sensitive, password, reboot, test.
	AccessPolicy = "ssh,read,write"
	// accessKeyFile — имя файла с открытым ключом (RouterOS 6 при print file= добавляет .txt).
	accessKeyFile = "pcadmin_pub.txt"
	// schedulerPolicy — права скрипта отката: только чтение и запись (достаточно для /ip service set).
	schedulerPolicy = "read,write"
)

var (
	pubKeyRe   = regexp.MustCompile(`^ssh-(?:ed25519|rsa) [A-Za-z0-9+/]{20,800}={0,2}$`)
	accessPwRe = regexp.MustCompile(`^[A-Za-z0-9]{16,64}$`)
)

// AccessSpec — что установить на роутер: открытый ключ и пароль пользователя pcadmin. Пароль случайный, нигде не
// сохраняется: вход идёт по ключу, а пароль нужен роутеру только для создания пользователя.
type AccessSpec struct {
	// PublicKey — строка authorized_keys без комментария: «ssh-ed25519 AAAA…».
	PublicKey string
	// KeyType — ed25519 или rsa; Fingerprint — «SHA256:…» открытого ключа.
	KeyType     string
	Fingerprint string
	Password    domain.Secret
	// Sources — адреса, с которых пользователю разрешён вход (поле address); пусто — без ограничения.
	Sources []string
}

func (s AccessSpec) validate() error {
	switch {
	case !pubKeyRe.MatchString(s.PublicKey):
		return errors.New("открытый ключ: недопустимый вид")
	case !accessPwRe.MatchString(s.Password.Reveal()):
		return errors.New("пароль пользователя: недопустимый вид")
	}
	return nil
}

func csv(list []string) string { return strings.Join(list, ",") }

// InstallAccess создаёт на роутере группу и пользователя pcadmin и загружает открытый ключ. Вход под администратором
// по паролю. Если после создания что-то не удалось (команда отвергнута, проверка не подтвердила ключ), созданное
// удаляется; при обрыве после отправки команды откат не выполняется (исход неизвестен). Проверку входа по ключу и
// запись в реестр делает вызывающий.
func (c *Client) InstallAccess(ctx context.Context, t Target, spec AccessSpec, h WriteHooks) (WriteResult, error) {
	if err := spec.validate(); err != nil {
		return WriteResult{}, &Error{Code: CodeCommandFailed, Err: err}
	}
	var out WriteOutcome
	res, err := c.writeSession(ctx, t, h, func(x *wsession) (err error) { out, err = doInstallAccess(x, spec); return })
	return WriteResult{Result: res, WriteOutcome: out}, err
}

func userCmd(name string) string {
	return "/user print terse without-paging proplist=name where name=" + name
}
func groupCmd(name string) string {
	return "/user group print terse without-paging proplist=name where name=" + name
}
func keysCmd(user string) string {
	return "/user ssh-keys print terse without-paging proplist=user,key-type,fingerprint where user=" + user
}

func fileCreateCmds(version, key string) []string {
	if majorVersion(version) >= 7 {
		return []string{`/file add name=` + accessKeyFile + ` contents="` + key + `"`}
	}
	// RouterOS 6: файл создаётся печатью, затем в него записывается содержимое.
	return []string{"/file print file=pcadmin_pub", `/file set ` + accessKeyFile + ` contents="` + key + `"`}
}

func doInstallAccess(x rw, spec AccessSpec) (WriteOutcome, error) {
	if _, ok, err := oneRec(x, userCmd(domain.AccessUser)); err != nil {
		return WriteOutcome{}, err
	} else if ok {
		return WriteOutcome{}, refuse(domain.RefuseConflict, "пользователь pcadmin уже есть на роутере: удалите его вручную или установите доступ заново после очистки")
	}
	_, groupExists, err := oneRec(x, groupCmd(domain.AccessGroup))
	if err != nil {
		return WriteOutcome{}, err
	}
	if err := x.Snapshot(); err != nil {
		return WriteOutcome{}, err
	}

	created := struct{ group, user, file bool }{}
	rollback := func() {
		// Best effort: ошибки не важны, главное — не оставить пользователя и группу.
		if created.file {
			_, _ = x.Write("/file remove "+accessKeyFile, false)
		}
		if created.user {
			_, _ = x.Write("/user remove "+domain.AccessUser, false)
		}
		if created.group {
			_, _ = x.Write("/user group remove "+domain.AccessGroup, false)
		}
	}
	fail := func(err error) (WriteOutcome, error) {
		var u *UnknownOutcomeError
		if !errors.As(err, &u) {
			rollback()
		}
		return WriteOutcome{}, err
	}

	groupCmdLine := "/user group add name=" + domain.AccessGroup + " policy=" + AccessPolicy
	if groupExists {
		groupCmdLine = "/user group set " + domain.AccessGroup + " policy=" + AccessPolicy
	}
	if _, err := x.Write(groupCmdLine, false); err != nil {
		return fail(err)
	}
	created.group = !groupExists

	userLine := "/user add name=" + domain.AccessUser + " group=" + domain.AccessGroup + " password=" + spec.Password.Reveal()
	if len(spec.Sources) > 0 {
		userLine += " address=" + csv(spec.Sources)
	}
	if _, err := x.Write(userLine, false); err != nil {
		return fail(err)
	}
	created.user = true

	if err := uploadKey(x, spec.PublicKey, &created.file); err != nil {
		return fail(err)
	}
	if created.file {
		_, _ = x.Write("/file remove "+accessKeyFile, false)
		created.file = false
	}

	out, err := x.Read(keysCmd(domain.AccessUser))
	if err != nil || !keyPresent(recs(out), spec.Fingerprint) {
		return fail(&VerifyError{})
	}
	return WriteOutcome{Status: domain.WriteApplied}, nil
}

// uploadKey загружает открытый ключ в пользователя pcadmin: через файл; на RouterOS 7 при отказе — запасной путь
// `/user ssh-keys add` (не подтверждён документацией). Отказ роутера (не обрыв) на файловом пути не фатален для
// запасного.
func uploadKey(x rw, key string, fileCreated *bool) error {
	viaFile := func() error {
		for _, cmd := range fileCreateCmds(x.Info().Version, key) {
			if _, err := x.Write(cmd, false); err != nil {
				return err
			}
			*fileCreated = true
		}
		_, err := x.Write("/user ssh-keys import public-key-file="+accessKeyFile+" user="+domain.AccessUser, false)
		return err
	}
	err := viaFile()
	if err == nil {
		return nil
	}
	var re *Error
	if majorVersion(x.Info().Version) >= 7 && errors.As(err, &re) && re.Code == CodeCommandFailed {
		_, ferr := x.Write(`/user ssh-keys add user=`+domain.AccessUser+` key="`+key+`"`, false)
		if ferr == nil {
			return nil
		}
		return ferr
	}
	return err
}

// keyPresent — у пользователя есть ключ. Отпечаток сверяется, если роутер его печатает (по основной части SHA256 без
// дополнения); роутер без столбца fingerprint — достаточно наличия записи (проверить на тестовом роутере).
func keyPresent(rs []record, fingerprint string) bool {
	want := strings.TrimRight(strings.TrimPrefix(fingerprint, "SHA256:"), "=")
	for _, r := range rs {
		fp := r.kv["fingerprint"]
		if fp == "" || want == "" || strings.Contains(fp, want) {
			return true
		}
	}
	return false
}

// RollbackAccess удаляет пользователя, группу и файл с ключом (вход администратором по паролю). Вызывается, когда
// проверочный вход по ключу не удался. Отсутствующее не ошибка.
func (c *Client) RollbackAccess(ctx context.Context, t Target) (Result, error) {
	return c.writeSession(ctx, t, WriteHooks{}, func(x *wsession) error {
		if _, ok, err := oneRec(x, userCmd(domain.AccessUser)); err != nil {
			return err
		} else if ok {
			if _, err := x.Write("/user remove "+domain.AccessUser, false); err != nil {
				return err
			}
		}
		if _, ok, err := oneRec(x, groupCmd(domain.AccessGroup)); err != nil {
			return err
		} else if ok {
			if _, err := x.Write("/user group remove "+domain.AccessGroup, false); err != nil {
				return err
			}
		}
		return nil
	})
}

// ---- Ограничение SSH ----

// RestrictSpec — на какие адреса ограничить SSH и через сколько вернуть прежнее значение, если не подтвердят.
type RestrictSpec struct {
	Sources []string
	Timeout time.Duration
	DryRun  bool
}

// RestrictResult — итог ограничения.
type RestrictResult struct {
	Result
	WriteOutcome
	// Prior — прежнее значение address у сервиса ssh (его вернёт таймер).
	Prior string
	// Until — когда сработает откат (по часам сервиса: момент записи плюс срок).
	Until time.Time
}

func schedulerCmd() string {
	return "/system scheduler print terse without-paging proplist=name where name=" + domain.RevertSchedulerName
}
func sshServiceCmd() string {
	return "/ip service print terse without-paging proplist=name,address,disabled where name=ssh"
}
func activeCmd() string {
	return "/user active print terse without-paging proplist=name,address,via where name=" + domain.AccessUser
}

const clockCmd = "/system clock print"

var (
	clockTimeRe = regexp.MustCompile(`^(\d{1,2}):(\d{2}):(\d{2})$`)
	clockDateRe = regexp.MustCompile(`^(?:([a-z]{3})/(\d{1,2})/(\d{4})|(\d{4})-(\d{2})-(\d{2}))$`)
	months      = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
)

// parseRouterClock разбирает время и дату роутера: «12:34:56», «nov/12/2026» (RouterOS 6) или «2026-11-12» (7).
// style: true — название месяца.
func parseRouterClock(timeS, dateS string) (t time.Time, nameStyle bool, ok bool) {
	tm := clockTimeRe.FindStringSubmatch(strings.TrimSpace(timeS))
	dm := clockDateRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(dateS)))
	if tm == nil || dm == nil {
		return time.Time{}, false, false
	}
	var y, mo, d int
	if dm[1] != "" {
		mo = -1
		for i, m := range months {
			if m == dm[1] {
				mo = i + 1
			}
		}
		d, y = int(atoi(dm[2])), int(atoi(dm[3]))
		nameStyle = true
	} else {
		y, mo, d = int(atoi(dm[4])), int(atoi(dm[5])), int(atoi(dm[6]))
	}
	if mo < 1 || mo > 12 || d < 1 || d > 31 {
		return time.Time{}, false, false
	}
	return time.Date(y, time.Month(mo), d, int(atoi(tm[1])), int(atoi(tm[2])), int(atoi(tm[3])), 0, time.UTC), nameStyle, true
}

func formatRouterDate(t time.Time, nameStyle bool) string {
	if nameStyle {
		return fmt.Sprintf("%s/%02d/%d", months[t.Month()-1], t.Day(), t.Year())
	}
	return t.Format("2006-01-02")
}

func schedulerAddCmd(prior string, at time.Time, nameStyle bool) string {
	addr := prior
	if addr == "" {
		addr = `\"\"`
	}
	return "/system scheduler add name=" + domain.RevertSchedulerName + " interval=0s start-date=" + formatRouterDate(at, nameStyle) +
		" start-time=" + at.Format("15:04:05") + " policy=" + schedulerPolicy +
		` on-event="/ip service set ssh address=` + addr + "; /system scheduler remove " + domain.RevertSchedulerName + `"`
}

func sshAddressCmd(addr string) string {
	if addr == "" {
		return `/ip service set ssh address=""`
	}
	return "/ip service set ssh address=" + addr
}

// RestrictSSH ограничивает адрес SSH (вход pcadmin по ключу): запоминает прежний address, ставит на роутере разовое
// задание отката, затем меняет address на Sources. Не подтверждённое в срок ограничение роутер снимает сам.
// Обязательно: адрес, с которого мы подключены, входит в Sources (иначе отказ до записи).
func (c *Client) RestrictSSH(ctx context.Context, t Target, spec RestrictSpec, h WriteHooks) (RestrictResult, error) {
	var out RestrictResult
	res, err := c.writeSession(ctx, t, h, func(x *wsession) (err error) { out, err = doRestrict(x, spec, time.Now); return })
	out.Result = res
	return out, err
}

func doRestrict(x rw, spec RestrictSpec, now func() time.Time) (RestrictResult, error) {
	var out RestrictResult
	if len(spec.Sources) == 0 {
		return out, refuse(domain.RefuseNotConfigured, "не заданы адреса сервиса (PC_ADMIN_ROUTER_SOURCE_ADDRS)")
	}
	svc, ok, err := oneRec(x, sshServiceCmd())
	if err != nil {
		return out, err
	}
	if !ok {
		return out, refuse(domain.RefuseNotFound, "сервис ssh на роутере не найден")
	}
	prior := ""
	if a := strings.TrimSpace(svc.kv["address"]); a != "" {
		list, perr := domain.ParseSourceAddrs(a)
		if perr != nil {
			return out, refuse(domain.RefuseConflict, "прежний адрес SSH не разобран: вернуть его таймером нельзя")
		}
		prior = csv(list)
	}
	if _, pending, err := oneRec(x, schedulerCmd()); err != nil {
		return out, err
	} else if pending {
		return out, refuse(domain.RefusePending, "задание отката pcadmin-revert уже есть: подтвердите или дождитесь отката")
	}
	activeOut, err := x.Read(activeCmd())
	if err != nil {
		return out, err
	}
	seen := 0
	for _, r := range recs(activeOut) {
		a := r.kv["address"]
		if a == "" {
			continue
		}
		seen++
		if !domain.AddrInSources(a, spec.Sources) {
			return out, refuse(domain.RefuseSourceNotIn, "адрес, с которого сервис подключён, не входит в список источников: ограничение заблокировало бы доступ")
		}
	}
	if seen == 0 {
		return out, refuse(domain.RefuseSourceUnk, "не удалось определить адрес, с которого сервис подключён к роутеру")
	}
	clockOut, err := x.Read(clockCmd)
	if err != nil {
		return out, err
	}
	kv := parseKV(clockOut)
	rt, nameStyle, ok := parseRouterClock(kv["time"], kv["date"])
	if !ok {
		return out, refuse(domain.RefuseConflict, "часы роутера не разобраны: срок отката поставить нельзя")
	}
	if spec.DryRun {
		out.WriteOutcome, out.Prior = WriteOutcome{Status: domain.WriteDryRun}, prior
		return out, nil
	}
	if err := x.Snapshot(); err != nil {
		return out, err
	}
	at := rt.Add(spec.Timeout)
	if _, err := x.Write(schedulerAddCmd(prior, at, nameStyle), false); err != nil {
		return out, err
	}
	until := now().Add(spec.Timeout)
	if _, ok, err := oneRec(x, schedulerCmd()); err != nil || !ok {
		return out, &VerifyError{}
	}
	if _, err := x.Write(sshAddressCmd(csv(spec.Sources)), false); err != nil {
		return out, err
	}
	after, ok, err := oneRec(x, sshServiceCmd())
	if err != nil || !ok || canonicalList(after.kv["address"]) != csv(spec.Sources) {
		return out, &VerifyError{}
	}
	out.WriteOutcome = WriteOutcome{Status: domain.WritePending}
	out.Prior, out.Until = prior, until
	return out, nil
}

// canonicalList — каноничный вид списка адресов роутера (пусто, если разобрать нельзя).
func canonicalList(s string) string {
	list, err := domain.ParseSourceAddrs(s)
	if err != nil {
		return ""
	}
	return csv(list)
}

// ConfirmRestrict снимает задание отката: ограничение остаётся. Задания нет и адрес уже равен Sources — подтверждено
// ранее (already_applied); иначе откат уже сработал (отказ revert_happened).
func (c *Client) ConfirmRestrict(ctx context.Context, t Target, sources []string) (WriteResult, error) {
	var out WriteOutcome
	res, err := c.writeSession(ctx, t, WriteHooks{}, func(x *wsession) (err error) { out, err = doConfirm(x, sources); return })
	return WriteResult{Result: res, WriteOutcome: out}, err
}

func doConfirm(x rw, sources []string) (WriteOutcome, error) {
	_, pending, err := oneRec(x, schedulerCmd())
	if err != nil {
		return WriteOutcome{}, err
	}
	if !pending {
		svc, ok, err := oneRec(x, sshServiceCmd())
		if err != nil {
			return WriteOutcome{}, err
		}
		if ok && canonicalList(svc.kv["address"]) == csv(sources) {
			return WriteOutcome{Status: domain.WriteAlreadyApplied}, nil
		}
		return WriteOutcome{}, refuse(domain.RefuseReverted, "таймер отката уже сработал: прежний адрес SSH возвращён")
	}
	if _, err := x.Write("/system scheduler remove "+domain.RevertSchedulerName, false); err != nil {
		return WriteOutcome{}, err
	}
	if _, still, err := oneRec(x, schedulerCmd()); err != nil || still {
		return WriteOutcome{}, &VerifyError{}
	}
	return WriteOutcome{Status: domain.WriteApplied}, nil
}
