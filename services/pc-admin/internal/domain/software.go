package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Пределы инвентаризации ПО: ответ машины — чужие данные, им нельзя доверять.
const (
	// MaxSoftwareItems — предел записей на машину; остальное отбрасывается (Truncated).
	MaxSoftwareItems = 5000
	// MaxSoftwareText — предел названия, версии и издателя в рунах.
	MaxSoftwareText = maxStatusText
	// MaxSoftwareQuery — предел поисковой подстроки в рунах.
	MaxSoftwareQuery = 200
	// MaxSoftwareMachines — предел ответа «на каких машинах стоит программа».
	MaxSoftwareMachines = 2000
)

// ErrBadSoftware — ответ software_inventory не разобран или не прошёл проверку.
var ErrBadSoftware = errors.New("ответ software_inventory не разобран")

// SoftwareItem — установленная программа. Путь установки, команда удаления, ключ
// реестра и пользователи не собираются. Ключ записи — название, версия, разрядность.
type SoftwareItem struct {
	Name      string
	Version   string
	Publisher string
	// InstallDate — дата установки «ГГГГ-ММ-ДД»; nil — не указана или некорректна.
	InstallDate *string
	// Arch — разрядность по ветке реестра: 32 или 64.
	Arch int
}

// SoftwareInventory — разобранный список программ одной машины.
type SoftwareInventory struct {
	// Items упорядочены по названию без учёта регистра, версии и разрядности; дубли убраны.
	Items []SoftwareItem
	// Truncated — машина вернула больше MaxSoftwareItems записей, лишние отброшены.
	Truncated bool
}

// SoftwareState — состояние сохранённого списка ПО машины.
type SoftwareState struct {
	MachineID string
	// CollectedAt — когда собран сохранённый список; nil — удачных опросов не было.
	CollectedAt *time.Time
	// AttemptedAt — когда список опрашивали в последний раз (удачно или нет, вручную или автоопросом); nil — не опрашивали.
	AttemptedAt *time.Time
	Count       int
	Truncated   bool
	// ErrorCode — причина неудачи последнего опроса; пусто — удался или опросов не было.
	ErrorCode string
}

// SoftwareErrNotConfigured — код причины для машины без способа входа (опрос пропущен).
const SoftwareErrNotConfigured = "ssh_not_configured"

// rawSoftware — форма вывода software_inventory.
type rawSoftware struct {
	Items []struct {
		Name        string `json:"name"`
		Version     string `json:"version"`
		Publisher   string `json:"publisher"`
		InstallDate string `json:"install_date"`
		Arch        int    `json:"arch"`
	} `json:"items"`
}

// ParseSoftwareInventory разбирает вывод software_inventory: JSON в одной строке
// (возможны BOM и предшествующие строки — берётся последняя непустая). Неизвестные
// поля отбрасываются. Записи без названия, с неверной разрядностью и дубли
// (название, версия, разрядность) пропускаются; текст чистится от управляющих
// символов и режется до MaxSoftwareText; дата, не похожая на «ГГГГ-ММ-ДД», отбрасывается.
// Больше MaxSoftwareItems записей — лишние отбрасываются, Truncated = true.
func ParseSoftwareInventory(out []byte) (SoftwareInventory, error) {
	line := lastLine(out)
	if len(line) == 0 {
		return SoftwareInventory{}, fmt.Errorf("%w: пустой вывод", ErrBadSoftware)
	}
	var raw rawSoftware
	if err := json.Unmarshal(line, &raw); err != nil {
		// Текст ошибки разбора может содержать кусок вывода машины — наружу не отдаём.
		return SoftwareInventory{}, fmt.Errorf("%w: не JSON", ErrBadSoftware)
	}
	if raw.Items == nil {
		return SoftwareInventory{}, fmt.Errorf("%w: нет списка", ErrBadSoftware)
	}
	type key struct {
		name, version string
		arch          int
	}
	seen := make(map[key]struct{}, len(raw.Items))
	items := make([]SoftwareItem, 0, len(raw.Items))
	for _, r := range raw.Items {
		it := SoftwareItem{Name: cleanText(r.Name), Version: cleanText(r.Version),
			Publisher: cleanText(r.Publisher), Arch: r.Arch, InstallDate: cleanInstallDate(r.InstallDate)}
		if it.Name == "" || (it.Arch != 32 && it.Arch != 64) {
			continue
		}
		k := key{it.Name, it.Version, it.Arch}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		items = append(items, it)
	}
	SortSoftware(items)
	inv := SoftwareInventory{Items: items}
	if len(items) > MaxSoftwareItems {
		inv.Items, inv.Truncated = items[:MaxSoftwareItems], true
	}
	return inv, nil
}

