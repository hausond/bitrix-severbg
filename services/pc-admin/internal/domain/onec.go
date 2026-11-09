package domain

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Контроль версий платформы 1С:Предприятие (шаг 10.16a). «Версия 1С» здесь — версия платформы, как она записана
// в списке установленного ПО (инвентаризация, этап г); конфигурации (Бухгалтерия, ЗУП …) вне охвата.

// OneCPlatformMajor — первое число версии платформы (8.x.y.z). По нему отсекаются чужие четвёрки чисел
// (разрядность «64», даты, версии других программ).
const OneCPlatformMajor = 8

// OneCVersion — версия платформы из четырёх чисел. Сравнивается по компонентам как числа: 8.3.9.x < 8.3.10.x.
type OneCVersion [4]int

// String — «8.3.27.2342».
func (v OneCVersion) String() string {
	return fmt.Sprintf("%d.%d.%d.%d", v[0], v[1], v[2], v[3])
}

// Compare возвращает -1, 0 или 1.
func (v OneCVersion) Compare(o OneCVersion) int {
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

// ParseOneCVersion разбирает версию строкой «8.3.27.2342»: ровно четыре числа через точку, первое — 8.
func ParseOneCVersion(s string) (OneCVersion, bool) {
	parts := strings.Split(strings.TrimSpace(s), ".")
	if len(parts) != 4 {
		return OneCVersion{}, false
	}
	var v OneCVersion
	for i, p := range parts {
		if p == "" || len(p) > 6 {
			return OneCVersion{}, false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return OneCVersion{}, false
		}
		v[i] = n
	}
	if v[0] != OneCPlatformMajor {
		return OneCVersion{}, false
	}
	return v, true
}

// nameVersionRe — четыре числа через «.» или «_», первое — 8, с границами: слева и справа не цифра.
var nameVersionRe = regexp.MustCompile(`(?:^|[^0-9])(8)[._]([0-9]{1,5})[._]([0-9]{1,5})[._]([0-9]{1,5})(?:$|[^0-9])`)

// OneCVersionFromName достаёт версию из имени каталога или файла на обменке: «8.3.24.1667», «8_3_24_1667»,
// «setuptc64_8_3_24_1667.rar». Разрядность («64») в версию не попадает: версия начинается с числа 8.
func OneCVersionFromName(name string) (OneCVersion, bool) {
	m := nameVersionRe.FindStringSubmatch(name)
	if m == nil {
		return OneCVersion{}, false
	}
	var v OneCVersion
	for i := 0; i < 4; i++ {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return OneCVersion{}, false
		}
		v[i] = n
	}
	return v, true
}

// OneCInstall — установленная на машине платформа.
type OneCInstall struct {
	Version OneCVersion
	Arch    int
}

// Название записи ПО: «1С:Предприятие 8.3 (8.3.22.1923)», «1C:Enterprise 8.3 (x86-64)». В названиях встречаются
// и латинская C, и кириллическая С; регистр любой. Класс [cс] — латинская и кириллическая буквы.
var (
	oneCNameRe  = regexp.MustCompile(`(?i)^\s*1\s*[cс]\s*[:：]?\s*(?:предприятие|enterprise)`)
	oneCParenRe = regexp.MustCompile(`\(\s*([0-9]+\.[0-9]+\.[0-9]+\.[0-9]+)\s*\)`)
)

// IsOneCPlatformName — название записи ПО похоже на платформу 1С:Предприятие.
func IsOneCPlatformName(name string) bool {
	if !oneCNameRe.MatchString(name) {
		return false
	}
	// «1C:Enterprise Development Tools» — среда разработки, а не платформа.
	return !strings.Contains(strings.ToLower(name), "development tools")
}

// OneCInstalls отбирает из списка ПО машины установленные платформы 1С. Версия — из поля Version записи, а если
// она пустая или не из четырёх чисел — из скобок в названии; запись без определимой версии пропускается. Дубли
// (версия, разрядность) убираются. Порядок — от новых версий к старым, при равенстве 64 бита раньше 32.
func OneCInstalls(items []SoftwareItem) []OneCInstall {
	type key struct {
		v    OneCVersion
		arch int
	}
	seen := map[key]struct{}{}
	var out []OneCInstall
	for _, it := range items {
		if !IsOneCPlatformName(it.Name) {
			continue
		}
		v, ok := ParseOneCVersion(it.Version)
		if !ok {
			m := oneCParenRe.FindStringSubmatch(it.Name)
			if m == nil {
				continue
			}
			if v, ok = ParseOneCVersion(m[1]); !ok {
				continue
			}
		}
		k := key{v, it.Arch}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, OneCInstall{Version: v, Arch: it.Arch})
	}
	sort.Slice(out, func(i, j int) bool {
		if c := out[i].Version.Compare(out[j].Version); c != 0 {
			return c > 0
		}
		return out[i].Arch > out[j].Arch
	})
	return out
}

