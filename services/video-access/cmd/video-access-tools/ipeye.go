package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"bitrix-auto/services/video-access/internal/app"
	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/ipeye"
	"bitrix-auto/services/video-access/internal/domain/password"
	"bitrix-auto/services/video-access/internal/ipeyegw"
)

// ipeye — ручные операции с ЛК IPEYE через ipeye-gateway: сводка, группы, права
// псевдопользователя, смена пароля и удаление (только логины из ipeye.test_logins;
// изменения пропускает и режим записи шлюза).
// Логины жильцов выводятся только маскированными; полностью — только тестовые.

const ipeyeUsage = `video-access-tools ipeye <действие> [флаги]

Действия:
  info                       количество псевдопользователей, камер и групп (только чтение)
  audit                      мкр 17 и привязка камер к домам houses.yaml: группы и камеры с «17»/«мкр», камеры вне групп (только чтение)
  groups                     группы устройств: позиция, родитель, id (или кандидаты), камер
  access  --login <логин>    права псевдопользователя на камеры по группам (только чтение)
  passwd  --login <логин> [--password <пароль>]
                             сменить пароль (только ipeye.test_logins); новый пароль выводится один раз
  delete  --login <логин> --yes
                             удалить псевдопользователя (только ipeye.test_logins)

Веб-интерфейс ЛК (того, чего нет в API):
  lk-create --login <логин> --groups <id группы устройств,…> [--password <пароль>]
                             создать псевдопользователя с правами «эфир и архив» на камеры групп
                             (только ipeye.test_logins); пароль выводится один раз
  lk-grant  --login <логин> --groups <id,…>
                             выдать существующему права «эфир и архив» на камеры групп (только ipeye.test_logins)
`

func runIPEYE(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprint(stderr, ipeyeUsage)
		return app.ErrUsage
	}
	action := args[0]
	fs := flag.NewFlagSet("ipeye "+action, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common   commonFlags
		login    string
		newPass  string
		yes      bool
		allNames bool
		groupIDs string
	)
	common.register(fs)
	fs.StringVar(&login, "login", "", "логин псевдопользователя")
	fs.StringVar(&newPass, "password", "", "новый пароль (по умолчанию — сгенерировать)")
	fs.BoolVar(&yes, "yes", false, "подтвердить удаление")
	fs.BoolVar(&allNames, "names", false, "access: названия камер (только для тестовых логинов)")
	fs.StringVar(&groupIDs, "groups", "", "lk-create, lk-grant: id групп устройств через запятую")
	fs.Usage = func() { fmt.Fprint(stderr, ipeyeUsage); fs.PrintDefaults() }
	if err := app.ParseFlags(fs, args[1:]); err != nil {
		return err
	}
	// Порталу Битрикс24 команда не обращается: нужен только ipeye-gateway.
	cfg, err := common.Load(fs)
	if err != nil {
		return err
	}
	logger, err := app.NewLogger(cfg.Log.Level, stderr)
	if err != nil {
		return err
	}
	c, err := app.NewIPEYEGateway(cfg, logger)
	if err != nil {
		return err
	}
	isTest := map[string]bool{}
	for _, l := range cfg.IPEYE.TestLogins {
		isTest[l] = true
	}
	show := func(l string) string {
		if isTest[l] {
			return l
		}
		return ipeye.MaskLogin(l)
	}

	switch action {
	case "info":
		snap, err := c.Snapshot(ctx)
		if err != nil {
			return err
		}
		withRights := 0
		for _, u := range snap.Users {
			if len(snap.UserCameras(u.ID)) > 0 {
				withRights++
			}
		}
		known, ambiguous := 0, 0
		for _, g := range snap.Groups {
			if g.ID != 0 {
				known++
			} else {
				ambiguous++
			}
		}
		noGroup := 0
		for _, d := range snap.Devices {
			if d.GroupID == 0 {
				noGroup++
			}
		}
		fmt.Fprintf(stdout, "Псевдопользователей: %d (с правами на камеры: %d)\n", len(snap.Users), withRights)
		fmt.Fprintf(stdout, "Камер: %d (вне групп: %d)\n", len(snap.Devices), noGroup)
		fmt.Fprintf(stdout, "Групп устройств: %d, id определён по порядку списка: %d, неоднозначно: %d\n", len(snap.Groups), known, ambiguous)
		for _, l := range cfg.IPEYE.TestLogins {
			_, ok := snap.FindUser(l)
			fmt.Fprintf(stdout, "Тестовый логин %s: %s\n", l, map[bool]string{true: "есть", false: "нет в ЛК"}[ok])
		}
		return nil

	case "groups":
		snap, err := c.Snapshot(ctx)
		if err != nil {
			return err
		}
		printGroups(stdout, snap)
		return nil

	case "audit":
		snap, err := c.Snapshot(ctx)
		if err != nil {
			return err
		}
		dir, err := config.LoadHouses(cfg.Service.HousesFile)
		if err != nil {
			return err
		}
		printAudit(stdout, snap, dir)
		return nil

	case "access":
		if login == "" {
			return fmt.Errorf("укажите --login")
		}
		snap, err := c.Snapshot(ctx)
		if err != nil {
			return err
		}
		u, ok := snap.FindUser(login)
		if !ok {
			return fmt.Errorf("псевдопользователь %s не найден", show(login))
		}
		cams := snap.UserCameras(u.ID)
		fmt.Fprintf(stdout, "Псевдопользователь %s (id %d): камер с правами %d\n", show(u.Login), u.ID, len(cams))
		byGroup := map[int64][]string{}
		for dc := range cams {
			d, _ := snap.Device(dc)
			byGroup[d.GroupID] = append(byGroup[d.GroupID], dc)
		}
		names := groupNames(snap)
		tw := newTable(stdout)
		fmt.Fprintln(tw, "  группа\tкамер в группе\tс правами\tэфир+архив\tадмин")
		for _, gid := range sortedIDs(byGroup) {
			watch, admin := 0, 0
			for _, dc := range byGroup[gid] {
				if cams[dc].Watch() {
					watch++
				}
				if cams[dc].Admin() {
					admin++
				}
			}
			fmt.Fprintf(tw, "  %d %s\t%d\t%d\t%d\t%d\n", gid, names[gid], len(snap.GroupCameras([]int64{gid})), len(byGroup[gid]), watch, admin)
		}
		tw.Flush()
		if allNames {
			if !isTest[u.Login] {
				return fmt.Errorf("--names — только для логинов из ipeye.test_logins")
			}
			for _, gid := range sortedIDs(byGroup) {
				for _, dc := range byGroup[gid] {
					d, _ := snap.Device(dc)
					fmt.Fprintf(stdout, "  [%d] %s — %+v\n", gid, d.Name, cams[dc])
				}
			}
		}
		return nil

	case "passwd":
		if login == "" {
			return fmt.Errorf("укажите --login")
		}
		if !isTest[login] {
			return fmt.Errorf("passwd — только для логинов из ipeye.test_logins")
		}
		if newPass == "" {
			if newPass, err = password.Generate(); err != nil {
				return err
			}
		}
		before, err := pseudoUsers(ctx, c)
		if err != nil {
			return err
		}
		if err := c.ChangePassword(ctx, login, newPass); err != nil {
			return err
		}
		after, err := pseudoUsers(ctx, c)
		if err != nil {
			return err
		}
		u, _ := findLogin(after, login)
		was, _ := findLogin(before, login)
		fmt.Fprintf(stdout, "Пароль псевдопользователя %s (id %d) сменён.\n", show(u.Login), u.ID)
		fmt.Fprintf(stdout, "Новый пароль (показывается один раз): %s\n", newPass)
		fmt.Fprintf(stdout, "Логин и id после смены: %s\n", map[bool]string{true: "не изменились", false: "ИЗМЕНИЛИСЬ — проверьте в ЛК"}[u == was && u.ID != 0])
		return nil

	case "delete":
		if login == "" {
			return fmt.Errorf("укажите --login")
		}
		if !isTest[login] {
			return fmt.Errorf("delete — только для логинов из ipeye.test_logins")
		}
		if !yes {
			return fmt.Errorf("удаление необратимо: добавьте --yes")
		}
		if err := c.DeletePseudoUser(ctx, login); err != nil {
			return err
		}
		users, err := pseudoUsers(ctx, c)
		if err != nil {
			return err
		}
		_, still := findLogin(users, login)
		fmt.Fprintf(stdout, "Псевдопользователь %s удалён; в списке ЛК: %s\n", show(login), map[bool]string{true: "ЕЩЁ ЕСТЬ", false: "нет"}[still])
		return nil

	case "lk-create", "lk-grant":
		return runLK(ctx, stdout, action, c, isTest, show, login, newPass, groupIDs)
	}
	fmt.Fprintf(stderr, "неизвестное действие %q\n\n%s", action, ipeyeUsage)
	return app.ErrUsage
}

