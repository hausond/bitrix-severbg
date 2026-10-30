package ipeye

import (
	"fmt"
	"sort"
)

// AccessCheck — сверка прав псевдопользователя с камерами групп дома.
type AccessCheck struct {
	Expected  int      // камер в группах дома
	Missing   []string // камеры групп без просмотра эфира
	NoArchive []string // эфир есть, архива нет
	Extra     []string // права на камеры вне групп дома
	Admin     []string // права администратора (удаление архива, правка/удаление камеры)
}

// Match — права ровно на камеры групп: эфир и архив на каждую, ничего лишнего,
// без прав администратора. Прочие права (тревоги, закладки, PTZ) не мешают.
func (a AccessCheck) Match() bool {
	return a.Expected > 0 && len(a.Missing) == 0 && len(a.NoArchive) == 0 && len(a.Extra) == 0 && len(a.Admin) == 0
}

// Signature — краткая сводка расхождения (без названий камер): по ней сервис
// понимает, изменилось ли расхождение с прошлой проверки.
func (a AccessCheck) Signature() string {
	if a.Match() {
		return ""
	}
	return fmt.Sprintf("missing=%d,no_archive=%d,extra=%d,admin=%d", len(a.Missing), len(a.NoArchive), len(a.Extra), len(a.Admin))
}

// CheckAccess сверяет права пользователя (devcode → права) с камерами групп дома.
func CheckAccess(user map[string]Rights, expected []string) AccessCheck {
	return CheckAccessWith(user, expected, nil)
}

// CheckAccessWith — то же, но камеры из allowed (подъезд, этаж — их назначает
// сотрудник) лишними не считаются; права администратора запрещены везде.
func CheckAccessWith(user map[string]Rights, expected []string, allowed map[string]bool) AccessCheck {
	a := AccessCheck{}
	want := map[string]bool{}
	for _, d := range expected {
		if !want[d] {
			want[d] = true
			a.Expected++
		}
	}
	for d := range want {
		r := user[d]
		switch {
		case !r.OnlinePlay:
			a.Missing = append(a.Missing, d)
		case !r.ArchMap:
			a.NoArchive = append(a.NoArchive, d)
		}
	}
	for d, r := range user {
		if !r.Any() {
			continue
		}
		if !want[d] && !allowed[d] {
			a.Extra = append(a.Extra, d)
		}
		if r.Admin() {
			a.Admin = append(a.Admin, d)
		}
	}
	for _, s := range [][]string{a.Missing, a.NoArchive, a.Extra, a.Admin} {
		sort.Strings(s)
	}
	return a
}
