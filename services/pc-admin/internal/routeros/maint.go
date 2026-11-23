package routeros

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Обслуживание роутеров (шаг 10.22): бинарный бэкап, перезагрузка, обновление RouterOS и прошивки. Каждая команда —
// константа или строится из значений, которые собрал сам сервис (имя файла бэкапа вида pcadmin-<дата>-<время>.backup);
// пользовательского текста в командах нет. Всё, что не подтверждено официальной документацией MikroTik, помечено
// «проверить на тестовом роутере».

const (
	// MaintenancePolicy — права группы pcadmin при включённом обслуживании: reboot (перезагрузка), test (проверка
	// обновлений ходит в сеть) и ftp (передача файлов, нужна для скачивания бэкапа) сверх ssh,read,write. Право policy
	// (управление пользователями) не выдаётся никогда. Достаточность набора для установки пакетов — проверить на
	// тестовом роутере.
	MaintenancePolicy = "ssh,read,write,reboot,test,ftp"
	// updateCheckCmd — запрос сведений об обновлениях (`once` подтверждён для RouterOS 7; для 6 — проверить на тестовом
	// роутере, запасной вариант — без `once`).
	updateCheckCmd     = "/system package update check-for-updates once"
	updateCheckCmdOld  = "/system package update check-for-updates"
	updatePrintCmd     = "/system package update print"
	installCmd         = "/system package update install"
	jobsCmd            = "/system script job print terse without-paging"
	groupPolicyCmdName = "/user group print terse without-paging proplist=name,policy where name=" + domain.AccessGroup
	// rebootCmd и firmwareCmd — через :execute: сам `/system reboot` и `/system routerboard upgrade` спрашивают подтверждение
	// ([y/N]), а SSH-сервер MikroTik работает без pty. Обход подтверждён только сообщениями форума MikroTik — проверить на
	// тестовом роутере.
	rebootCmd   = ":execute {/system reboot}"
	firmwareCmd = ":execute {/system routerboard upgrade}"
	// minBackupMajor и minBackupMinor — dont-encrypt появился в 6.43; раньше файл без пароля шифруется паролем пользователя,
	// которого сервис не знает.
	minBackupMinor = 43
	// fetchTimeout — предел скачивания файла бэкапа.
	fetchTimeout = 120 * time.Second
	// firmwareSettleMin и firmwareSettleMax — сколько ждать окончания записи прошивки перед перезагрузкой.
	firmwareSettleMin = 10 * time.Second
	firmwareSettleMax = 60 * time.Second
)

var archRe = regexp.MustCompile(`^[a-z0-9_]{2,16}$`)

// FetchError — файл не удалось забрать по SCP.
type FetchError struct {
	// Unsupported — роутер не отдал файл по SCP (нет серверной части, не хватает прав): бинарный бэкап недоступен.
	Unsupported bool
	// TooLarge — размер файла больше предела.
	TooLarge bool
	Err      error
}

func (e *FetchError) Error() string {
	switch {
	case e.TooLarge:
		return "файл бэкапа больше предела"
	case e.Unsupported:
		return "роутер не отдаёт файл по SCP"
	}
	return "файл бэкапа не получен"
}

// Unwrap возвращает причину.
func (e *FetchError) Unwrap() error { return e.Err }

// ---- Сведения для проверок ----

// MaintSnapshot — свежее состояние роутера перед действием обслуживания и при ожидании возврата.
type MaintSnapshot struct {
	Version     string
	Uptime      int64
	HasUptime   bool
	Routerboard bool
	// Arch и FreeSpace — из /system resource print; FreeSpace -1 — не определено.
	Arch      string
	FreeSpace int64
	// Из /system package update print (без запроса проверки).
	Channel, Installed, Latest, StatusText string
	// Из /system routerboard print.
	FWCurrent, FWUpgrade string
}

