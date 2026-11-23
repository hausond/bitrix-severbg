package domain

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Обслуживание роутеров MikroTik (шаг 10.22): бинарные бэкапы, перезагрузка, обновление RouterOS и прошивки. Чистые типы
// и проверки без ввода-вывода. Единственные значения от пользователя — id роутера, название объекта (слово
// подтверждения) и «разрешённая версия»; в команды на роутер ничего из этого не попадает, кроме собственных имён файлов,
// которые строит сервис.

// Действия аудита обслуживания. В записи — id роутера и итог; без адресов, названий и значений.
const (
	ActionRouterBackupCreate   = "router_backup_create"
	ActionRouterBackupDownload = "router_backup_download"
	ActionRouterBackupDelete   = "router_backup_delete"
	ActionRouterReboot         = "router_reboot"
	ActionRouterUpdateCheck    = "router_update_check"
	ActionRouterUpdateInstall  = "router_update_install"
	ActionRouterFirmware       = "router_firmware_upgrade"
	ActionRouterUpdateApprove  = "router_update_approve"
	ActionRouterMaintAccess    = "router_maintenance_access"
)

// Эндпоинты обслуживания (имя в метриках и отпечатке запроса).
const (
	OpRouterBackupCreate Operation = "createRouterBackup"
	OpRouterReboot       Operation = "rebootRouter"
	OpRouterUpdateCheck  Operation = "checkRouterUpdates"
	OpRouterUpdateApprov Operation = "setRouterApprovedVersion"
	OpRouterUpdateInst   Operation = "installRouterUpdate"
	OpRouterFirmware     Operation = "upgradeRouterFirmware"
	OpRouterMaintAccess  Operation = "setRouterMaintenanceAccess"
)

// Виды тяжёлых операций.
const (
	MaintReboot   = "reboot"
	MaintUpdate   = "update"
	MaintFirmware = "firmware"
)

// Состояния операции обслуживания.
const (
	MaintRunning         = "running"
	MaintReturned        = "returned"
	MaintUpdated         = "updated"
	MaintNotReturned     = "not_returned"
	MaintVersionMismatch = "version_mismatch"
	MaintFailed          = "failed"
	MaintInterrupted     = "interrupted"
)

// MaintAttentionState — исходы, после которых роутер «ожидает осмотра» (открыто критичное событие).
func MaintAttentionState(state string) bool {
	switch state {
	case MaintNotReturned, MaintVersionMismatch, MaintInterrupted:
		return true
	}
	return false
}

// MaintDone — операция завершена (в том числе неудачно).
func MaintDone(state string) bool { return state != MaintRunning }

// Коды итогов операции (поле code) и отказов.
const (
	MaintCodeRebootNotStarted    = "reboot_not_started"
	MaintCodeDownloadFailed      = "download_failed"
	MaintCodeInstallNotStarted   = "install_not_started"
	MaintCodeFirmwareUnconfirmed = "firmware_unconfirmed"
	MaintCodeFirmwareNotApplied  = "firmware_not_applied"
	MaintCodeAuthFailed          = "auth_failed"
	MaintCodeServiceRestarted    = "service_restarted"
	MaintCodeCommandRefused      = "command_refused"
)

// Отказы обслуживания (409): к роутеру ничего не отправлялось или в сеансе нашли несоответствие до команды.
const (
	RefuseMaintBusy         = "maintenance_in_progress"
	RefuseNotReady          = "router_not_ready"
	RefuseUnreachableOpen   = "unreachable_open"
	RefuseRebootCooldown    = "reboot_cooldown"
	RefuseNotApproved       = "version_not_approved"
	RefuseMajorUpgrade      = "major_upgrade_not_supported"
	RefuseInsufficientSpace = "insufficient_space"
	RefuseBackupUnavailable = "backup_unavailable"
)

// MaintRefusal — отказ обслуживания с собственным кодом. Detail — безопасное объяснение без адресов и названий.
type MaintRefusal struct {
	Code   string
	Detail string
	// Audited — отказ уже записан в аудит (отказ внутри сеанса).
	Audited bool
}