// SortSoftware упорядочивает записи: название без учёта регистра, затем точное, версия, разрядность.
func SortSoftware(items []SoftwareItem) {
	sort.Slice(items, func(i, j int) bool { return lessSoftware(items[i], items[j]) })
}

// lessSoftware — порядок записей: название без учёта регистра, затем точное, версия, разрядность.
func lessSoftware(a, b SoftwareItem) bool {
	if la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name); la != lb {
		return la < lb
	}
	if a.Name != b.Name {
		return a.Name < b.Name
	}
	if a.Version != b.Version {
		return a.Version < b.Version
	}
	return a.Arch < b.Arch
}

// cleanInstallDate возвращает дату «ГГГГ-ММ-ДД», если строка — настоящая дата, иначе nil.
func cleanInstallDate(s string) *string {
	s = strings.TrimSpace(s)
	if len(s) != len("2006-01-02") {
		return nil
	}
	if _, err := time.Parse("2006-01-02", s); err != nil {
		return nil
	}
	return &s
}

// SoftwareQuery приводит поисковую подстроку к виду для сравнения: без пробелов по краям,
// в нижнем регистре. nil и пустая строка — без фильтра. Сравнение идёт в коде, а не в SQL
// LIKE: символы «%» и «_» ищутся как обычные, регистр сворачивается и для кириллицы.
func SoftwareQuery(q *string) (string, error) {
	if q == nil {
		return "", nil
	}
	s := strings.TrimSpace(*q)
	if s == "" {
		return "", &FieldError{Field: "q", Reason: "ожидается непустая строка"}
	}
	if utf8.RuneCountInString(s) > MaxSoftwareQuery {
		return "", &FieldError{Field: "q", Reason: "не больше 200 символов"}
	}
	return strings.ToLower(s), nil
}

// MatchSoftware — название содержит подстроку query (query уже в нижнем регистре; пусто — подходит всё).
func MatchSoftware(name, query string) bool {
	return query == "" || strings.Contains(strings.ToLower(name), query)
}

// SoftwareVersionRow — сколько машин имеют программу этой версии (строка выборки по всем машинам).
type SoftwareVersionRow struct {
	Name     string
	Version  string
	Machines int
}

// SoftwareVersionCount — версия программы и число машин с ней.
type SoftwareVersionCount struct {
	Version  string
	Machines int
}

// SoftwareGroup — программа по всем машинам: число машин (любая версия) и версии.
type SoftwareGroup struct {
	Name     string
	Machines int
	Versions []SoftwareVersionCount
}

// GroupSoftware группирует строки выборки по названию, отбирая подходящие под query (см.
// SoftwareQuery). machinesByName — число различных машин по каждому названию. Порядок —
// по названию без учёта регистра; версии — по строке.
func GroupSoftware(rows []SoftwareVersionRow, machinesByName map[string]int, query string) []SoftwareGroup {
	byName := make(map[string]*SoftwareGroup)
	var order []string
	for _, r := range rows {
		if !MatchSoftware(r.Name, query) {
			continue
		}
		g, ok := byName[r.Name]
		if !ok {
			g = &SoftwareGroup{Name: r.Name, Machines: machinesByName[r.Name]}
			byName[r.Name] = g
			order = append(order, r.Name)
		}
		g.Versions = append(g.Versions, SoftwareVersionCount{Version: r.Version, Machines: r.Machines})
	}
	out := make([]SoftwareGroup, 0, len(order))
	for _, n := range order {
		g := byName[n]
		sort.Slice(g.Versions, func(i, j int) bool { return g.Versions[i].Version < g.Versions[j].Version })
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name); li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// SoftwareMachine — машина, на которой стоит программа определённой версии.
// Ответственный за машину сюда не входит.
type SoftwareMachine struct {
	ID      string
	Name    string
	IP      string
	Group   *string
	Version string
}

// SoftwareName проверяет название программы из параметра запроса: непустое, до MaxSoftwareText символов.
func SoftwareName(name string) error {
	if strings.TrimSpace(name) == "" {
		return &FieldError{Field: "name", Reason: "ожидается непустая строка"}
	}
	if utf8.RuneCountInString(name) > MaxSoftwareText {
		return &FieldError{Field: "name", Reason: "не больше 200 символов"}
	}
	return nil
}

// OffsetCursor разбирает курсор списков ПО: смещение от начала выборки (nil и пустая
// строка — первая страница).
func OffsetCursor(cursor *string) (int, error) {
	if cursor == nil || *cursor == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(*cursor)
	if err != nil || n < 1 {
		return 0, &FieldError{Field: "cursor", Reason: "курсор не распознан"}
	}
	return n, nil
}
