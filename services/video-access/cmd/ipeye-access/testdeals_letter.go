package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"ipeye-access/internal/actions"
	"ipeye-access/internal/bitrix"
	"ipeye-access/internal/config"
	"ipeye-access/internal/messages"
	"ipeye-access/internal/requests"
	"ipeye-access/internal/service"
	"ipeye-access/internal/store"
)

// testdeals set-email и send-letter (шаг 8.1): смена email тестового контакта и
// повторная отправка письма жильцу по тестовой сделке — тем же кодом, что и в run.

// serviceForms — формы заявок для движка из конфига.
func serviceForms(sc config.Service) []service.Form {
	forms := make([]service.Form, 0, len(sc.Forms))
	for _, f := range sc.Forms {
		forms = append(forms, service.Form{ID: f.ID, Title: requests.NewTitleMatcher(f.TitleContains),
			ServiceName: f.ServiceName, PassStage: f.PassStage,
			ArchiveNotice: strings.TrimSpace(f.ArchiveNotice), RequireAccount: f.AccountRequired()})
	}
	return forms
}

// testRegistry — реестр неудалённых тестовых объектов и множество тестовых сделок.
func testRegistry(ctx context.Context, st *store.Store) (*bitrix.TestRegistry, map[int64]bool, error) {
	objs, err := st.TestObjects(ctx, true)
	if err != nil {
		return nil, nil, err
	}
	reg := bitrix.NewTestRegistry()
	deals := map[int64]bool{}
	for _, o := range objs {
		reg.Add(o.Kind, o.ID)
		if o.Kind == bitrix.TestKindDeal {
			deals[o.ID] = true
		}
	}
	return reg, deals, nil
}

// setEmail заменяет email контакта тестовой сделки (контакт — тоже из test_objects).
func (td *testDeals) setEmail(ctx context.Context, stderr io.Writer, dealID int64, email string) error {
	st, err := store.OpenExisting(td.dbPath)
	if err != nil {
		return fmt.Errorf("база %s: %w", td.dbPath, err)
	}
	defer st.Close()
	reg, deals, err := testRegistry(ctx, st)
	if err != nil {
		return err
	}
	if !deals[dealID] {
		return fmt.Errorf("сделка %d не из test_objects", dealID)
	}
	logger, err := newLogger(td.cfg.Log.Level, stderr)
	if err != nil {
		return err
	}
	a, err := newApp(td.cfg, logger)
	if err != nil {
		return err
	}
	d, err := readDeal(ctx, a.client, dealID)
	if err != nil {
		return err
	}
	if len(d.ContactIDs) != 1 || !reg.Has(bitrix.TestKindContact, d.ContactIDs[0]) {
		return fmt.Errorf("сделка %d: контакт не из test_objects — менять нельзя", dealID)
	}
	cid := d.ContactIDs[0]
	before, err := a.client.GetContact(ctx, cid)
	if err != nil {
		return err
	}
	if err := a.client.TestWriter(reg).SetContactEmail(ctx, cid, email, before.Emails); err != nil {
		return fmt.Errorf("контакт %d: %w", cid, err)
	}
	after, err := a.client.GetContact(ctx, cid)
	if err != nil {
		return err
	}
	fmt.Fprintf(td.out, "контакт %d (сделка %d): email было %d значений, стало %d", cid, dealID, len(before.Emails), len(after.Emails))
	if len(after.Emails) != 1 || !strings.EqualFold(after.Emails[0].Value, strings.TrimSpace(email)) {
		fmt.Fprintln(td.out, " — РАСХОЖДЕНИЕ")
		return errors.New("после записи у контакта не ровно один email с новым адресом — проверьте контакт в портале")
	}
	fmt.Fprintf(td.out, ": %s\n", after.Emails[0].Value)
	return nil
}

// sendLetter повторно отправляет письмо жильцу о документах по тестовой сделке:
// движок в живом режиме только для тестовых сделок, Engine.ResendResidentEmail —
// тот же рендер и та же отправка, что в run; стадия не меняется.
func (td *testDeals) sendLetter(ctx context.Context, stderr io.Writer, dealID int64) error {
	cfg, sc := td.cfg, td.cfg.Service
	st, err := store.OpenExisting(td.dbPath)
	if err != nil {
		return fmt.Errorf("база %s: %w", td.dbPath, err)
	}
	defer st.Close()
	reg, deals, err := testRegistry(ctx, st)
	if err != nil {
		return err
	}
	if !deals[dealID] {
		return fmt.Errorf("сделка %d не из test_objects", dealID)
	}
	if strings.TrimSpace(sc.MailSender) == "" || strings.TrimSpace(sc.MailSenderName) == "" {
		return errors.New("нужны service.mail_sender и service.mail_sender_name")
	}
	logger, closeLog, err := newServiceLogger(cfg.Log.Level, sc.LogFile, stderr)
	if err != nil {
		return err
	}
	defer closeLog()
	a, err := newApp(cfg, logger)
	if err != nil {
		return err
	}
	tmpl, err := messages.Load(sc.TemplatesDir)
	if err != nil {
		return err
	}
	log := logger.With("mode", config.ModeLive, "command", "testdeals send-letter")
	shadowCRM := actions.ShadowCRM{Log: log}
	eng, err := service.New(service.Options{
		Mode: config.ModeLive, CategoryID: sc.CategoryID, SourceStages: []string{sc.SourceStage}, Forms: serviceForms(sc),
		ReviewStage: sc.ReviewStage, DocumentsStage: sc.DocumentsStage, ResidentReasons: sc.ReasonGroups.Resident,
		ResidentEmailInterval: sc.ResidentEmailInterval, UnsupportedEmailDomains: sc.UnsupportedEmailDomains, LiveDeals: deals, OnlyDeals: map[int64]bool{dealID: true},
	}, service.Deps{
		Portal: a.client, Store: st, Templates: tmpl, Log: logger,
		CRM:       actions.LiveCRM{W: a.client.DealWriter(reg), From: sc.MailFrom(), ResponsibleID: sc.MailResponsibleID, Log: log},
		ShadowCRM: shadowCRM, ShadowProvisioner: actions.TodoProvisioner{CRM: shadowCRM},
	})
	if err != nil {
		return err
	}
	log.Info("повторная отправка письма жильцу", "deal", dealID, "sender", sc.MailFrom(), "mail_responsible", sc.MailResponsibleID)
	step, err := eng.ResendResidentEmail(ctx, dealID)
	if err != nil {
		return fmt.Errorf("сделка %d: %w (шаг журнала %s)", dealID, err, dash(string(step)))
	}
	fmt.Fprintf(td.out, "сделка %d: письмо жильцу отправлено повторно, шаг журнала %s, отправитель %s\n", dealID, step, sc.MailFrom())
	return nil
}
