package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"ipeye-access/internal/actions"
	"ipeye-access/internal/bitrix"
	"ipeye-access/internal/config"
	"ipeye-access/internal/ipeye"
	"ipeye-access/internal/messages"
	"ipeye-access/internal/password"
	"ipeye-access/internal/store"
)

// Шаг 8 — живой режим только для тестовых сделок (run --live-test --once --deal N).
// Запись в CRM — только в сделки из test_objects (bitrix.DealWriter: проверка до
// запроса и в HTTP-транспорте), изменения IPEYE — только для ipeye.test_logins
// (клиенты API и веб-ЛК с Live=false). Движок ведёт живыми только сделки
// LiveDeals; остальные — в теневом режиме.

// newProvisioner — создание псевдопользователя: через веб-ЛК (lk задан или теневой
// режим) или делом сотруднику. lk == nil — теневой режим веб-ЛК (только лог).
func newProvisioner(cfg config.Config, tmpl *messages.Templates, log *slog.Logger, crm actions.CRMWriter,
	users actions.UserAdmin, lk actions.LKAdmin) actions.Provisioner {
	shadow := lk == nil
	todo := actions.TodoProvisioner{
		CRM: crm, Users: users, Templates: tmpl, Deadline: cfg.IPEYE.TodoDeadline, MaskLogin: shadow,
	}
	if cfg.IPEYE.CreateVia != config.CreateViaLK {
		return todo
	}
	return actions.LKProvisioner{LK: lk, Fallback: todo, NewPassword: password.Generate, Shadow: shadow, Log: log}
}

type liveParams struct {
	cfg    config.Config
	writer func(reg *bitrix.TestRegistry) actions.DealWriter
	st     *store.Store
	ipc    *ipeye.Client
	tmpl   *messages.Templates
	log    *slog.Logger
	logger *slog.Logger
	deals  dealsFlag
}

type liveSet struct {
	crm   actions.CRMWriter
	prov  actions.Provisioner
	deals map[int64]bool
}

// liveWriters собирает живые реализации для тестовых сделок: реестр — из
// test_objects (неудалённые сделки и контакты), отправитель — «mail_sender_name
// <mail_sender>».
func liveWriters(ctx context.Context, p liveParams) (liveSet, error) {
	objs, err := p.st.TestObjects(ctx, true)
	if err != nil {
		return liveSet{}, err
	}
	reg := bitrix.NewTestRegistry()
	deals := map[int64]bool{}
	for _, o := range objs {
		reg.Add(o.Kind, o.ID)
		if o.Kind == bitrix.TestKindDeal {
			deals[o.ID] = true
		}
	}
	if len(deals) == 0 {
		return liveSet{}, errors.New("--live-test: в test_objects нет тестовых сделок (testdeals create)")
	}
	for _, id := range p.deals {
		if !deals[id] {
			p.log.Warn("сделка не из test_objects — обрабатывается в теневом режиме", "deal", id)
		}
	}
	sc := p.cfg.Service
	if strings.TrimSpace(sc.MailSender) == "" || strings.TrimSpace(sc.MailSenderName) == "" {
		return liveSet{}, errors.New("--live-test: нужны service.mail_sender и service.mail_sender_name (отправитель писем жильцу)")
	}
	from := sc.MailFrom()
	p.log.Info("живой режим для тестовых сделок", "test_deals", len(deals), "sender", from,
		"mail_responsible", sc.MailResponsibleID)

	crm := actions.LiveCRM{W: p.writer(reg), From: from, ResponsibleID: sc.MailResponsibleID, Log: p.log}
	var lk actions.LKAdmin
	if p.cfg.IPEYE.CreateVia == config.CreateViaLK {
		lkc, err := newLK(p.cfg, p.logger, false)
		if err != nil {
			return liveSet{}, err
		}
		lk = lkc
	}
	prov := newProvisioner(p.cfg, p.tmpl, p.log, crm, p.ipc, lk)
	if lk == nil {
		// create_via: todo — без веб-ЛК, но не теневой: дела сотруднику пишутся в портал.
		prov = actions.TodoProvisioner{CRM: crm, Users: p.ipc, Templates: p.tmpl, Deadline: p.cfg.IPEYE.TodoDeadline}
	}
	return liveSet{crm: crm, prov: prov, deals: deals}, nil
}
