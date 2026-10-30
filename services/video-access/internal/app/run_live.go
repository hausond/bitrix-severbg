package app

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/actions"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/messages"
	"bitrix-auto/services/video-access/internal/domain/password"
	"bitrix-auto/services/video-access/internal/ipeyegw"
	"bitrix-auto/services/video-access/internal/store"
)

// Шаг 8 — живой режим только для тестовых сделок (run --live-test --once --deal N).
// Движок ведёт живыми только сделки из test_objects (LiveDeals), остальные — в
// теневом режиме. Запись в CRM пропускает bitrix-gateway только в свои тестовые
// объекты, изменения IPEYE — ipeye-gateway только для тестовых логинов (режимы
// записи шлюзов).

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
	writer actions.DealWriter
	st     *store.Store
	ipeye  *ipeyegw.Client
	tmpl   *messages.Templates
	log    *slog.Logger
	logger *slog.Logger
	deals  DealsFlag
}

type liveSet struct {
	crm   actions.CRMWriter
	prov  actions.Provisioner
	deals map[int64]bool
}

// liveWriters собирает живые реализации для тестовых сделок (неудалённые сделки
// из test_objects); отправитель — «mail_sender_name <mail_sender>» (в шлюзе его
// задаёт политика).
func liveWriters(ctx context.Context, p liveParams) (liveSet, error) {
	objs, err := p.st.TestObjects(ctx, true)
	if err != nil {
		return liveSet{}, err
	}
	deals := map[int64]bool{}
	for _, o := range objs {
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

	crm := actions.LiveCRM{W: p.writer, From: from, ResponsibleID: sc.MailResponsibleID, Log: p.log}
	var prov actions.Provisioner
	if p.cfg.IPEYE.CreateVia == config.CreateViaLK {
		prov = newProvisioner(p.cfg, p.tmpl, p.log, crm, p.ipeye, p.ipeye)
	} else {
		// create_via: todo — без веб-ЛК, но не теневой: дела сотруднику пишутся в портал.
		prov = actions.TodoProvisioner{CRM: crm, Users: p.ipeye, Templates: p.tmpl, Deadline: p.cfg.IPEYE.TodoDeadline}
	}
	return liveSet{crm: crm, prov: prov, deals: deals}, nil
}
