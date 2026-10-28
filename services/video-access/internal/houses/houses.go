// Package houses — справочник домов (houses.yaml): адрес дома и группа IPEYE,
// в которой создаются пользователи-жильцы этого дома.
//
// В справочнике только адреса домов (город, улица, номер) — без квартир и людей.
package houses

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"ipeye-access/internal/docs"
)

// House — дом из справочника.
type House struct {
	ID     string `yaml:"id"`
	City   string `yaml:"city"`
	Street string `yaml:"street"`
	House  string `yaml:"house"`
	// Cameras — в доме есть видеонаблюдение (дом из реестра УК). Без камер
	// доступ IPEYE не выдаётся; новые дома из houses-scan — false.
	Cameras bool `yaml:"cameras"`
	// CamerasVerified — признак cameras сверен (реестр УК, данные IPEYE). Пока
	// не сверен, заявки дома уходят сотруднику; новые дома из houses-scan — false.
	CamerasVerified bool `yaml:"cameras_verified"`
	// IPEYEGroup — группа устройств IPEYE дома (как её называть сотруднику, в
	// деле на создание псевдопользователя); пусто — ещё не заполнена. Несколько
	// групп — через «; ».
	IPEYEGroup string `yaml:"ipeye_group"`
	// IPEYEGroupIDs — id этих групп (как в поле group у камер API IPEYE): камеры
	// дома = камеры этих групп; с ними сверяются права псевдопользователя. API
	// отдаёт список групп без id — их подсказывает houses-check.
	IPEYEGroupIDs []int64 `yaml:"ipeye_group_ids,omitempty"`
	// RequiredGroupIDs — обязательные группы (из ipeye_group_ids): права сверяются
	// только по ним; пусто — обязательны все ipeye_group_ids.
	RequiredGroupIDs []int64 `yaml:"required_group_ids,omitempty"`
	// ManualExtra — сверх обязательных групп сотрудник сам добавляет камеры
	// подъезда и этажа жильца (из остальных ipeye_group_ids): лишними они не считаются.
	ManualExtra bool `yaml:"manual_extra,omitempty"`
	// LoginPrefix — префикс логина IPEYE жильцов дома: логин = префикс + "_kv" +
	// номер квартиры («test10» → «test10_kv9012»). Один аккаунт на квартиру.
	LoginPrefix string `yaml:"login_prefix,omitempty"`
	// LoginPatterns — шаблоны логина жильца с {flat} (номер квартиры), если в ЛК
	// встречается несколько форматов: существующий пользователь ищется по всем
	// (без учёта регистра), новый создаётся по первому. Пусто — один шаблон
	// login_prefix + "_kv{flat}".
	LoginPatterns []string `yaml:"login_patterns,omitempty,flow"`
	// Aliases — другие написания адреса того же дома (необязательно): улица или
	// микрорайон с типом и номер дома, например «мкр. 16А, д. 5» для дома,
	// записанного по улице. Город можно не указывать — берётся из city.
	Aliases []string `yaml:"aliases,omitempty"`
	// Deals — в скольких сделках встретился адрес (заполняет houses-scan).
	Deals int `yaml:"deals,omitempty"`
}

// Address — адрес дома в нормализованном виде (варианты-заглушки списков
// формы, например город «новый», отбрасываются).
func (h House) Address() docs.Address {
	return docs.FormAddress(docs.FormParts{City: h.City, Streets: []string{h.Street}, House: h.House}, nil, 0)
}