// UpdateError классифицирует статус обновления роутера: ok — сведения получены, error — роутер не достучался до серверов
// MikroTik или вернул ошибку (тексты статусов подтверждены только частично — проверить на тестовом роутере).
func (s MaintSnapshot) UpdateError() bool {
	low := strings.ToLower(s.StatusText)
	if strings.Contains(low, "error") || strings.Contains(low, "could not") || strings.Contains(low, "unable") || strings.Contains(low, "fail") {
		return true
	}
	return s.Latest == ""
}

// Downloading — роутер сообщает, что скачивает или устанавливает пакеты.
func (s MaintSnapshot) Downloading() bool {
	low := strings.ToLower(s.StatusText)
	return strings.Contains(low, "download") || strings.Contains(low, "install") || strings.Contains(low, "reboot")
}

func readSnapshot(x rw) (MaintSnapshot, error) {
	info := x.Info()
	s := MaintSnapshot{Version: info.Version, Uptime: info.Uptime, HasUptime: info.HasUptime, Routerboard: info.Routerboard, FreeSpace: -1}
	res, err := x.Read(CmdResource)
	if err != nil {
		return s, err
	}
	kv := parseKV(res)
	if a := strings.ToLower(kv["architecture-name"]); archRe.MatchString(a) {
		s.Arch = a
	}
	if n, _, ok := ParseSize(kv["free-hdd-space"]); ok {
		s.FreeSpace = n
	}
	// Сведения об обновлениях и прошивке — по возможности: отказ команды не мешает остальному.
	if out, err := x.Read(updatePrintCmd); err == nil {
		u := parseKV(out)
		s.Channel, s.Installed, s.Latest = limit(u["channel"], 32), limit(u["installed-version"], maxVersionLen), limit(u["latest-version"], maxVersionLen)
		s.StatusText = limit(domain.SanitizeRouterText(u["status"]), 120)
	}
	if info.Routerboard {
		if out, err := x.Read(CmdRouterboard); err == nil {
			f := parseKV(out)
			s.FWCurrent, s.FWUpgrade = limit(f["current-firmware"], maxVersionLen), limit(f["upgrade-firmware"], maxVersionLen)
		}
	}
	return s, nil
}

var sizeRe = regexp.MustCompile(`^(\d+(?:\.\d+)?)\s*(B|KiB|MiB|GiB|kB|KB|MB|GB)?$`)

// ParseSize разбирает размер из вывода RouterOS: «12567» или «12.3KiB». Возвращает размер в байтах и допуск округления
// (у значения с долей он равен половине последнего знака).
func ParseSize(s string) (n, tol int64, ok bool) {
	m := sizeRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, 0, false
	}
	unit := int64(1)
	switch strings.ToLower(m[2]) {
	case "kib", "kb":
		unit = 1 << 10
	case "mib", "mb":
		unit = 1 << 20
	case "gib", "gb":
		unit = 1 << 30
	}
	f, err := strconv.ParseFloat(m[1], 64)
	if err != nil || f < 0 || f > 1e12 {
		return 0, 0, false
	}
	if !strings.Contains(m[1], ".") && unit == 1 {
		return int64(f), 0, true
	}
	return int64(f * float64(unit)), unit/10 + 1, true
}

// ---- Состояние (чтение) ----

// Maintainer — действия обслуживания на роутерах. Реализация — Client.
type Maintainer interface {
	State(ctx context.Context, t Target) (MaintSnapshot, Result, error)
	CheckUpdates(ctx context.Context, t Target) (UpdateCheck, error)
	CreateBackup(ctx context.Context, t Target, spec BackupSpec, h WriteHooks) (BackupResult, error)
	SetMaintenance(ctx context.Context, t Target, enable, dryRun bool, h WriteHooks) (WriteResult, error)
	Maintain(ctx context.Context, t Target, spec MaintSpec, h WriteHooks) (MaintLaunch, error)
}

var _ Maintainer = (*Client)(nil)

