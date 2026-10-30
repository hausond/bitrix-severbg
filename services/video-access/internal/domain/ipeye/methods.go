package ipeye

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
	"unicode"
)

// PseudoUser — псевдопользователь ЛК. API отдаёт ещё ФИО, email и комментарий,
// но сервису они не нужны (ПДн) и не читаются.
type PseudoUser struct {
	ID int64
	// Login может содержать ФИО или email жильца: выводить только через MaskLogin.
	Login string
}

// Rights — права псевдопользователя на камеру.
type Rights struct {
	OnlinePlay       bool `json:"online_play"`        // просмотр эфира
	ArchMap          bool `json:"arch_map"`           // просмотр архива
	ArchiveAlarms    bool `json:"archive_alarms"`     // тревоги
	ArchAttentions   bool `json:"arch_attentions"`    // закладки
	LiveWatchOutside bool `json:"live_watch_outside"` // просмотр вне сети
	LivePTZ          bool `json:"live_ptz"`
	LiveRadio        bool `json:"live_radio"`
	LivePush         bool `json:"live_push"`
	ArchDel          bool `json:"arch_del"` // удаление из архива
	DevEdit          bool `json:"dev_edit"` // редактирование камеры
	DevDel           bool `json:"dev_del"`  // удаление камеры
}

// Any — есть хоть какое-то право на камеру.
func (r Rights) Any() bool { return r != Rights{} }

// Watch — эфир и архив: то, что выдаётся жильцу.
func (r Rights) Watch() bool { return r.OnlinePlay && r.ArchMap }

// Admin — права администратора: удаление архива, правка или удаление камеры.
func (r Rights) Admin() bool { return r.ArchDel || r.DevEdit || r.DevDel }

// UnmarshalJSON принимает и пустой массив [] (так API отдаёт «прав нет»).
func (r *Rights) UnmarshalJSON(b []byte) error {
	if isEmptyArray(b) || bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		*r = Rights{}
		return nil
	}
	type plain Rights
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*r = Rights(p)
	return nil
}

// Device — камера ЛК.
type Device struct {
	Devcode string
	Name    string
	GroupID int64 // группа устройств; 0 — вне групп
	// Description — описание камеры из ЛК (может быть пустым).
	Description string
	Online      bool
	// Permissions — права псевдопользователей: id псевдопользователя → права.
	Permissions map[int64]Rights
}

// Group — группа устройств ЛК.
type Group struct {
	Name     string
	ParentID int64 // 0 — корневая
	Comment  string
	// ID — id группы, как в поле group у камер. Список групп API отдаёт без id:
	// он определяется по порядку списка (отсортирован по id; проверено 2026-10-26
	// по названиям камер и ссылкам parent_id) — только когда это однозначно.
	// Иначе 0, а возможные значения — в Candidates. IDBy — как определён:
	// names (по названиям камер), order (по порядку между известными), "" — нет.
	ID         int64
	IDBy       string
	Candidates []int64
	// Cameras — devcode камер группы (только при известном ID; без подгрупп).
	Cameras []string
}

// GroupIDConsistent — может ли группа с позицией pos в списке API иметь id
// (по правилу упорядоченности, см. AssignGroupIDs).
func GroupIDConsistent(groups []Group, pos int, id int64) bool {
	if pos < 0 || pos >= len(groups) {
		return false
	}
	for _, c := range groups[pos].Candidates {
		if c == id {
			return true
		}
	}
	return groups[pos].ID == id && id != 0
}

// Snapshot — состояние ЛК на момент чтения: псевдопользователи, камеры с
// правами и группы. Сервис читает его раз за цикл и проверяет по нему все заявки.
type Snapshot struct {
	Users   []PseudoUser
	Devices []Device
	Groups  []Group
	TakenAt time.Time
}

// FindUser ищет псевдопользователя по логину: точное совпадение, иначе —
// единственное совпадение без учёта регистра (логин в сделке набирают руками).
func (s *Snapshot) FindUser(login string) (PseudoUser, bool) {
	return findUser(s.Users, login)
}

func findUser(users []PseudoUser, login string) (PseudoUser, bool) {
	login = strings.TrimSpace(login)
	if login == "" {
		return PseudoUser{}, false
	}
	var ci []PseudoUser
	for _, u := range users {
		if u.Login == login {
			return u, true
		}
		if strings.EqualFold(u.Login, login) {
			ci = append(ci, u)
		}
	}
	if len(ci) == 1 {
		return ci[0], true
	}
	return PseudoUser{}, false
}

// UserCameras — камеры, на которые у псевдопользователя есть хоть какое-то право.
func (s *Snapshot) UserCameras(userID int64) map[string]Rights {
	out := map[string]Rights{}
	for _, d := range s.Devices {
		if r, ok := d.Permissions[userID]; ok && r.Any() {
			out[d.Devcode] = r
		}
	}
	return out
}

// GroupCameras — devcode камер, входящих в группы ids (без подгрупп).
func (s *Snapshot) GroupCameras(ids []int64) []string {
	want := map[int64]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []string
	for _, d := range s.Devices {
		if d.GroupID != 0 && want[d.GroupID] {
			out = append(out, d.Devcode)
		}
	}
	return out
}

// Device ищет камеру по devcode.
func (s *Snapshot) Device(devcode string) (Device, bool) {
	for _, d := range s.Devices {
		if d.Devcode == devcode {
			return d, true
		}
	}
	return Device{}, false
}

// MaskLogin — логин для логов: сгенерированный («ls» + лицевой счёт) — буквы
// префикса и решётки вместо цифр; любой другой (может содержать ФИО или email) —
// первая буква и звёздочки.
func MaskLogin(login string) string {
	r := []rune(strings.TrimSpace(login))
	if len(r) == 0 {
		return "—"
	}
	prefix := 0
	for prefix < len(r) && prefix < 2 && r[prefix] < unicode.MaxASCII && unicode.IsLetter(r[prefix]) {
		prefix++
	}
	generated := prefix > 0 && prefix < len(r)
	for _, x := range r[prefix:] {
		generated = generated && unicode.IsDigit(x)
	}
	out := make([]rune, len(r))
	for i, x := range r {
		switch {
		case generated && i < prefix, !generated && i == 0:
			out[i] = x
		case unicode.IsDigit(x):
			out[i] = '#'
		default:
			out[i] = '*'
		}
	}
	return string(out)
}

// ---------- разбор ----------

func isEmptyArray(b []byte) bool {
	t := bytes.TrimSpace(b)
	if len(t) < 2 || t[0] != '[' {
		return false
	}
	return len(bytes.TrimSpace(t[1:len(t)-1])) == 0
}