func (e *MaintRefusal) Error() string {
	return "обслуживание отклонено: " + e.Code
}

// ---- Версии ----

var (
	stableVersionRe = regexp.MustCompile(`^\d+\.\d+(\.\d+)?$`)
	rosVersionRe    = regexp.MustCompile(`^(\d+)\.(\d+)(?:\.(\d+))?`)
)

// Version — числовые части версии RouterOS: основная, вторая, третья (отсутствующая — 0).
type Version [3]int

// Compare возвращает -1, 0 или 1.
func (v Version) Compare(o Version) int {
	for i := range v {
		switch {
		case v[i] < o[i]:
			return -1
		case v[i] > o[i]:
			return 1
		}
	}
	return 0
}

// ParseStableVersion разбирает стабильную версию строго по шаблону `^\d+\.\d+(\.\d+)?$` (без rc, beta и хвостов).
func ParseStableVersion(s string) (Version, bool) {
	if len(s) > 16 || !stableVersionRe.MatchString(s) {
		return Version{}, false
	}
	return parseVersionNumbers(strings.Split(s, "."))
}

// ParseROSVersion разбирает версию из вывода роутера («7.14.3 (stable)», «6.49.10 (long-term)»): первое слово должно быть
// стабильной версией; «7.15rc1», «7.16beta2» и всё прочее — не разбирается.
func ParseROSVersion(s string) (Version, bool) {
	f := strings.Fields(s)
	if len(f) == 0 {
		return Version{}, false
	}
	return ParseStableVersion(f[0])
}

func parseVersionNumbers(parts []string) (Version, bool) {
	var v Version
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 9999 {
			return Version{}, false
		}
		v[i] = n
	}
	return v, true
}

