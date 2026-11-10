package domain

import (
	"crypto/sha1" //nolint:gosec // не криптография: стабильный идентификатор записи каталога
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Базы 1С (шаг 10.17a): списки баз, прописанные на машинах, и каталог баз. Ответ машины — чужие данные: сервис
// заново проверяет и обрезает всё, что прислал скрипт, и сохраняет только перечисленные поля.

// Пределы.
const (
	// MaxOneCBases — предел записей снимка одной машины после схлопывания дублей.
	MaxOneCBases = 500
	// MaxOneCBaseCatalog — предел записей каталога баз.
	MaxOneCBaseCatalog = 50
	// MaxOneCBasesOutput — предел вывода скрипта сбора, байт.
	MaxOneCBasesOutput = 4 << 20
	// MaxOneCBaseKey — предел ключа группы найденных баз, символов.
	MaxOneCBaseKey = 600
	maxBaseField   = 200
	maxBaseName    = 100
	maxBaseFolder  = 100
	maxBaseRef     = 100
	maxBaseOrder   = 100000
)

// ErrBadOneCBases — ответ onec_bases_collect не разобран.
var ErrBadOneCBases = errors.New("ответ onec_bases_collect не разобран")

// Тип базы.
const (
	BaseKindServer = "server"
	BaseKindFile   = "file"
	BaseKindWeb    = "web"
	BaseKindOther  = "other"
)

// Источник записи.
const (
	BaseSourceCommon = "common"
	BaseSourceUser   = "user"
)

// ValidBaseKind — известный тип базы.
func ValidBaseKind(k string) bool {
	switch k {
	case BaseKindServer, BaseKindFile, BaseKindWeb, BaseKindOther:
		return true
	}
	return false
}

// OneCBase — база 1С, найденная на машине. Профили пользователей Windows в запись не входят: только их число.
type OneCBase struct {
	Source      string
	Name        string
	Kind        string
	Srvr        string
	Ref         string
	FilePath    string
	WSURL       string
	Folder      string
	GUID        string
	OrderInList int
	App         string
	VersionHint string
	// Profiles — в скольких профилях записей этого источника нашлась база (для common — 1).
	Profiles int
}

// Key — ключ группы: тип, сервер и имя базы без учёта регистра; для файловых — путь, для веб — адрес, для прочих — название.
func (b OneCBase) Key() string { return BaseKey(b.Kind, b.Srvr, b.Ref, b.FilePath, b.WSURL, b.Name) }

// BaseKey строит ключ группы базы (см. OneCBase.Key). Для клиент-серверных — «server|<srvr>|<ref>» в нижнем регистре.
func BaseKey(kind, srvr, ref, file, ws, name string) string {
	switch kind {
	case BaseKindServer:
		return "server|" + strings.ToLower(srvr) + "|" + strings.ToLower(ref)
	case BaseKindFile:
		return "file|" + strings.ToLower(strings.TrimRight(file, `\/`)) + "|"
	case BaseKindWeb:
		return "web|" + strings.ToLower(ws) + "|"
	}
	return "other|" + strings.ToLower(name) + "|"
}

// ServerBaseKey — ключ клиент-серверной базы (тот же, что у каталога).
func ServerBaseKey(srvr, ref string) string { return BaseKey(BaseKindServer, srvr, ref, "", "", "") }

// OneCBasesCollected — разобранный и очищенный ответ сбора.
type OneCBasesCollected struct {
	Bases                  []OneCBase
	UserProfilesWithList   int
	CommonListsFound       int
	UnsupportedCommonPaths int
	DroppedSensitiveKeys   int
	// Truncated — баз после схлопывания больше MaxOneCBases, лишние отброшены.
	Truncated bool
}

// OneCBasesState — состояние сохранённого снимка баз машины.
type OneCBasesState struct {
	MachineID              string
	CollectedAt            *time.Time
	AttemptedAt            *time.Time
	Count                  int
	Truncated              bool
	UserProfilesWithList   int
	CommonListsFound       int
	UnsupportedCommonPaths int
	DroppedSensitiveKeys   int
	ErrorCode              string
}

// rawOneCBases — форма вывода onec_bases_collect. Неизвестные поля отбрасываются при разборе.
type rawOneCBases struct {
	Bases []struct {
		Source  string `json:"source"`
		Name    string `json:"name"`
		Srvr    string `json:"srvr"`
		Ref     string `json:"ref"`
		File    string `json:"file"`
		WS      string `json:"ws"`
		Folder  string `json:"folder"`
		GUID    string `json:"guid"`
		Order   int64  `json:"order_in_list"`
		App     string `json:"app"`
		Version string `json:"version"`
	} `json:"bases"`
	UserProfilesWithList   int `json:"user_profiles_with_list"`
	CommonListsFound       int `json:"common_lists_found"`
	UnsupportedCommonPaths int `json:"unsupported_common_paths"`
	DroppedSensitiveKeys   int `json:"dropped_sensitive_keys"`
}

var guidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ParseOneCBases разбирает вывод onec_bases_collect: JSON в одной строке (возможны BOM и посторонние строки до него —
// берётся последняя непустая). Тип базы определяется здесь по заполненным полям, а не берётся от машины; записи с
// неизвестным источником и пустые записи пропускаются; текст чистится от управляющих символов и режется; идентификатор
// базы, не похожий на GUID, отбрасывается. Дубли схлопываются по (ключ, источник) со счётчиком профилей.
func ParseOneCBases(out []byte) (OneCBasesCollected, error) {
	line := lastLine(out)
	if len(line) == 0 {
		return OneCBasesCollected{}, fmt.Errorf("%w: пустой вывод", ErrBadOneCBases)
	}
	var raw rawOneCBases
	if err := json.Unmarshal(line, &raw); err != nil {
		// Текст ошибки разбора может содержать кусок вывода машины — наружу не отдаём.
		return OneCBasesCollected{}, fmt.Errorf("%w: не JSON", ErrBadOneCBases)
	}
	if raw.Bases == nil {
		return OneCBasesCollected{}, fmt.Errorf("%w: нет списка", ErrBadOneCBases)
	}
	type groupKey struct{ key, source string }
	groups := map[groupKey]*OneCBase{}
	var order []groupKey
	for _, r := range raw.Bases {
		if r.Source != BaseSourceCommon && r.Source != BaseSourceUser {
			continue
		}
		b := OneCBase{
			Source: r.Source, Name: cleanText(r.Name), Srvr: cleanText(r.Srvr), Ref: cleanText(r.Ref),
			FilePath: cleanText(r.File), WSURL: cleanText(r.WS), Folder: cleanText(r.Folder),
			App: cleanTextMax(r.App, 40), VersionHint: cleanTextMax(r.Version, 40), Profiles: 1,
		}
		if g := strings.ToLower(strings.TrimSpace(r.GUID)); guidRE.MatchString(g) {
			b.GUID = g
		}
		if r.Order > -maxBaseOrder*10000 && r.Order < maxBaseOrder*10000 {
			b.OrderInList = int(r.Order)
		}
		switch {
		case b.Srvr != "" && b.Ref != "":
			b.Kind = BaseKindServer
		case b.FilePath != "":
			b.Kind = BaseKindFile
		case b.WSURL != "":
			b.Kind = BaseKindWeb
		default:
			b.Kind = BaseKindOther
		}
		if b.Kind == BaseKindOther && b.Name == "" {
			continue
		}
		gk := groupKey{b.Key(), b.Source}
		if g, ok := groups[gk]; ok {
			g.Profiles++
			if g.Name == "" || (b.Name != "" && b.Name < g.Name) {
				g.Name = b.Name
			}
			g.GUID = firstNonEmpty(g.GUID, b.GUID)
			g.Folder = firstNonEmpty(g.Folder, b.Folder)
			g.App = firstNonEmpty(g.App, b.App)
			g.VersionHint = firstNonEmpty(g.VersionHint, b.VersionHint)
			continue
		}
		bb := b
		groups[gk] = &bb
		order = append(order, gk)
	}
	res := OneCBasesCollected{
		UserProfilesWithList: nonNeg(raw.UserProfilesWithList), CommonListsFound: nonNeg(raw.CommonListsFound),
		UnsupportedCommonPaths: nonNeg(raw.UnsupportedCommonPaths), DroppedSensitiveKeys: nonNeg(raw.DroppedSensitiveKeys),
		Bases: make([]OneCBase, 0, len(order)),
	}
	for _, gk := range order {
		res.Bases = append(res.Bases, *groups[gk])
	}
	sort.SliceStable(res.Bases, func(i, j int) bool {
		a, b := res.Bases[i], res.Bases[j]
		if ka, kb := a.Key(), b.Key(); ka != kb {
			return ka < kb
		}
		return a.Source < b.Source
	})
	if len(res.Bases) > MaxOneCBases {
		res.Bases, res.Truncated = res.Bases[:MaxOneCBases], true
	}
	return res, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func nonNeg(n int) int {
	if n < 0 {
		return 0
	}
	return n
}

func cleanTextMax(s string, max int) string {
	s = cleanText(s)
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}

// FoundRow — база машины для сводки «найденные базы».
type FoundRow struct {
	MachineID string
	Base      OneCBase
}

// FoundName — вариант названия базы и число машин, где она так названа.
type FoundName struct {
	Name     string
	Machines int
}

// FoundBase — найденная база: группа записей по ключу.
type FoundBase struct {
	Key      string
	Kind     string
	Srvr     string
	Ref      string
	FilePath string
	WSURL    string
	Names    []FoundName
	Machines int
	Sources  []string
	GUIDs    []string
	// ServerOrder — порядок в списке (самый частый, иначе наименьший); нужен для «В каталог».
	ServerOrder int
}

// ClientServer — клиент-серверная база.
func (f FoundBase) ClientServer() bool { return f.Kind == BaseKindServer }

// GroupFoundBases сводит записи по ключу. Порядок: по числу машин (больше — раньше), затем по ключу. Названия внутри
// группы — по числу машин (больше — раньше), затем по алфавиту. Фильтр kind пуст — любой; query (в нижнем регистре,
// пусто — без фильтра) ищется в названиях, сервере, имени базы, пути и адресе.
func GroupFoundBases(rows []FoundRow, kind, query string) []FoundBase {
	type acc struct {
		fb       FoundBase
		machines map[string]struct{}
		names    map[string]map[string]struct{}
		sources  map[string]struct{}
		guids    map[string]struct{}
		orders   map[int]int
	}
	byKey := map[string]*acc{}
	for _, r := range rows {
		b := r.Base
		k := b.Key()
		a, ok := byKey[k]
		if !ok {
			a = &acc{fb: FoundBase{Key: k, Kind: b.Kind, Srvr: b.Srvr, Ref: b.Ref, FilePath: b.FilePath, WSURL: b.WSURL},
				machines: map[string]struct{}{}, names: map[string]map[string]struct{}{}, sources: map[string]struct{}{},
				guids: map[string]struct{}{}, orders: map[int]int{}}
			byKey[k] = a
		}
		a.machines[r.MachineID] = struct{}{}
		if b.Name != "" {
			if a.names[b.Name] == nil {
				a.names[b.Name] = map[string]struct{}{}
			}
			a.names[b.Name][r.MachineID] = struct{}{}
		}
		a.sources[b.Source] = struct{}{}
		if b.GUID != "" {
			a.guids[b.GUID] = struct{}{}
		}
		a.orders[b.OrderInList]++
	}
	out := make([]FoundBase, 0, len(byKey))
	for _, a := range byKey {
		fb := a.fb
		if kind != "" && fb.Kind != kind {
			continue
		}
		fb.Machines = len(a.machines)
		for n, ms := range a.names {
			fb.Names = append(fb.Names, FoundName{Name: n, Machines: len(ms)})
		}
		sort.Slice(fb.Names, func(i, j int) bool {
			if fb.Names[i].Machines != fb.Names[j].Machines {
				return fb.Names[i].Machines > fb.Names[j].Machines
			}
			return fb.Names[i].Name < fb.Names[j].Name
		})
		for s := range a.sources {
			fb.Sources = append(fb.Sources, s)
		}
		sort.Strings(fb.Sources)
		for g := range a.guids {
			fb.GUIDs = append(fb.GUIDs, g)
		}
		sort.Strings(fb.GUIDs)
		best, bestN := 0, -1
		for o, n := range a.orders {
			if n > bestN || (n == bestN && o < best) {
				best, bestN = o, n
			}
		}
		fb.ServerOrder = best
		if query != "" && !foundMatches(fb, query) {
			continue
		}
		out = append(out, fb)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Machines != out[j].Machines {
			return out[i].Machines > out[j].Machines
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func foundMatches(fb FoundBase, q string) bool {
	for _, s := range []string{fb.Srvr, fb.Ref, fb.FilePath, fb.WSURL} {
		if strings.Contains(strings.ToLower(s), q) {
			return true
		}
	}
	for _, n := range fb.Names {
		if strings.Contains(strings.ToLower(n.Name), q) {
			return true
		}
	}
	return false
}

// OneCBaseQuery приводит поисковую подстроку к виду для сравнения (как SoftwareQuery).
func OneCBaseQuery(q *string) (string, error) { return SoftwareQuery(q) }

// FoundMachine — машина, на которой найдена база.
type FoundMachine struct {
	ID      string
	Name    string
	IP      string
	Group   *string
	Sources []string
}

// BaseKeyOK проверяет ключ группы из запроса: не пустой, не длиннее MaxOneCBaseKey, начинается с известного типа.
func BaseKeyOK(key string) error {
	if key == "" || utf8.RuneCountInString(key) > MaxOneCBaseKey || !utf8.ValidString(key) {
		return &FieldError{Field: "key", Reason: "ожидается ключ группы из списка найденных баз"}
	}
	kind, _, ok := strings.Cut(key, "|")
	if !ok || !ValidBaseKind(kind) {
		return &FieldError{Field: "key", Reason: "ожидается ключ группы из списка найденных баз"}
	}
	for _, r := range key {
		if unicode.IsControl(r) {
			return &FieldError{Field: "key", Reason: "ожидается ключ группы из списка найденных баз"}
		}
	}
	return nil
}

// OneCBaseSpec — проверенные поля записи каталога.
type OneCBaseSpec struct {
	Name        string
	Srvr        string
	Ref         string
	Folder      string
	OrderInList int
	Enabled     bool
}

// OneCBasePatch — изменение записи каталога: nil — поле не меняется.
type OneCBasePatch struct {
	Name        *string
	Srvr        *string
	Ref         *string
	Folder      *string
	OrderInList *int
	Enabled     *bool
}

// Fields возвращает имена изменяемых полей (для аудита — без значений).
func (p OneCBasePatch) Fields() []string {
	var f []string
	add := func(ok bool, n string) {
		if ok {
			f = append(f, n)
		}
	}
	add(p.Name != nil, "name")
	add(p.Srvr != nil, "srvr")
	add(p.Ref != nil, "ref")
	add(p.Folder != nil, "folder")
	add(p.OrderInList != nil, "order_in_list")
	add(p.Enabled != nil, "enabled")
	return f
}

var srvrRE = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]{1,5})?(,[A-Za-z0-9.-]+(:[0-9]{1,5})?)*$`)

// ValidBaseSrvr — сервер: host[:port] или список через запятую (латиница, цифры, точка, дефис, двоеточие).
func ValidBaseSrvr(v string) error {
	if v == "" || len(v) > maxBaseField || !srvrRE.MatchString(v) {
		return &FieldError{Field: "srvr", Reason: "ожидается host[:порт] или список через запятую (латиница, цифры, точка, дефис)"}
	}
	return nil
}

// ValidBaseRef — имя базы на сервере: буквы (латиница, кириллица), цифры, подчёркивание, дефис, точка, пробел.
func ValidBaseRef(v string) error {
	bad := &FieldError{Field: "ref", Reason: "ожидаются буквы, цифры, подчёркивание, дефис, точка и пробел, до 100 символов"}
	if v == "" || utf8.RuneCountInString(v) > maxBaseRef || v != strings.TrimSpace(v) {
		return bad
	}
	for _, r := range v {
		switch {
		case r >= '0' && r <= '9', r == '_', r == '-', r == '.', r == ' ':
		case unicode.Is(unicode.Latin, r) && r < 0x250, unicode.Is(unicode.Cyrillic, r):
			if !unicode.IsLetter(r) {
				return bad
			}
		default:
			return bad
		}
	}
	return nil
}

// textBad — символы, недопустимые в названии и папке: управляющие, кавычки, точка с запятой, квадратные скобки.
func textBad(r rune) bool {
	return unicode.IsControl(r) || r == '"' || r == ';' || r == '[' || r == ']' || r == ' ' || r == ' '
}

// ValidBaseName — название: 1–100 символов без управляющих, кавычек, точки с запятой и квадратных скобок.
func ValidBaseName(v string) error {
	bad := &FieldError{Field: "name", Reason: "ожидается 1–100 символов без управляющих, кавычек, «;» и квадратных скобок"}
	if v == "" || utf8.RuneCountInString(v) > maxBaseName || v != strings.TrimSpace(v) || !utf8.ValidString(v) {
		return bad
	}
	if strings.IndexFunc(v, textBad) >= 0 {
		return bad
	}
	return nil
}

// ValidBaseFolder — папка в списке баз: до 100 символов, те же ограничения, что у названия; пусто допустимо.
func ValidBaseFolder(v string) error {
	if v == "" {
		return nil
	}
	if utf8.RuneCountInString(v) > maxBaseFolder || v != strings.TrimSpace(v) || !utf8.ValidString(v) || strings.IndexFunc(v, textBad) >= 0 {
		return &FieldError{Field: "folder", Reason: "до 100 символов без управляющих, кавычек, «;» и квадратных скобок"}
	}
	return nil
}

// ValidBaseOrder — порядок в списке: 0–100000.
func ValidBaseOrder(n int) error {
	if n < 0 || n > maxBaseOrder {
		return &FieldError{Field: "order_in_list", Reason: "ожидается число от 0 до 100000"}
	}
	return nil
}

// NewOneCBaseSpec проверяет поля новой записи каталога.
func NewOneCBaseSpec(name, srvr, ref, folder string, order int, enabled bool) (OneCBaseSpec, error) {
	for _, err := range []error{ValidBaseName(name), ValidBaseSrvr(srvr), ValidBaseRef(ref), ValidBaseFolder(folder), ValidBaseOrder(order)} {
		if err != nil {
			return OneCBaseSpec{}, err
		}
	}
	return OneCBaseSpec{Name: name, Srvr: srvr, Ref: ref, Folder: folder, OrderInList: order, Enabled: enabled}, nil
}

// CheckOneCBasePatch проверяет присланные поля изменения; пустое изменение — ошибка.
func CheckOneCBasePatch(p OneCBasePatch) error {
	if len(p.Fields()) == 0 {
		return &FieldError{Field: "body", Reason: "нет полей для изменения"}
	}
	if p.Name != nil {
		if err := ValidBaseName(*p.Name); err != nil {
			return err
		}
	}
	if p.Srvr != nil {
		if err := ValidBaseSrvr(*p.Srvr); err != nil {
			return err
		}
	}
	if p.Ref != nil {
		if err := ValidBaseRef(*p.Ref); err != nil {
			return err
		}
	}
	if p.Folder != nil {
		if err := ValidBaseFolder(*p.Folder); err != nil {
			return err
		}
	}
	if p.OrderInList != nil {
		if err := ValidBaseOrder(*p.OrderInList); err != nil {
			return err
		}
	}
	return nil
}

// StableBaseGUID возвращает стабильный идентификатор базы по серверу и имени на сервере (без учёта регистра).
func StableBaseGUID(srvr, ref string) string {
	h := sha1.Sum([]byte("1c-base\x00" + strings.ToLower(srvr) + "\x00" + strings.ToLower(ref))) //nolint:gosec
	h[6] = h[6]&0x0f | 0x50
	h[8] = h[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

// OneCBaseCatalogItem — запись каталога баз.
type OneCBaseCatalogItem struct {
	ID          string
	Name        string
	Srvr        string
	Ref         string
	Folder      string
	OrderInList int
	GUID        string
	Enabled     bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
	CreatedBy   string
}

// Key — ключ клиент-серверной базы записи.
func (c OneCBaseCatalogItem) Key() string { return ServerBaseKey(c.Srvr, c.Ref) }