// GroupNames — названия групп IPEYE дома (ipeye_group, через «;»).
func (h House) GroupNames() []string {
	var out []string
	for _, s := range strings.Split(h.IPEYEGroup, ";") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// RequiredGroups — обязательные группы дома: required_group_ids, иначе все ipeye_group_ids.
func (h House) RequiredGroups() []int64 {
	if len(h.RequiredGroupIDs) > 0 {
		return h.RequiredGroupIDs
	}
	return h.IPEYEGroupIDs
}

// FlatPlaceholder — место номера квартиры в шаблоне логина.
const FlatPlaceholder = "{flat}"

// LoginTemplates — шаблоны логина жильца: login_patterns, иначе login_prefix +
// "_kv{flat}"; пусто — логин составить не из чего.
func (h House) LoginTemplates() []string {
	if len(h.LoginPatterns) > 0 {
		return h.LoginPatterns
	}
	if p := strings.TrimSpace(h.LoginPrefix); p != "" {
		return []string{p + "_kv" + FlatPlaceholder}
	}
	return nil
}

// Logins — логины жильца квартиры flat по всем шаблонам (первый — для нового
// пользователя). Квартира приводится к виду для логина (docs.FlatToken).
func (h House) Logins(flat string) []string {
	f := docs.FlatToken(flat)
	if f == "" {
		return nil
	}
	var out []string
	for _, t := range h.LoginTemplates() {
		out = append(out, strings.Replace(t, FlatPlaceholder, f, 1))
	}
	return out
}

// Key — ключ дома (см. docs.HouseKey).
func (h House) Key() string { return docs.HouseKey(h.Address()) }

// AliasAddresses — адреса синонимов (без квартиры; без города — город дома).
func (h House) AliasAddresses() []docs.Address {
	city := h.Address().City
	var out []docs.Address
	for _, s := range h.Aliases {
		a := docs.ParseAddress(s)
		a.Flat = ""
		if a.City == "" {
			a.City = city
		}
		out = append(out, a)
	}
	return out
}

// Keys — ключ основного адреса и ключи синонимов.
func (h House) Keys() []string {
	keys := []string{h.Key()}
	for _, a := range h.AliasAddresses() {
		keys = append(keys, docs.HouseKey(a))
	}
	return keys
}

type file struct {
	Houses []House `yaml:"houses"`
	// Ignored — адреса из сделок, которые не дома (ошибки в форме: чужой город
	// или улица); houses-scan их не добавляет. Вид — как у синонимов, с городом.
	Ignored []string `yaml:"ignored,omitempty"`
}

// Directory — загруженный справочник.
type Directory struct {
	Houses  []House
	Ignored []string
	addrs   []houseAddr
}

// IsIgnored — адрес из списка ignored (сравнение по ключу дома).
func (d *Directory) IsIgnored(a docs.Address) bool {
	if d == nil {
		return false
	}
	key := docs.HouseKey(a)
	for _, s := range d.Ignored {
		ia := docs.ParseAddress(s)
		ia.Flat = ""
		if docs.HouseKey(ia) == key {
			return true
		}
	}
	return false
}

// houseAddr — адрес (основной или синоним) и индекс дома.
type houseAddr struct {
	addr  docs.Address
	house int
}

// New строит справочник из списка домов.
func New(hs []House) *Directory {
	d := &Directory{Houses: hs}
	for i, h := range hs {
		d.addrs = append(d.addrs, houseAddr{h.Address(), i})
		for _, a := range h.AliasAddresses() {
			d.addrs = append(d.addrs, houseAddr{a, i})
		}
	}
	return d
}

// Load читает справочник. Отсутствие файла — ошибка (справочник обязателен).
func Load(path string) (*Directory, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f file
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("разбор %s: %w", path, err)
	}
	ids := map[string]bool{}
	for i, h := range f.Houses {
		if strings.TrimSpace(h.ID) == "" {
			return nil, fmt.Errorf("%s: у дома №%d нет id", path, i+1)
		}
		if ids[h.ID] {
			return nil, fmt.Errorf("%s: id %q повторяется", path, h.ID)
		}
		ids[h.ID] = true
		all := map[int64]bool{}
		for _, id := range h.IPEYEGroupIDs {
			all[id] = true
		}
		for _, id := range h.RequiredGroupIDs {
			if !all[id] {
				return nil, fmt.Errorf("%s: у дома %s required_group_ids содержит %d, которого нет в ipeye_group_ids", path, h.ID, id)
			}
		}
		for _, p := range h.LoginPatterns {
			if strings.Count(p, FlatPlaceholder) != 1 {
				return nil, fmt.Errorf("%s: у дома %s шаблон логина %q — нужен ровно один %s", path, h.ID, p, FlatPlaceholder)
			}
		}
		if h.ManualExtra && len(h.RequiredGroupIDs) == 0 {
			return nil, fmt.Errorf("%s: у дома %s manual_extra без required_group_ids", path, h.ID)
		}
		// Значение синонима не выводим: это адрес.
		for j, a := range h.AliasAddresses() {
			if a.Street == "" || a.House == "" {
				return nil, fmt.Errorf("%s: у дома %s синоним №%d без улицы (микрорайона) или номера дома — нужен вид «ул. Название, д. 5» или «мкр. 16А, д. 5»", path, h.ID, j+1)
			}
		}
	}
	for i, s := range f.Ignored {
		if a := docs.ParseAddress(s); a.Street == "" || a.House == "" {
			return nil, fmt.Errorf("%s: в ignored адрес №%d без улицы (микрорайона) или номера дома", path, i+1)
		}
	}
	d := New(f.Houses)
	d.Ignored = f.Ignored
	return d, nil
}

// Result — итог поиска дома.
type Result int

const (
	NotFound  Result = iota // такого дома в справочнике нет
	Found                   // найден ровно один дом
	Ambiguous               // подходит несколько домов
	// CorpusUnknown — в адресе указан корпус или строение без номера («д. 1к»):
	// в справочнике есть дома с этим номером, но какой из них — неизвестно.
	// Ближайший дом не берётся.
	CorpusUnknown
)

