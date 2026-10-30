package ipeye

import (
	"regexp"
	"strings"
)

// Веб-ЛК IPEYE (создание псевдопользователя и права «эфир и архив») — за
// ipeye-gateway; здесь — правила ЛК, которые сервис проверяет до запроса, и
// типы его данных.

// lkLoginRe — логин псевдопользователя, который примет ЛК: 3–30 символов из
// латинских букв, цифр, «_» и «-».
var lkLoginRe = regexp.MustCompile(`^[A-Za-z0-9_-]{3,30}$`)

// ValidLKLogin — примет ли веб-ЛК такой логин нового псевдопользователя.
func ValidLKLogin(login string) bool { return lkLoginRe.MatchString(login) }

// SpecialAccess — специальные права псевдопользователя (или группы) в ЛК.
// Жильцу не выдаётся ни одно.
type SpecialAccess struct {
	SubAdmin       bool // «Ограниченное администрирование псевдопользователей»
	DevicesAdd     bool // «Добавление устройств»
	Devices        bool // «Доступ ко всем устройствам» (полный доступ ко всем камерам)
	DevicesArchDel bool // удаление архива на всех устройствах
	DevicesDel     bool // удаление устройств
	Accounting     bool // «Бухгалтерский доступ»
	Balance        bool // «Показывать баланс»
}

// Any — включено хоть одно специальное право.
func (s SpecialAccess) Any() bool { return s != SpecialAccess{} }

// String — включённые права через запятую (для логов).
func (s SpecialAccess) String() string {
	var out []string
	for _, f := range []struct {
		on   bool
		name string
	}{{s.SubAdmin, "sub_admin"}, {s.DevicesAdd, "devices_add"}, {s.Devices, "devices"}, {s.DevicesArchDel, "devices_arch_del"},
		{s.DevicesDel, "devices_del"}, {s.Accounting, "accounting"}, {s.Balance, "balance_visibility"}} {
		if f.on {
			out = append(out, f.name)
		}
	}
	if len(out) == 0 {
		return "нет"
	}
	return strings.Join(out, ",")
}

// NewUser — новый псевдопользователь жильца.
type NewUser struct {
	Login string
	// Password — первоначальный пароль (ЛК без него не создаёт пользователя);
	// не хранится и не логируется.
	Password string
	// Devcodes — камеры с правами «эфир и архив».
	Devcodes []string
	// Comment — комментарий в ЛК (без ПДн: например, номер сделки).
	Comment string
}
