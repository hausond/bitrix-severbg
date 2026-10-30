package main

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/ipeye"
)

// printAudit — сводка по мкр 17 и привязке камер к домам справочника (только чтение).
// Логины жильцов не выводятся; названия камер частных групп — тоже (только счётчик).
func printAudit(w io.Writer, snap *ipeye.Snapshot, dir *houses.Directory) {
	gname := audGroupLabels(snap)
	private := func(d ipeye.Device) bool { return strings.Contains(strings.ToLower(gname(d.GroupID)), "частн") }

	fmt.Fprintln(w, "1. Группы, в названии которых есть «17»:")
	found := false
	for _, g := range snap.Groups {
		if !strings.Contains(g.Name, "17") {
			continue
		}
		found = true
		switch {
		case g.ID != 0:
			fmt.Fprintf(w, "   «%s» — id %d, камер %d\n", g.Name, g.ID, len(g.Cameras))
		case len(g.Candidates) == 0:
			fmt.Fprintf(w, "   «%s» — пустая (камер и подгрупп нет)\n", g.Name)
		default:
			var parts []string
			for _, c := range g.Candidates {
				parts = append(parts, fmt.Sprintf("id %d — камер %d", c, len(snap.GroupCameras([]int64{c}))))
			}
			fmt.Fprintf(w, "   «%s» — id неоднозначен: %s, либо пустая\n", g.Name, strings.Join(parts, " | "))
		}
	}
	if !found {
		fmt.Fprintln(w, "   нет")
	}

	fmt.Fprintln(w, "\n2. Камеры, в названии или описании которых есть «17» или «мкр»:")
	hidden, shown := 0, 0
	for _, d := range snap.Devices {
		text := strings.ToLower(d.Name + " " + d.Description)
		if !strings.Contains(text, "17") && !strings.Contains(text, "мкр") {
			continue
		}
		if private(d) {
			hidden++
			continue
		}
		shown++
		fmt.Fprintf(w, "   %s — группа: %s\n", d.Name, gname(d.GroupID))
	}
	if shown == 0 {
		fmt.Fprintln(w, "   нет")
	}
	if hidden > 0 {
		fmt.Fprintf(w, "   (ещё %d камер из групп «частные» — названия не выводятся)\n", hidden)
	}

	fmt.Fprintln(w, "\n3. Камеры, не входящие ни в одну группу:")
	none := 0
	for _, d := range snap.Devices {
		if d.GroupID == 0 {
			none++
			fmt.Fprintf(w, "   %s\n", d.Name)
		}
	}
	if none == 0 {
		fmt.Fprintln(w, "   нет")
	}

	fmt.Fprintln(w, "\n4. Псевдопользователи мкр 17 (логин содержит «mkr17») и их права:")
	total, n := 0, 0
	for _, u := range snap.Users {
		if !strings.Contains(strings.ToLower(u.Login), "mkr17") {
			continue
		}
		total++
		cams := snap.UserCameras(u.ID)
		if len(cams) == 0 {
			continue
		}
		n++
		fmt.Fprintf(w, "   пользователь №%d — камер с правами %d:\n", n, len(cams))
		var lines []string
		for dc, r := range cams {
			d, _ := snap.Device(dc)
			lines = append(lines, fmt.Sprintf("     %s — группа: %s; эфир+архив: %s", d.Name, gname(d.GroupID), yesNo(r.Watch())))
		}
		sort.Strings(lines)
		fmt.Fprintln(w, strings.Join(lines, "\n"))
	}
	fmt.Fprintf(w, "   всего таких пользователей %d, с правами на камеры %d\n", total, n)

	linked := map[int64]bool{}
	for _, h := range dir.Houses {
		for _, id := range h.IPEYEGroupIDs {
			linked[id] = true
		}
	}
	unlinked, noGroup := 0, 0
	byGroup := map[int64]int{}
	for _, d := range snap.Devices {
		switch {
		case d.GroupID == 0:
			unlinked++
			noGroup++
		case !linked[d.GroupID]:
			unlinked++
			byGroup[d.GroupID]++
		}
	}
	fmt.Fprintf(w, "\n5. Камер в кабинете: %d; привязано к домам houses.yaml (по ipeye_group_ids): %d; не привязано: %d (вне групп %d, в группах без дома %d)\n",
		len(snap.Devices), len(snap.Devices)-unlinked, unlinked, noGroup, unlinked-noGroup)
	for _, id := range sortedIDs(byGroup) {
		fmt.Fprintf(w, "   группа id %d %s — камер %d\n", id, gname(id), byGroup[id])
	}
}

// audGroupLabels — подпись группы по id: название или, если id неоднозначен, все названия-кандидаты.
func audGroupLabels(snap *ipeye.Snapshot) func(int64) string {
	names := map[int64][]string{}
	for _, g := range snap.Groups {
		if g.ID != 0 {
			names[g.ID] = append(names[g.ID], g.Name)
		}
		for _, c := range g.Candidates {
			names[c] = append(names[c], g.Name)
		}
	}
	return func(id int64) string {
		switch ns := names[id]; {
		case id == 0:
			return "нет"
		case len(ns) == 0:
			return fmt.Sprintf("id %d", id)
		case len(ns) == 1:
			return "«" + ns[0] + "»"
		default:
			return fmt.Sprintf("id %d (одно из: «%s»)", id, strings.Join(ns, "», «"))
		}
	}
}