// RouterMajor — линейка RouterOS (основная часть версии); 0 — версия не разобрана.
func RouterMajor(s string) int {
	if m := rosVersionRe.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

// CheckApprovedVersion проверяет «разрешённую версию» для линейки major (6 или 7): стабильная, мажор совпадает с линейкой.
func CheckApprovedVersion(major int, version string) (string, error) {
	if major != 6 && major != 7 {
		return "", &FieldError{Field: "major", Reason: "ожидается линейка 6 или 7"}
	}
	v, ok := ParseStableVersion(version)
	if !ok {
		return "", &FieldError{Field: "version", Reason: "ожидается стабильная версия вида 7.14.3 или 6.49 (без rc, beta и пояснений)"}
	}
	if v[0] != major {
		return "", &FieldError{Field: "version", Reason: "основная часть версии не совпадает с линейкой"}
	}
	return version, nil
}

// Состояния роутера относительно разрешённой версии линейки.
const (
	UpdateCurrent  = "current"
	UpdateOutdated = "outdated"
	UpdateAhead    = "ahead"
	UpdateUnknown  = "unknown"
)

// UpdateState сравнивает установленную версию с разрешённой версией её линейки. Нет разрешённой, не разобралась любая из
// версий или линейки разные — unknown.
func UpdateState(installed, approved string) string {
	iv, ok1 := ParseROSVersion(installed)
	av, ok2 := ParseStableVersion(approved)
	if !ok1 || !ok2 || iv[0] != av[0] {
		return UpdateUnknown
	}
	switch iv.Compare(av) {
	case 0:
		return UpdateCurrent
	case -1:
		return UpdateOutdated
	}
	return UpdateAhead
}

// ---- Подтверждение ----

// maxConfirmBytes — предел длины слова подтверждения (название объекта): всё, что длиннее, заведомо не совпадёт.
const maxConfirmBytes = 256

// CheckConfirmName сверяет слово подтверждения с названием объекта роутера: точное совпадение, без обрезки и
// нормализации. Значение никуда не отправляется — только сравнивается.
func CheckConfirmName(confirm, name string) error {
	if name == "" {
		return &FieldError{Field: "confirm", Reason: "у роутера не задано название объекта: подтверждение невозможно"}
	}
	if len(confirm) > maxConfirmBytes || !utf8.ValidString(confirm) {
		return &FieldError{Field: "confirm", Reason: "название объекта не совпадает"}
	}
	for _, r := range confirm {
		if unicode.IsControl(r) {
			return &FieldError{Field: "confirm", Reason: "название объекта не совпадает"}
		}
	}
	if confirm != name {
		return &FieldError{Field: "confirm", Reason: "название объекта не совпадает: введите его точно, как в реестре"}
	}
	return nil
}

// ---- Модели ----

// MaintenanceOp — тяжёлая операция обслуживания роутера.
type MaintenanceOp struct {
	ID              int64
	RouterID        string
	Kind            string
	State           string
	StartedAt       time.Time
	FinishedAt      *time.Time
	VersionBefore   string
	VersionAfter    string
	TargetVersion   string
	UptimeBefore    *int64
	DowntimeSeconds *int64
	Code            string
	Actor           string
}

// Причины бинарных бэкапов.
const (
	BackupManual    = "manual"
	BackupScheduled = "scheduled"
	BackupPreUpdate = "pre-update"
)

// DefaultBackupKeep, DefaultBackupMaxBytes и MaxPreUpdateBackups — пределы хранения бэкапов.
const (
	DefaultBackupKeep     = 4
	DefaultBackupMaxBytes = 16 << 20
	MaxPreUpdateBackups   = 2
)

// RouterBackup — бинарный бэкап роутера. Content (шифрованный в базе) заполняется только при скачивании.
type RouterBackup struct {
	ID       int64
	RouterID string
	TakenAt  time.Time
	Reason   string
	Size     int64
	SHA256   string
	Content  []byte
}

// BackupSave — бэкап для сохранения. Keep — сколько обычных (manual, scheduled) хранить на роутер.
type BackupSave struct {
	Reason  string
	Content []byte
	SHA256  string
	Keep    int
}

var backupFileRe = regexp.MustCompile(`^pcadmin-\d{8}-\d{6}\.backup$`)

// BackupFileBase — имя файла бэкапа без расширения: «pcadmin-<дата>-<время>» по UTC. Его строит только сервис.
func BackupFileBase(t time.Time) string { return "pcadmin-" + t.UTC().Format("20060102-150405") }

// OwnBackupFile — имя файла бэкапа, созданного сервисом (удалять на роутере можно только такие).
func OwnBackupFile(name string) bool { return backupFileRe.MatchString(name) }

// BackupDownloadName — имя вложения при скачивании: без адреса и названия роутера.
func BackupDownloadName(b RouterBackup) string {
	return fmt.Sprintf("%s-%d.backup", BackupFileBase(b.TakenAt), b.ID)
}

// UpdateInfo — результат проверки обновлений и связанные сведения роутера (хранится в данных роутера).
type UpdateInfo struct {
	CheckedAt       time.Time
	Channel         string
	Installed       string
	Latest          string
	StatusText      string
	ErrorCode       string
	FirmwareCurrent string
	FirmwareUpgrade string
	Architecture    string
	FreeSpace       *int64
}

// FirmwareOutdated — прошивка отличается от доступной.
func (u UpdateInfo) FirmwareOutdated() bool {
	return u.FirmwareCurrent != "" && u.FirmwareUpgrade != "" && u.FirmwareCurrent != u.FirmwareUpgrade
}

// ApprovedVersion — разрешённая версия линейки.
type ApprovedVersion struct {
	Major      int
	Version    string
	ApprovedAt time.Time
	ApprovedBy string
}

// UpdateRow — строка сводки парка.
type UpdateRow struct {
	RouterID    string
	Name        string
	ROSVersion  string
	Major       int
	Update      *UpdateInfo
	State       string
	LastBackup  *time.Time
	Maintenance bool
	Op          *MaintenanceOp
}

// Оценки для предпросмотра (на живых роутерах не измерялись).
const (
	EstimatedRebootDowntime = "обычно 1–3 минуты; если роутер не вернётся — событие «ожидает осмотра»"
	EstimatedUpdateDowntime = "обычно 3–10 минут (загрузка пакетов, перезагрузка); откатить без выезда на объект нельзя"
)
