package main

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/ipeye"
)

// Дом псевдопользователя по его логину. Сотрудники составляли логины из
// сокращения улицы, номера дома и квартиры: «test10_kv…», «test30_kv…»,
// «mkr99-1_2-…kv» (мкр 99, д. 1/2), «testa1_kv…» (проверено 2026-10-26 по
// частым фрагментам логинов, без вывода самих логинов). Улица сравнивается с
// транслитом названия из справочника (от 3 букв, по началу), номер — с номером дома.
// Квартира и прочие части логина не используются и не выводятся.

// loginStop — части логинов, не являющиеся улицей.
var loginStop = map[string]bool{"kv": true, "fl": true, "st": true, "zk": true, "krl": true, "p": true,
	"parking": true, "policy": true, "forpolice": true}

// loginHouse — дом по логину; kind: house (найден дом), parking, service (служебный), "" — не понят.
func loginHouse(login string, dir *houses.Directory) (houses.House, string) {
	// Сначала — по справочнику: шаблоны логина дома или его префикс («TESTZK_6-1-2P»).
	for _, h := range dir.Houses {
		if matchTemplates(login, h.LoginTemplates()) {
			return h, "house"
		}
	}
	best, bestLen := houses.House{}, 0 // самый длинный подходящий префикс («MKR99-1_2» важнее «MKR99-1»)
	for _, h := range dir.Houses {
		if p := strings.TrimSpace(h.LoginPrefix); p != "" && len(p) > bestLen && len(login) > len(p) &&
			strings.EqualFold(login[:len(p)], p) && !isAlnumByte(login[len(p)]) {
			best, bestLen = h, len(p)
		}
	}
	if bestLen > 0 {
		return best, "house"
	}
	toks := loginTokens(strings.ToLower(login))
	for i, t := range toks {
		switch {
		case t == "parking":
			return houses.House{}, "parking"
		case t == "policy" || t == "forpolice":
			return houses.House{}, "service"
		}
		if !isLetters(t) || loginStop[t] {
			continue
		}
		nums := nextNumbers(toks[i+1:], 3)
		if t == "mkr" || t == "dom" {
			// мкр <район>-<дом>_<корпус>
			if len(nums) >= 2 {
				return pickHouse(dir, func(h houses.House) bool {
					d, ok := strings.CutPrefix(strings.ToLower(h.Street), "мкр ")
					return ok && strings.TrimSpace(d) == nums[0]
				}, nums[1:])
			}
			return houses.House{}, ""
		}
		if len([]rune(t)) < 3 || len(nums) == 0 {
			continue
		}
		return pickHouse(dir, func(h houses.House) bool {
			for _, w := range strings.FieldsFunc(strings.ToLower(h.Street), func(r rune) bool { return !unicode.IsLetter(r) }) {
				if len([]rune(w)) >= 4 && strings.HasPrefix(translit(w), t) {
					return true
				}
			}
			return false
		}, nums)
	}
	return houses.House{}, ""
}

// pickHouse — дом на улице street с номером «N/M» (если есть) или «N».
func pickHouse(dir *houses.Directory, street func(houses.House) bool, nums []string) (houses.House, string) {
	var want []string
	if len(nums) >= 2 {
		want = append(want, nums[0]+"/"+nums[1])
	}
	want = append(want, nums[0])
	for _, w := range want {
		var found []houses.House
		for _, h := range dir.Houses {
			if street(h) && strings.ToLower(strings.TrimSpace(h.House)) == w {
				found = append(found, h)
			}
		}
		if len(found) == 1 {
			return found[0], "house"
		}
	}
	return houses.House{}, ""
}

func loginTokens(s string) []string {
	var out []string
	var cur []rune
	kind := 0 // 1 — буквы, 2 — цифры
	flush := func() {
		if len(cur) > 0 {
			out = append(out, string(cur))
			cur = cur[:0]
		}
	}
	for _, r := range s {
		k := 0
		switch {
		case unicode.IsLetter(r):
			k = 1
		case unicode.IsDigit(r):
			k = 2
		}
		if k != kind {
			flush()
		}
		kind = k
		if k != 0 {
			cur = append(cur, r)
		}
	}
	flush()
	return out
}

func nextNumbers(toks []string, n int) []string {
	var out []string
	for _, t := range toks {
		if len(out) >= n {
			break
		}
		if !isLetters(t) {
			out = append(out, strings.TrimLeft(t, "0"))
			continue
		}
		break // число дома — сразу за улицей
	}
	return out
}

func isLetters(s string) bool {
	for _, r := range s {
		if !unicode.IsLetter(r) {
			return false
		}
	}
	return s != ""
}

var translitTable = map[rune]string{'а': "a", 'б': "b", 'в': "v", 'г': "g", 'д': "d", 'е': "e", 'ё': "e", 'ж': "zh",
	'з': "z", 'и': "i", 'й': "y", 'к': "k", 'л': "l", 'м': "m", 'н': "n", 'о': "o", 'п': "p", 'р': "r", 'с': "s",
	'т': "t", 'у': "u", 'ф': "f", 'х': "h", 'ц': "c", 'ч': "ch", 'ш': "sh", 'щ': "sch", 'ъ': "", 'ы': "y", 'ь': "",
	'э': "e", 'ю': "yu", 'я': "ya"}