// State читает состояние роутера одним сеансом: версия, аптайм, место, архитектура, сведения об обновлениях и
// прошивке. Ничего не меняет; используется при ожидании возврата роутера.
func (c *Client) State(ctx context.Context, t Target) (MaintSnapshot, Result, error) {
	var snap MaintSnapshot
	res, err := c.writeSession(ctx, t, WriteHooks{}, func(x *wsession) (err error) { snap, err = readSnapshot(x); return })
	return snap, res, err
}

// UpdateCheck — результат проверки обновлений.
type UpdateCheck struct {
	Result
	Snapshot MaintSnapshot
}

// CheckUpdates запрашивает у роутера сведения об обновлениях (канал не меняется) и читает результат.
func (c *Client) CheckUpdates(ctx context.Context, t Target) (UpdateCheck, error) {
	var out UpdateCheck
	res, err := c.writeSession(ctx, t, WriteHooks{}, func(x *wsession) (err error) { out.Snapshot, err = doCheckUpdates(x); return })
	out.Result = res
	return out, err
}

// updatePollMax и updatePollStep — сколько и как часто читать статус, пока роутер проверяет обновления.
const (
	updatePollMax  = 10
	updatePollStep = 2 * time.Second
)

func doCheckUpdates(x mrw) (MaintSnapshot, error) {
	if _, err := x.Run(updateCheckCmd, nil); err != nil {
		var re *Error
		if !errors.As(err, &re) || re.Code != CodeCommandFailed {
			return MaintSnapshot{}, err
		}
		if _, err := x.Run(updateCheckCmdOld, nil); err != nil {
			return MaintSnapshot{}, err
		}
	}
	var snap MaintSnapshot
	for i := 0; i < updatePollMax; i++ {
		var err error
		if snap, err = readSnapshot(x); err != nil {
			return snap, err
		}
		if !strings.Contains(strings.ToLower(snap.StatusText), "check") {
			break
		}
		if err := x.Wait(updatePollStep); err != nil {
			return snap, err
		}
	}
	return snap, nil
}

// ---- Расширение сеанса ----

// mrw — то, что нужно операциям обслуживания от сеанса сверх rw.
type mrw interface {
	rw
	// Run выполняет команду записи с произвольным допустимым выводом (ok == nil — любой, кроме текста ошибки RouterOS).
	Run(cmd string, ok func(out string) bool) (string, error)
	// Launch отправляет команду, после которой соединение обычно обрывается (перезагрузка, установка): обрыв и молчание —
	// норма. Ошибка — только если команда не ушла или роутер явно её отклонил.
	Launch(cmd string) error
	Wait(d time.Duration) error
	Fetch(file string, max int64) ([]byte, error)
	SaveBackup(content []byte, sum string) error
}

var _ mrw = (*wsession)(nil)

// Run — команда записи, у которой вывод может быть непустым (сообщения вида «saved»).
func (s *wsession) Run(cmd string, ok func(string) bool) (string, error) {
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
	case routerFailure(out) != failNone || routerFailure(CleanOutput(e)) != failNone:
		return "", &Error{Code: CodeCommandFailed}
	case ok != nil && !ok(out):
		return "", &Error{Code: CodeCommandFailed}
	}
	return out, nil
}

// Launch — см. mrw.Launch.
func (s *wsession) Launch(cmd string) error {
	o, e, sent, err := s.c.execWrite(s.ctx, s.client, cmd)
	if sent {
		s.wrote = true
	}
	if !sent {
		return &Error{Code: CodeCommandFailed, Err: err}
	}
	var ee *ssh.ExitError
	if errors.As(err, &ee) && ee.ExitStatus() != 0 {
		return &Error{Code: CodeCommandFailed}
	}
	if routerFailure(CleanOutput(o)) != failNone || routerFailure(CleanOutput(e)) != failNone {
		return &Error{Code: CodeCommandFailed}
	}
	return nil
}

