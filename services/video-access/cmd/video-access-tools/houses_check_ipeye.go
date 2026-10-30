package main

import (
	"fmt"
	"io"
	"strings"

	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/ipeye"
)

// Сверка справочника домов с группами устройств ЛК IPEYE (houses-check).
// Названия групп — дома УК, их выводить можно.

type houseIssue struct {
	house houses.House
	text  string
}

type ipeyeCheck struct {
	unknownNames []houseIssue    // ipeye_group: такой группы в ЛК нет
	badIDs       []houseIssue    // ipeye_group_ids: в группе нет камер (или такого id нет)
	mismatched   []houseIssue    // название и id не сходятся
	suggested    []houseIssue    // название есть, id нет — подсказка
	empty        []ipeye.Group   // группы без своих камер
	unreferenced []ipeye.Group   // группы, которых нет в справочнике
	camerasNoIDs []houses.House  // cameras: true, группы IPEYE не заполнены
	groupsOf     map[string]bool // названия групп, на которые ссылается справочник
}

func compareIPEYE(dir *houses.Directory, snap *ipeye.Snapshot) ipeyeCheck {
	c := ipeyeCheck{groupsOf: map[string]bool{}}
	byName := map[string]int{}
	for i, g := range snap.Groups {
		byName[normGroupName(g.Name)] = i
	}
	usedIDs := map[int64]bool{}
	for _, h := range dir.Houses {
		names := h.GroupNames()
		if len(names) == 0 && len(h.IPEYEGroupIDs) == 0 {
			if h.Cameras {
				c.camerasNoIDs = append(c.camerasNoIDs, h)
			}
			continue
		}
		ids := map[int64]bool{}
		for _, id := range h.IPEYEGroupIDs {
			ids[id] = true
			usedIDs[id] = true
			if len(snap.GroupCameras([]int64{id})) == 0 {
				c.badIDs = append(c.badIDs, houseIssue{h, fmt.Sprintf("id %d: в группе нет камер (или такого id нет)", id)})
			}
		}
		var suggest []string
		for _, n := range names {
			pos, ok := byName[normGroupName(n)]
			if !ok {
				c.unknownNames = append(c.unknownNames, houseIssue{h, fmt.Sprintf("группы «%s» нет в ЛК", n)})
				continue
			}
			g := snap.Groups[pos]
			c.groupsOf[normGroupName(g.Name)] = true
			switch {
			case len(h.IPEYEGroupIDs) == 0 && g.ID != 0:
				suggest = append(suggest, fmt.Sprintf("«%s» → %d", g.Name, g.ID))
			case len(h.IPEYEGroupIDs) == 0:
				suggest = append(suggest, fmt.Sprintf("«%s» → один из %v (уточните в ЛК)", g.Name, g.Candidates))
			case g.ID != 0 && !ids[g.ID]:
				c.mismatched = append(c.mismatched, houseIssue{h, fmt.Sprintf("«%s» — это id %d, а в ipeye_group_ids %v", g.Name, g.ID, h.IPEYEGroupIDs)})
			case g.ID == 0:
				found := false
				for id := range ids {
					found = found || ipeye.GroupIDConsistent(snap.Groups, pos, id)
				}
				if !found {
					c.mismatched = append(c.mismatched, houseIssue{h, fmt.Sprintf("«%s» не может иметь id из %v (возможны %v)", g.Name, h.IPEYEGroupIDs, g.Candidates)})
				}
			}
		}
		if len(suggest) > 0 {
			c.suggested = append(c.suggested, houseIssue{h, strings.Join(suggest, "; ")})
		}
	}
	parents := map[int64]bool{}
	for _, g := range snap.Groups {
		parents[g.ParentID] = true
	}
	for _, g := range snap.Groups {
		if (g.ID != 0 && len(g.Cameras) == 0 && !parents[g.ID]) || (g.ID == 0 && len(g.Candidates) == 0) {
			c.empty = append(c.empty, g)
		}
		if !c.groupsOf[normGroupName(g.Name)] && (g.ID == 0 || !usedIDs[g.ID]) {
			c.unreferenced = append(c.unreferenced, g)
		}
	}
	return c
}

func normGroupName(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

func printIPEYECheck(w io.Writer, snap *ipeye.Snapshot, c ipeyeCheck) {
	known := 0
	for _, g := range snap.Groups {
		if g.ID != 0 {
			known++
		}
	}
	fmt.Fprintf(w, "\n== Сверка с ЛК IPEYE: групп %d (id определён у %d), камер %d, псевдопользователей %d ==\n",
		len(snap.Groups), known, len(snap.Devices), len(snap.Users))
	section := func(title string, items []houseIssue) {
		fmt.Fprintf(w, "\n%s: %d\n", title, len(items))
		tw := newTable(w)
		for _, it := range items {
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", it.house.ID, houseLabel(it.house), it.text)
		}
		tw.Flush()
	}
	section("ipeye_group: несуществующие названия", c.unknownNames)
	section("ipeye_group_ids: группы без камер", c.badIDs)
	section("Название и id группы не сходятся", c.mismatched)
	section("Подсказка ipeye_group_ids по названию группы", c.suggested)
	fmt.Fprintf(w, "\nДома с камерами без группы IPEYE в справочнике: %d\n", len(c.camerasNoIDs))
	tw := newTable(w)
	for _, h := range c.camerasNoIDs {
		fmt.Fprintf(tw, "  %s\t%s\tcameras_verified=%v\n", h.ID, houseLabel(h), h.CamerasVerified)
	}
	tw.Flush()
	groups := func(title string, gs []ipeye.Group) {
		fmt.Fprintf(w, "\n%s: %d\n", title, len(gs))
		tw := newTable(w)
		for _, g := range gs {
			id := "id не определён"
			switch {
			case g.ID != 0:
				id = fmt.Sprintf("id %d, камер %d", g.ID, len(g.Cameras))
			case len(g.Candidates) > 0:
				id = fmt.Sprintf("id один из %v", g.Candidates)
			case len(g.Candidates) == 0:
				id = "пустая"
			}
			fmt.Fprintf(tw, "  %s\t%s\n", g.Name, id)
		}
		tw.Flush()
	}
	groups("Группы IPEYE без своих камер (и не родители)", c.empty)
	groups("Группы IPEYE, которых нет в справочнике", c.unreferenced)
}