func translit(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if t, ok := translitTable[r]; ok {
			b.WriteString(t)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// loginEvidence — жильцы дома, найденные по логинам.
type loginEvidence struct {
	house    houses.House
	users    int
	noRights int
	combos   map[string]int // набор групп (id через «,») → жильцов
	groups   map[int64]int  // группа → жильцов
	// rights — права жильцов с доступом (для сверки с предложенным набором групп).
	rights []map[string]ipeye.Rights
}

// matchTop — сколько жильцов прошли бы сверку прав сервиса с самым частым набором
// групп (эфир и архив на все камеры, ничего лишнего, без администратора) и почему нет.
func (ev *loginEvidence) matchTop(snap *ipeye.Snapshot) (match int, why map[string]int) {
	top, _ := (&houseEvidence{combos: ev.combos}).topCombo()
	cams := snap.GroupCameras(top)
	why = map[string]int{}
	for _, r := range ev.rights {
		chk := ipeye.CheckAccess(r, cams)
		if chk.Match() {
			match++
			continue
		}
		if len(chk.Missing) > 0 {
			why["нет эфира на части камер"]++
		}
		if len(chk.NoArchive) > 0 {
			why["нет архива"]++
		}
		if len(chk.Extra) > 0 {
			why["лишние камеры"]++
		}
		if len(chk.Admin) > 0 {
			why["права администратора"]++
		}
	}
	return match, why
}

// residentsByLogin — псевдопользователи ЛК по домам (по логину).
func residentsByLogin(snap *ipeye.Snapshot, dir *houses.Directory) (map[string]*loginEvidence, map[string]int) {
	byHouse := map[string]*loginEvidence{}
	other := map[string]int{} // parking | service | unknown
	for _, u := range snap.Users {
		h, kind := loginHouse(u.Login, dir)
		if kind != "house" {
			if kind == "" {
				kind = "unknown"
			}
			other[kind]++
			continue
		}
		ev := byHouse[h.ID]
		if ev == nil {
			ev = &loginEvidence{house: h, combos: map[string]int{}, groups: map[int64]int{}}
			byHouse[h.ID] = ev
		}
		ev.users++
		set := map[int64]bool{}
		rights := snap.UserCameras(u.ID)
		for dc, r := range rights {
			if r.OnlinePlay {
				d, _ := snap.Device(dc)
				set[d.GroupID] = true
			}
		}
		if len(set) == 0 {
			ev.noRights++
			continue
		}
		ev.rights = append(ev.rights, rights)
		var key []string
		for _, gid := range sortedIDs(set) {
			key = append(key, strconv.FormatInt(gid, 10))
			ev.groups[gid]++
		}
		ev.combos[strings.Join(key, ",")]++
	}
	return byHouse, other
}

// commonGroups — группы, которые видят все жильцы дома с правами.
func (ev *loginEvidence) commonGroups() []int64 {
	with := ev.users - ev.noRights
	var out []int64
	for _, gid := range sortedIDs(ev.groups) {
		if ev.groups[gid] == with {
			out = append(out, gid)
		}
	}
	return out
}

func printResidentsByLogin(w io.Writer, snap *ipeye.Snapshot, byHouse map[string]*loginEvidence, other map[string]int) {
	total := 0
	for _, ev := range byHouse {
		total += ev.users
	}
	fmt.Fprintf(w, "\n== Жильцы по логинам псевдопользователей (сокращение улицы + номер дома) ==\n")
	fmt.Fprintf(w, "Сопоставлено с домами справочника: %d из %d; паркинг: %d; служебные (policy/forpolice): %d; логин не понят: %d\n",
		total, len(snap.Users), other["parking"], other["service"], other["unknown"])
	ids := make([]string, 0, len(byHouse))
	for id := range byHouse {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		ev := byHouse[id]
		h := ev.house
		fmt.Fprintf(w, "%s %s: жильцов %d, без прав на камеры %d\n", id, houseLabel(h), ev.users, ev.noRights)
		fmt.Fprintf(w, "    справочник: cameras=%v cameras_verified=%v ipeye_group=%q ipeye_group_ids=%v\n",
			h.Cameras, h.CamerasVerified, h.IPEYEGroup, h.IPEYEGroupIDs)
		var combos []string
		for c := range ev.combos {
			combos = append(combos, c)
		}
		sort.Slice(combos, func(i, j int) bool {
			return ev.combos[combos[i]] > ev.combos[combos[j]] || ev.combos[combos[i]] == ev.combos[combos[j]] && combos[i] < combos[j]
		})
		for _, c := range combos {
			var names []string
			for _, s := range strings.Split(c, ",") {
				gid, _ := strconv.ParseInt(s, 10, 64)
				names = append(names, fmt.Sprintf("%d «%s» (%d кам.)", gid, groupLabel(snap, gid), len(snap.GroupCameras([]int64{gid}))))
			}
			fmt.Fprintf(w, "    %d жил.: %s\n", ev.combos[c], strings.Join(names, " + "))
		}
		if common := ev.commonGroups(); len(common) > 0 && len(ev.combos) > 1 {
			fmt.Fprintf(w, "    общие для всех жильцов с правами: %v\n", common)
		}
		if len(ev.rights) > 0 {
			match, why := ev.matchTop(snap)
			fmt.Fprintf(w, "    повторная заявка прошла бы сверку прав (самый частый набор): %d из %d", match, len(ev.rights))
			if len(why) > 0 {
				var parts []string
				for _, k := range sortedKeys(why) {
					parts = append(parts, fmt.Sprintf("%s — %d", k, why[k]))
				}
				fmt.Fprintf(w, "; не прошли: %s", strings.Join(parts, ", "))
			}
			fmt.Fprintln(w)
		}
		if ev.users > ev.noRights {
			if !h.Cameras {
				fmt.Fprintln(w, "    ! у жильцов есть доступ к камерам, а в справочнике cameras: false")
			}
			if !h.CamerasVerified {
				fmt.Fprintln(w, "    ! доступы жильцов подтверждают камеры, а в справочнике cameras_verified: false")
			}
		} else if h.Cameras {
			fmt.Fprintln(w, "    ! в справочнике cameras: true, но ни у одного жильца дома нет прав на камеры в этом ЛК")
		}
	}
}