// Wait ждёт d или конца сеанса.
func (s *wsession) Wait(d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-s.ctx.Done():
		return &Error{Code: CodeTimeout, Err: s.ctx.Err()}
	}
}

// Fetch забирает файл по SCP (scp.go).
func (s *wsession) Fetch(file string, max int64) ([]byte, error) {
	return s.c.scpFetch(s.ctx, s.client, file, max)
}

// SaveBackup передаёт скачанный бэкап сохранителю сервиса.
func (s *wsession) SaveBackup(content []byte, sum string) error {
	if s.hooks.Backup == nil {
		return errors.New("не задан сохранитель бэкапов")
	}
	return s.hooks.Backup(s.ctx, BackupData{Content: content, SHA256: sum})
}

// BackupData — скачанный бинарный бэкап.
type BackupData struct {
	Content []byte
	SHA256  string
}

// maintSession — как writeSession, но со сроком на скачивание файла и ожидание записи прошивки.
func (c *Client) maintSession(ctx context.Context, t Target, h WriteHooks, fn func(x *wsession) error) (Result, error) {
	timeout := 2*c.cfg.ExportTimeout + c.cfg.SessionTimeout + c.cfg.DialTimeout + fetchTimeout + firmwareSettleMax
	return c.session(ctx, t, timeout, func(sctx context.Context, client *ssh.Client, res *Result) error {
		x := &wsession{c: c, ctx: sctx, client: client, info: res.Info, hooks: h, budget: c.cfg.MaxOutput * 4}
		err := fn(x)
		if x.wrote && h.PostChange != nil && sctx.Err() == nil {
			x.snapshotAfter()
		}
		return err
	})
}

// ---- Права обслуживания ----

func policySet(s string) string {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(s)), ",")
	out := parts[:0]
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// SetMaintenance включает (MaintenancePolicy) или выключает (AccessPolicy) права обслуживания у группы pcadmin. Вход —
// администратором по паролю (target вызывающего); результат проверяется чтением группы.
func (c *Client) SetMaintenance(ctx context.Context, t Target, enable, dryRun bool, h WriteHooks) (WriteResult, error) {
	var out WriteOutcome
	res, err := c.writeSession(ctx, t, h, func(x *wsession) (err error) { out, err = doSetMaintenance(x, enable, dryRun); return })
	return WriteResult{Result: res, WriteOutcome: out}, err
}

func doSetMaintenance(x rw, enable, dryRun bool) (WriteOutcome, error) {
	want := AccessPolicy
	if enable {
		want = MaintenancePolicy
	}
	g, ok, err := oneRec(x, groupPolicyCmdName)
	if err != nil {
		return WriteOutcome{}, err
	}
	if !ok {
		return WriteOutcome{}, refuse(domain.RefuseNotConfigured, "группа pcadmin на роутере не найдена: сначала установите доступ по ключу")
	}
	if policySet(g.kv["policy"]) == policySet(want) {
		return WriteOutcome{Status: domain.WriteAlreadyApplied}, nil
	}
	if dryRun {
		return WriteOutcome{Status: domain.WriteDryRun}, nil
	}
	if err := x.Snapshot(); err != nil {
		return WriteOutcome{}, err
	}
	if _, err := x.Write("/user group set "+domain.AccessGroup+" policy="+want, false); err != nil {
		return WriteOutcome{}, err
	}
	after, ok, err := oneRec(x, groupPolicyCmdName)
	if err != nil || !ok || policySet(after.kv["policy"]) != policySet(want) {
		return WriteOutcome{}, &VerifyError{}
	}
	return WriteOutcome{Status: domain.WriteApplied}, nil
}

// ---- Бинарный бэкап ----

// BackupSpec — что и как забрать: Base — имя файла без расширения (domain.BackupFileBase); MaxBytes — предел размера.
type BackupSpec struct {
	Base     string
	MaxBytes int64
	DryRun   bool
}