// Find ищет дом по адресу: сначала точное совпадение ключа, затем
// с допуском maxDist правок на слово в названиях (ошибки OCR в адресе ЕГРН).
func (d *Directory) Find(a docs.Address, maxDist int) (House, Result) {
	if d == nil || a.House == "" {
		return House{}, NotFound
	}
	// Улица без слова-типа, принятая за город («Ленина, д. 5» без «ул.»): как в
	// docs.CompareAddress, такое название ищется как улица.
	if a.Street == "" && a.City != "" {
		a.Street, a.StreetType, a.City = a.City, "", ""
	}
	if docs.HouseCorpusLost(a.House) {
		if d.sameBaseHouse(a, maxDist) {
			return House{}, CorpusUnknown
		}
		return House{}, NotFound
	}
	key := docs.HouseKey(a)
	// Наборы — индексы домов: несколько синонимов одного дома — не неоднозначность.
	exact, fuzzy := map[int]bool{}, map[int]bool{}
	for _, ha := range d.addrs {
		switch {
		case docs.HouseKey(ha.addr) == key:
			exact[ha.house] = true
		case docs.SameHouse(a, ha.addr, maxDist):
			fuzzy[ha.house] = true
		}
	}
	for _, set := range []map[int]bool{exact, fuzzy} {
		switch len(set) {
		case 0:
			continue
		case 1:
			for i := range set {
				return d.Houses[i], Found
			}
		}
		return House{}, Ambiguous
	}
	return House{}, NotFound
}

// sameBaseHouse — в справочнике есть дом на той же улице (в том же городе, если он
// указан) с тем же номером без учёта корпуса: «1», «1/1», «1/2» для адреса «1к».
func (d *Directory) sameBaseHouse(a docs.Address, maxDist int) bool {
	base := docs.HouseBase(a.House)
	for _, ha := range d.addrs {
		ref := ha.addr
		if ref.House == "" || docs.HouseBase(ref.House) != base {
			continue
		}
		probe := a
		probe.House = ref.House // номер дома уже сверен: SameHouse сравнит улицу и город
		if docs.SameHouse(probe, ref, maxDist) {
			return true
		}
	}
	return false
}

// ServesCity — населённый пункт входит в справочник: есть дом (или синоним) с
// таким городом. Города, не указанного в адресе дома, в справочнике нет.
func (d *Directory) ServesCity(city string, maxDist int) bool {
	if d == nil || strings.TrimSpace(city) == "" {
		return false
	}
	for _, ha := range d.addrs {
		if ha.addr.City != "" && docs.SameCity(city, ha.addr.City, maxDist) {
			return true
		}
	}
	return false
}

// ByID ищет дом по id.
func (d *Directory) ByID(id string) (House, bool) {
	if d == nil {
		return House{}, false
	}
	for _, h := range d.Houses {
		if h.ID == id {
			return h, true
		}
	}
	return House{}, false
}

// Merge добавляет к существующему справочнику найденные дома: у известных
// (по ключу) обновляется только счётчик сделок, группа IPEYE, id и синонимы
// сохраняются; новые получают следующий свободный id. Дома, которых нет среди
// найденных, остаются с deals: 0. Возвращает итог и число новых домов.
func Merge(existing, scanned []House) ([]House, int) {
	out := append([]House(nil), existing...)
	byKey := map[string]int{}
	next := 1
	for i, h := range out {
		out[i].Deals = 0
		// Синонимы тоже: адрес из сделки в другом написании — тот же дом.
		for _, k := range h.Keys() {
			byKey[k] = i
		}
		if n, err := strconv.Atoi(strings.TrimPrefix(h.ID, "h")); err == nil && n >= next {
			next = n + 1
		}
	}
	added := 0
	for _, h := range scanned {
		if i, ok := byKey[h.Key()]; ok {
			out[i].Deals += h.Deals
			continue
		}
		h.ID = fmt.Sprintf("h%04d", next)
		next++
		byKey[h.Key()] = len(out)
		out = append(out, h)
		added++
	}
	return out, added
}

const header = `# Справочник домов для ipeye-access: адрес дома → группа IPEYE.
# Заготовку создаёт и дополняет команда houses-scan (адреса — из полей сделок,
# без квартир и людей). cameras: true — дом из реестра УК с видеонаблюдением;
# у таких домов заполните ipeye_group (группа устройств в ЛК IPEYE; несколько — через «; »)
# и ipeye_group_ids (id этих групп — подсказывает houses-check).
# cameras_verified: false — cameras не сверен, заявки дома уходят сотруднику.
# id менять нельзя: по нему заявки в базе ссылаются на дом.
# deals — в скольких сделках встретился адрес (для расстановки приоритетов).
# ignored — адреса из сделок, которые не дома (ошибки формы): houses-scan их не добавляет.
`

// Save записывает справочник атомарно (через временный файл); ignored —
// список адресов-исключений (см. file.Ignored).
func Save(path string, hs []House, ignored []string) error {
	var buf bytes.Buffer
	buf.WriteString(header)
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(file{Houses: hs, Ignored: ignored}); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadOrEmpty читает справочник; нет файла — пустой справочник.
func LoadOrEmpty(path string) (*Directory, error) {
	d, err := Load(path)
	if errors.Is(err, os.ErrNotExist) {
		return New(nil), nil
	}
	return d, err
}