func findLogin(users []ipeye.PseudoUser, login string) (ipeye.PseudoUser, bool) {
	s := &ipeye.Snapshot{Users: users}
	return s.FindUser(login)
}

// groupNames — id группы → название (только однозначно определённые id).
func groupNames(snap *ipeye.Snapshot) map[int64]string {
	out := map[int64]string{}
	for _, g := range snap.Groups {
		if g.ID != 0 {
			out[g.ID] = "«" + g.Name + "»"
		}
	}
	return out
}

func sortedIDs[V any](m map[int64]V) []int64 {
	ids := make([]int64, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// printGroups — группы в порядке API: позиция, название, родитель, id или
// кандидаты (с числом камер у каждого).
func printGroups(w io.Writer, snap *ipeye.Snapshot) {
	fmt.Fprintf(w, "Группы устройств (%d) в порядке API; id групп API не отдаёт — определяется по порядку:\n", len(snap.Groups))
	tw := newTable(w)
	fmt.Fprintln(tw, "  №\tназвание\tродитель\tid (камер)")
	for i, g := range snap.Groups {
		parent := "—"
		if g.ParentID != 0 {
			parent = strconv.FormatInt(g.ParentID, 10)
		}
		var ids []string
		switch {
		case g.ID != 0:
			ids = []string{fmt.Sprintf("%d (%d) — %s", g.ID, len(g.Cameras), map[string]string{"names": "по названиям камер", "order": "по порядку"}[g.IDBy])}
		case len(g.Candidates) == 0:
			ids = []string{"пустая (камер и подгрупп нет)"}
		default:
			for _, c := range g.Candidates {
				ids = append(ids, fmt.Sprintf("%d (%d)", c, len(snap.GroupCameras([]int64{c}))))
			}
			ids = append(ids, "или пустая")
		}
		fmt.Fprintf(tw, "  %d\t%s\t%s\t%s\n", i+1, g.Name, parent, strings.Join(ids, " | "))
	}
	tw.Flush()
}

// pseudoUsers — псевдопользователи ЛК из снимка шлюза (после изменений через шлюз
// снимок читается заново).
func pseudoUsers(ctx context.Context, c *ipeyegw.Client) ([]ipeye.PseudoUser, error) {
	snap, err := c.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snap.Users, nil
}