// BackupResult — итог бэкапа.
type BackupResult struct {
	Result
	Status string
	Size   int64
	SHA256 string
}

// CreateBackup создаёт бэкап на роутере, забирает его по SCP, проверяет размер и целостность, передаёт в WriteHooks.Backup
// и удаляет файл на роутере. Конфигурация роутера не меняется, поэтому снимок конфигурации «до» не снимается.
func (c *Client) CreateBackup(ctx context.Context, t Target, spec BackupSpec, h WriteHooks) (BackupResult, error) {
	var out BackupResult
	res, err := c.maintSession(ctx, t, h, func(x *wsession) (err error) { out, err = doBackup(x, spec); return })
	out.Result = res
	return out, err
}

func fileInfoCmd(file string) string {
	return "/file print terse without-paging proplist=name,size where name=" + file
}

func backupSaveCmd(base string) string {
	return "/system backup save name=" + base + " dont-encrypt=yes"
}

func fileRemoveCmd(file string) string { return "/file remove " + file }

func backupSupported(version string) bool {
	if majorVersion(version) != 6 {
		return majorVersion(version) > 6
	}
	rest := strings.TrimPrefix(strings.Fields(version + " ")[0], "6.")
	n := 0
	for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
		n++
	}
	minor, err := strconv.Atoi(rest[:n])
	return err == nil && minor >= minBackupMinor
}

func doBackup(x mrw, spec BackupSpec) (BackupResult, error) {
	file := spec.Base + ".backup"
	if !domain.OwnBackupFile(file) {
		return BackupResult{}, errors.New("имя файла бэкапа не прошло проверку")
	}
	if !backupSupported(x.Info().Version) {
		return BackupResult{}, &domain.MaintRefusal{Code: domain.RefuseBackupUnavailable,
			Detail: "бинарный бэкап без пароля возможен с RouterOS 6.43: на этой версии он шифруется паролем пользователя"}
	}
	if _, exists, err := oneRec(x, fileInfoCmd(file)); err != nil {
		return BackupResult{}, err
	} else if exists {
		return BackupResult{}, refuse(domain.RefuseConflict, "файл бэкапа с таким именем уже есть на роутере: повторите через секунду")
	}
	if spec.DryRun {
		return BackupResult{Status: domain.WriteDryRun}, nil
	}
	if _, err := x.Run(backupSaveCmd(spec.Base), nil); err != nil {
		return BackupResult{}, err
	}
	// Файл создан: что бы дальше ни случилось, убираем его с роутера (только свой, по проверенному имени).
	defer func() { _, _ = x.Run(fileRemoveCmd(file), nil) }()

	rec, ok, err := oneRec(x, fileInfoCmd(file))
	if err != nil || !ok {
		return BackupResult{}, &VerifyError{}
	}
	remote, tol, sok := ParseSize(rec.kv["size"])
	if !sok || remote <= 0 {
		return BackupResult{}, &VerifyError{}
	}
	if remote > spec.MaxBytes {
		return BackupResult{}, &FetchError{TooLarge: true}
	}
	content, err := x.Fetch(file, spec.MaxBytes)
	if err != nil {
		return BackupResult{}, err
	}
	if d := int64(len(content)) - remote; d > tol || -d > tol {
		return BackupResult{}, &VerifyError{}
	}
	sum := sha256.Sum256(content)
	hexSum := hex.EncodeToString(sum[:])
	if err := x.SaveBackup(content, hexSum); err != nil {
		return BackupResult{}, &SnapshotError{Err: err}
	}
	return BackupResult{Status: domain.WriteApplied, Size: int64(len(content)), SHA256: hexSum}, nil
}

// ---- Перезагрузка, обновление, прошивка ----

// MaintSpec — тяжёлое действие: Kind — domain.MaintReboot, MaintUpdate или MaintFirmware. Approved — разрешённая версия
// линейки (обновление), MinFree — минимум свободного места, Backup — параметры бэкапа «до» (обновление).
type MaintSpec struct {
	Kind     string
	Approved string
	MinFree  int64
	DryRun   bool
	Backup   BackupSpec
}