// OneCStatus — статус машины относительно эталона. Вычисляется при чтении, не хранится.
type OneCStatus string

// Статусы.
const (
	OneCCurrent  OneCStatus = "current"
	OneCOutdated OneCStatus = "outdated"
	OneCAhead    OneCStatus = "ahead"
	OneCNoData   OneCStatus = "no_data"
	OneCNone     OneCStatus = "none"
)

// ValidOneCStatus — значение фильтра status.
func ValidOneCStatus(s string) bool {
	switch OneCStatus(s) {
	case OneCCurrent, OneCOutdated, OneCAhead, OneCNoData, OneCNone:
		return true
	}
	return false
}

// Причины статуса no_data (кроме кодов ошибок опроса ПО, которые передаются как есть).
const (
	OneCReasonReferenceUnknown = "reference_unknown"
	OneCReasonNoSnapshot       = "no_snapshot"
)

// OneCClass — статус и, для no_data, причина.
type OneCClass struct {
	Status OneCStatus
	Reason string
}

// ClassifyOneC вычисляет статус машины. ref — эталон (nil — не определён); installed — платформы из снимка ПО;
// collected — когда собран снимок (nil — снимка нет); softwareErr — код ошибки последнего опроса ПО (пусто — удался).
// Порядок проверок: нет снимка или последний опрос не удался → no_data; платформы нет → none; эталон не определён →
// no_data; эталонная установлена → current; самая новая выше эталона → ahead; иначе → outdated.
func ClassifyOneC(ref *OneCVersion, installed []OneCInstall, collected *time.Time, softwareErr string) OneCClass {
	switch {
	case softwareErr != "":
		return OneCClass{OneCNoData, softwareErr}
	case collected == nil:
		return OneCClass{OneCNoData, OneCReasonNoSnapshot}
	case len(installed) == 0:
		return OneCClass{Status: OneCNone}
	case ref == nil:
		return OneCClass{OneCNoData, OneCReasonReferenceUnknown}
	}
	max := installed[0].Version
	for _, in := range installed {
		if in.Version == *ref {
			return OneCClass{Status: OneCCurrent}
		}
		if in.Version.Compare(max) > 0 {
			max = in.Version
		}
	}
	if max.Compare(*ref) > 0 {
		return OneCClass{Status: OneCAhead}
	}
	return OneCClass{Status: OneCOutdated}
}

// Источник эталона на обменке.
const (
	OneCSourceDir  = "dir"
	OneCSourceFile = "file"
)

// Коды причин неудачной проверки обменки.
const (
	OneCErrUnreachable  = "smb_unreachable"
	OneCErrAuthFailed   = "smb_auth_failed"
	OneCErrPathNotFound = "smb_path_not_found"
	OneCErrNoVersion    = "no_version_found"
)

// OneCReference — эталонная версия платформы (одна текущая запись). Version пуст — эталон ещё не определён.
type OneCReference struct {
	Version         string
	SourceRelPath   string
	SourceKind      string
	Size            int64
	MTime           *time.Time
	DetectedAt      *time.Time
	PreviousVersion string
	CheckedAt       *time.Time
	ErrorCode       string
	// Stale — последняя проверка не удалась, эталон — прежний.
	Stale bool
	// AuthFingerprint — усечённая подпись настроек учётной записи на момент отказа входа (см. onec.Fingerprint);
	// пусто — отказа не было. По ней автопроверки после перезапуска понимают, что настройки сменились.
	AuthFingerprint string
}

// ParsedVersion возвращает эталон как число; ok == false — эталона нет.
func (r OneCReference) ParsedVersion() (OneCVersion, bool) {
	if r.Version == "" {
		return OneCVersion{}, false
	}
	return ParseOneCVersion(r.Version)
}

// OneCCheckResult — итог одной проверки обменки: найденный источник либо код ошибки.
type OneCCheckResult struct {
	// ErrorCode пуст — проверка удалась и заполнены Version, SourceRelPath, SourceKind.
	ErrorCode     string
	Version       OneCVersion
	SourceRelPath string
	SourceKind    string
	Size          int64
	MTime         time.Time
}

// OneCSummary — число машин по статусам.
type OneCSummary struct {
	Total, Current, Outdated, Ahead, NoData, None int
}

// Add учитывает машину со статусом s.
func (o *OneCSummary) Add(s OneCStatus) {
	switch s {
	case OneCCurrent:
		o.Current++
	case OneCOutdated:
		o.Outdated++
	case OneCAhead:
		o.Ahead++
	case OneCNoData:
		o.NoData++
	case OneCNone:
		o.None++
		return
	}
	o.Total++
}
