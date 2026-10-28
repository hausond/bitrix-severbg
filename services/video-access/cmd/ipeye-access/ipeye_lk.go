package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"ipeye-access/internal/ipeye"
	"ipeye-access/internal/password"
)

// runLK — действия с веб-ЛК IPEYE (ipeye lk-info|lk-create|lk-grant). Логины
// жильцов не выводятся: только количества и тестовые логины.
func runLK(ctx context.Context, stdout io.Writer, action string, c *ipeye.Client, lk *ipeye.LK,
	isTest map[string]bool, show func(string) string, login, newPass, groupIDs string) error {
	if action == "lk-info" {
		return lkInfo(ctx, stdout, c, lk, isTest)
	}
	if login == "" || groupIDs == "" {
		return fmt.Errorf("укажите --login и --groups")
	}
	if !isTest[login] {
		return fmt.Errorf("%s — только для логинов из ipeye.test_logins", action)
	}
	var ids []int64
	for _, f := range strings.Split(groupIDs, ",") {
		id, err := strconv.ParseInt(strings.TrimSpace(f), 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("--groups: %q — не id группы", f)
		}
		ids = append(ids, id)
	}
	snap, err := c.Snapshot(ctx)
	if err != nil {
		return err
	}
	cams := snap.GroupCameras(ids)
	if len(cams) == 0 {
		return fmt.Errorf("в группах %s нет камер", groupIDs)
	}
	switch action {
	case "lk-create":
		if newPass == "" {
			if newPass, err = password.Generate(); err != nil {
				return err
			}
		}
		id, err := lk.CreateUser(ctx, ipeye.NewUser{Login: login, Password: newPass, Devcodes: cams, Comment: "ipeye-access: проверка"})
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Псевдопользователь %s создан (id %d), камер: %d\n", show(login), id, len(cams))
		fmt.Fprintf(stdout, "Пароль (показывается один раз): %s\n", newPass)
	case "lk-grant":
		if err := lk.GrantWatch(ctx, login, cams); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Псевдопользователю %s выданы права «эфир и архив» на %d камер\n", show(login), len(cams))
	}

	// Итог: права — по API, группа и специальные права — по веб-ЛК.
	after, err := c.Snapshot(ctx)
	if err != nil {
		return err
	}
	u, ok := after.FindUser(login)
	if !ok {
		fmt.Fprintf(stdout, "В API псевдопользователя %s пока нет\n", show(login))
		return nil
	}
	rights := after.UserCameras(u.ID)
	watch, admin, inGroups := 0, 0, 0
	want := map[string]bool{}
	for _, dc := range cams {
		want[dc] = true
	}
	for dc, r := range rights {
		if r.Watch() {
			watch++
		}
		if r.Admin() {
			admin++
		}
		if want[dc] && r.Watch() {
			inGroups++
		}
	}
	fmt.Fprintf(stdout, "По API: камер с правами %d (эфир+архив %d, админ %d); из камер групп с эфиром и архивом: %d из %d\n",
		len(rights), watch, admin, inGroups, len(cams))
	users, err := lk.ListUsers(ctx)
	if err != nil {
		return err
	}
	for _, x := range users {
		if x.ID == u.ID {
			fmt.Fprintf(stdout, "По веб-ЛК: группа псевдопользователей %d, специальные права: %s\n", x.GroupID, x.Special)
		}
	}
	return nil
}

func lkInfo(ctx context.Context, stdout io.Writer, c *ipeye.Client, lk *ipeye.LK, isTest map[string]bool) error {
	groups, err := lk.ListUserGroups(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Группы псевдопользователей веб-ЛК (метки в списке, не группы камер):")
	tw := newTable(stdout)
	fmt.Fprintln(tw, "  id\tназвание\tпсевдопользователей\tспециальные права")
	for _, g := range groups {
		fmt.Fprintf(tw, "  %d\t%s\t%d\t%s\n", g.ID, g.Name, g.Users, g.Special)
	}
	tw.Flush()
	users, err := lk.ListUsers(ctx)
	if err != nil {
		return err
	}
	special := 0
	for _, u := range users {
		if u.Special.Any() && !isTest[u.Login] {
			special++
		}
	}
	fmt.Fprintf(stdout, "Псевдопользователей: %d, со специальными правами (кроме тестовых): %d\n", len(users), special)
	for _, u := range users {
		switch {
		case isTest[u.Login]:
			fmt.Fprintf(stdout, "  %s (id %d): группа %d, специальные права: %s\n", u.Login, u.ID, u.GroupID, u.Special)
		case u.Special.Any():
			fmt.Fprintf(stdout, "  %s (id %d): группа %d, специальные права: %s\n", ipeye.MaskLogin(u.Login), u.ID, u.GroupID, u.Special)
		}
	}
	devices, err := lk.Devices(ctx)
	if err != nil {
		return err
	}
	snap, err := c.Snapshot(ctx)
	if err != nil {
		return err
	}
	missing := 0
	for _, d := range snap.Devices {
		if _, ok := devices[d.Devcode]; !ok {
			missing++
		}
	}
	fmt.Fprintf(stdout, "Камер в веб-ЛК: %d, в API: %d, из API нет в веб-ЛК: %d\n", len(devices), len(snap.Devices), missing)
	return nil
}