// MaintLaunch — итог запуска: состояние роутера до команды и, у обновления, результат свежей проверки.
type MaintLaunch struct {
	Result
	// Status — dry_run или started (команда отправлена; дальше ждёт вызывающий).
	Status string
	Before MaintSnapshot
}

// Maintain выполняет сеанс запуска: проверки, снимок конфигурации «до», [бэкап «до»], команду. Возврат роутера ждёт
// вызывающий: обрыв после отправки команды — ожидаемое событие, а не ошибка.
func (c *Client) Maintain(ctx context.Context, t Target, spec MaintSpec, h WriteHooks) (MaintLaunch, error) {
	var out MaintLaunch
	res, err := c.maintSession(ctx, t, h, func(x *wsession) (err error) {
		switch spec.Kind {
		case domain.MaintReboot:
			out, err = doReboot(x, spec)
		case domain.MaintUpdate:
			out, err = doInstall(x, spec)
		case domain.MaintFirmware:
			out, err = doFirmware(x, spec)
		default:
			err = errors.New("неизвестный вид операции обслуживания")
		}
		return
	})
	out.Result = res
	return out, err
}

func doReboot(x mrw, spec MaintSpec) (MaintLaunch, error) {
	before, err := readSnapshot(x)
	if err != nil {
		return MaintLaunch{}, err
	}
	if spec.DryRun {
		return MaintLaunch{Status: domain.WriteDryRun, Before: before}, nil
	}
	if err := x.Snapshot(); err != nil {
		return MaintLaunch{}, err
	}
	if err := x.Launch(rebootCmd); err != nil {
		return MaintLaunch{}, err
	}
	return MaintLaunch{Status: "started", Before: before}, nil
}

func doInstall(x mrw, spec MaintSpec) (MaintLaunch, error) {
	if _, ok := domain.ParseStableVersion(spec.Approved); !ok {
		return MaintLaunch{}, &domain.MaintRefusal{Code: domain.RefuseNotApproved, Detail: "для линейки роутера не утверждена разрешённая версия"}
	}
	before, err := doCheckUpdates(x)
	if err != nil {
		return MaintLaunch{}, err
	}
	if err := checkInstallable(before, spec); err != nil {
		return MaintLaunch{Before: before}, err
	}
	if spec.DryRun {
		return MaintLaunch{Status: domain.WriteDryRun, Before: before}, nil
	}
	if err := x.Snapshot(); err != nil {
		return MaintLaunch{}, err
	}
	// Бэкап «до» обязателен: нет бэкапа — нет обновления.
	if _, err := doBackup(x, spec.Backup); err != nil {
		return MaintLaunch{Before: before}, err
	}
	if err := x.Launch(installCmd); err != nil {
		return MaintLaunch{}, err
	}
	return MaintLaunch{Status: "started", Before: before}, nil
}

