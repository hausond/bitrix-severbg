package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"bitrix-auto/services/video-access/internal/domain/ipeye"
	"bitrix-auto/services/video-access/internal/domain/password"
	"bitrix-auto/services/video-access/internal/ipeyegw"
)

// runLK — создание и права через веб-ЛК IPEYE (ipeye lk-create|lk-grant; в
// ipeye-gateway). Логины жильцов не выводятся: только количества и тестовые логины.
func runLK(ctx context.Context, stdout io.Writer, action string, c *ipeyegw.Client,
	isTest map[string]bool, show func(string) string, login, newPass, groupIDs string) error {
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
		id, err := c.CreateUser(ctx, ipeye.NewUser{Login: login, Password: newPass, Devcodes: cams, Comment: "ipeye-access: проверка"})
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Псевдопользователь %s создан (id %d), камер: %d\n", show(login), id, len(cams))
		fmt.Fprintf(stdout, "Пароль (показывается один раз): %s\n", newPass)
	case "lk-grant":
		if err := c.GrantWatch(ctx, login, cams); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Псевдопользователю %s выданы права «эфир и архив» на %d камер\n", show(login), len(cams))
	}

	// Итог: права — по снимку, группа и специальные права — по псевдопользователю шлюза.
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
	x, err := c.GetPseudoUser(ctx, login)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "По веб-ЛК: группа псевдопользователей %d, специальные права: %s\n", x.UserGroupID, x.Special)
	return nil
}