// checkInstallable — условия обновления по свежим сведениям роутера.
func checkInstallable(s MaintSnapshot, spec MaintSpec) error {
	if s.UpdateError() {
		return &domain.MaintRefusal{Code: domain.RefuseNotReady, Detail: "роутер не получил сведения об обновлениях (нет связи с серверами MikroTik?)"}
	}
	cur, ok1 := domain.ParseROSVersion(s.Version)
	latest, ok2 := domain.ParseStableVersion(strings.Fields(s.Latest + " ")[0])
	appr, ok3 := domain.ParseStableVersion(spec.Approved)
	switch {
	case !ok1 || !ok2 || !ok3:
		return &domain.MaintRefusal{Code: domain.RefuseNotReady, Detail: "версия роутера или последняя версия канала не разобраны (rc и beta не поддерживаются)"}
	case cur[0] != latest[0] || cur[0] != appr[0]:
		return &domain.MaintRefusal{Code: domain.RefuseMajorUpgrade, Detail: "смена основной версии RouterOS этим шагом не поддерживается"}
	case latest.Compare(appr) != 0:
		return &domain.MaintRefusal{Code: domain.RefuseNotApproved, Detail: "последняя версия канала на роутере не равна разрешённой версии линейки"}
	case cur.Compare(latest) > 0:
		return &domain.MaintRefusal{Code: domain.RefuseMajorUpgrade, Detail: "понижение версии не поддерживается"}
	case cur.Compare(latest) == 0:
		return &domain.MaintRefusal{Code: domain.RefuseNotReady, Detail: "на роутере уже установлена разрешённая версия"}
	case s.Arch == "":
		return &domain.MaintRefusal{Code: domain.RefuseNotReady, Detail: "архитектура роутера не определена"}
	case s.FreeSpace < 0:
		return &domain.MaintRefusal{Code: domain.RefuseInsufficientSpace, Detail: "свободное место на роутере не определено"}
	case s.FreeSpace < spec.MinFree:
		return &domain.MaintRefusal{Code: domain.RefuseInsufficientSpace, Detail: fmt.Sprintf("свободного места %d МиБ, нужно не меньше %d МиБ", s.FreeSpace>>20, spec.MinFree>>20)}
	}
	return nil
}

func doFirmware(x mrw, spec MaintSpec) (MaintLaunch, error) {
	before, err := readSnapshot(x)
	if err != nil {
		return MaintLaunch{}, err
	}
	switch {
	case !before.Routerboard:
		return MaintLaunch{Before: before}, &domain.MaintRefusal{Code: domain.RefuseNotReady, Detail: "у роутера нет RouterBOARD (CHR или x86): прошивка не обновляется"}
	case before.FWCurrent == "" || before.FWUpgrade == "":
		return MaintLaunch{Before: before}, &domain.MaintRefusal{Code: domain.RefuseNotReady, Detail: "версии прошивки не прочитаны"}
	case before.FWCurrent == before.FWUpgrade:
		return MaintLaunch{Before: before}, &domain.MaintRefusal{Code: domain.RefuseNotReady, Detail: "прошивка уже актуальна"}
	}
	if spec.DryRun {
		return MaintLaunch{Status: domain.WriteDryRun, Before: before}, nil
	}
	if err := x.Snapshot(); err != nil {
		return MaintLaunch{}, err
	}
	if err := x.Launch(firmwareCmd); err != nil {
		return MaintLaunch{}, err
	}
	// Перезагрузка во время записи прошивки недопустима: ждём конца задания; не удалось подтвердить — не перезагружаем.
	if err := waitFirmwareJob(x); err != nil {
		return MaintLaunch{Before: before}, err
	}
	if err := x.Launch(rebootCmd); err != nil {
		return MaintLaunch{Before: before}, err
	}
	return MaintLaunch{Status: "started", Before: before}, nil
}

// FirmwareUnconfirmedError — конец записи прошивки подтвердить нельзя; перезагрузка не выполнялась.
type FirmwareUnconfirmedError struct{}

func (*FirmwareUnconfirmedError) Error() string {
	return "конец записи прошивки не подтверждён"
}

// waitFirmwareJob ждёт, пока в списке заданий роутера не останется задания с routerboard (список читается
// `/system script job print`; формат — проверить на тестовом роутере).
func waitFirmwareJob(x mrw) error {
	if err := x.Wait(firmwareSettleMin); err != nil {
		return err
	}
	for waited := firmwareSettleMin; waited <= firmwareSettleMax; waited += 3 * time.Second {
		out, err := x.Read(jobsCmd)
		if err != nil {
			return &FirmwareUnconfirmedError{}
		}
		if !strings.Contains(strings.ToLower(out), "routerboard") {
			return nil
		}
		if err := x.Wait(3 * time.Second); err != nil {
			return err
		}
	}
	return &FirmwareUnconfirmedError{}
}
