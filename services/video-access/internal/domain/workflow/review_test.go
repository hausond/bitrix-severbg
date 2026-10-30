package workflow

import (
	"bitrix-auto/services/video-access/internal/domain/actions"
	"bitrix-auto/services/video-access/internal/domain/requests"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/messages"
)

// Шаг 7.5: формы заявок, письмо жильцу о документах, повторная обработка.
// Все ФИО, адреса и лицевые счета выдуманы.

// movedAt — movedTime сделки в формате портала (+03:00).
func movedAt(t time.Time) string {
	return t.In(time.FixedZone("MSK", 3*3600)).Format(time.RFC3339)
}

func TestFragmentFormIsServedWithOwnStage(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", map[string]any{"title": fragmentTitle})
	e, st := h.engine()
	h.cycle(e)
	r := get(t, st, 1)
	if r.Status != requests.StatusDone || r.Verdict != "PASS" || r.Form != "video_fragment" || r.UserResult != requests.UserExisting {
		t.Fatalf("заявка: %+v", r)
	}
	// Выдача — как у постоянного доступа (пароль, письмо), стадия — своя у формы.
	if len(h.rec.emails) != 1 || !strings.Contains(h.rec.emails[0].Body, "«фрагмент видеозаписи»") ||
		!strings.Contains(h.rec.emails[0].Body, h.rec.passwords[0]) {
		t.Fatalf("письмо: %+v", h.rec.emails)
	}
	if len(h.rec.moves) != 1 || h.rec.moves[0] != h.fragmentStage {
		t.Fatalf("стадия: %v", h.rec.moves)
	}
}

func TestUnknownFormsAreNotTouched(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", map[string]any{"title": keysTitle})
	h.portal.addDeal(2, "C5:NEW", map[string]any{"title": xmeyeTitle})
	h.portal.addDeal(3, "C5:NEW", map[string]any{"title": "Иванов кв. 5 — вручную"})
	e, st := h.engine()
	if sum := h.cycle(e); sum.Candidates != 0 || sum.Processed != 0 {
		t.Fatalf("итог цикла: %+v", sum)
	}
	for id := int64(1); id <= 3; id++ {
		if _, ok, _ := st.Get(context.Background(), id); ok {
			t.Fatalf("сделка %d чужой формы попала в базу", id)
		}
	}
	if h.portal.count("crm.controller.item.getFile") != 0 || len(h.rec.moves) != 0 {
		t.Fatal("сделки чужих форм обрабатывались")
	}
}

func TestReasonGroups(t *testing.T) {
	resident := map[string]bool{}
	for _, c := range config.DefaultReasonGroups().Resident {
		resident[c] = true
	}
	cases := []struct {
		reasons []string
		want    bool
	}{
		{[]string{ReasonEGRNMissing, ReasonHouseUnknown}, true},
		{[]string{ReasonOwnerMismatch}, true},
		{[]string{ReasonOwnerUncertain}, false},
		{[]string{ReasonEGRNNotRecognized}, true},
		{[]string{ReasonPassportFileUnsupported, ReasonEGRNFileUnsupported}, true},
		{[]string{ReasonPassportNotFound, ReasonHouseNotFound}, false}, // смешанные — сотруднику
		{[]string{ReasonContactMismatch}, false},
		{[]string{"unknown_code"}, false}, // не из списков — внутренняя
		{nil, false},
	}
	for _, c := range cases {
		if got := residentOnly(c.reasons, resident); got != c.want {
			t.Errorf("%v: residentOnly = %v, ожидалось %v", c.reasons, got, c.want)
		}
	}
	// Конфиг по умолчанию согласован с шаблоном письма и известными кодами.
	g := config.DefaultReasonGroups()
	if err := ValidateReasonGroups(g.Resident, g.Internal, loadTemplates(t)); err != nil {
		t.Fatal(err)
	}
	if err := ValidateReasonGroups([]string{"egrn_missng"}, nil, loadTemplates(t)); err == nil {
		t.Fatal("опечатка в коде причины должна быть ошибкой")
	}
	if err := ValidateReasonGroups([]string{ReasonHouseNotFound}, nil, loadTemplates(t)); err == nil {
		t.Fatal("код без абзаца в письме жильцу должен быть ошибкой")
	}
}

func TestResidentReasonsSendLetterToResident(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", map[string]any{fEGRN: nil}) // выписки нет — и адреса тоже
	e, st := h.engine()
	h.cycle(e)
	r := get(t, st, 1)
	if r.Status != requests.StatusWaitingDocuments || r.Route != requests.RouteResident || r.Verdict != "REVIEW" ||
		!contains(r.Reasons, ReasonEGRNMissing) || len(r.Reasons) != 1 || r.ResidentSig == "" {
		t.Fatalf("заявка: %+v", r)
	}
	if len(h.rec.comments) != 0 || len(h.rec.todos) != 0 || len(h.rec.passwords) != 0 {
		t.Fatalf("сотруднику не пишем: комментарии %d, дела %d", len(h.rec.comments), len(h.rec.todos))
	}
	if len(h.rec.moves) != 1 || h.rec.moves[0] != "C5:WAIT_DOCS" {
		t.Fatalf("стадия: %v", h.rec.moves)
	}
	if len(h.rec.emails) != 1 {
		t.Fatalf("писем: %d", len(h.rec.emails))
	}
	m := h.rec.emails[0]
	if m.To != "anna@example.test" || !strings.Contains(m.Subject, "№ 1") || !strings.Contains(m.Body, "Добрый день, Анна Сергеевна.") ||
		!strings.Contains(m.Body, "не приложена выписка из ЕГРН") || !strings.Contains(m.Body, "напишите его (населённый пункт, улица, дом, квартира)") ||
		!strings.Contains(m.Body, "«постоянный доступ к архиву»") || !strings.Contains(m.Body, `ООО УК "Северный берег"`) {
		t.Fatalf("письмо жильцу:\n%s\n%s", m.Subject, m.Body)
	}
	// Только абзацы сработавших причин, без кодов.
	for _, s := range []string{"egrn_missing", "house_address_unknown", "собственником", "Не удалось прочитать паспорт"} {
		if strings.Contains(m.Body, s) {
			t.Fatalf("в письме лишнее %q:\n%s", s, m.Body)
		}
	}
	// Сделку не вернули — повторно не обрабатывается.
	if sum := h.cycle(e); sum.WaitingDocs != 1 || sum.Processed != 0 || len(h.rec.emails) != 1 {
		t.Fatalf("повторный цикл: %+v", sum)
	}
}

func TestMixedReasonsGoToStaffOnly(t *testing.T) {
	h := newHarness(t)
	h.portal.email = "" // у контакта нет email (внутренняя причина)
	h.portal.addDeal(1, "C5:NEW", map[string]any{fEGRN: nil, fAccount: ""})
	e, st := h.engine()
	h.cycle(e)
	r := get(t, st, 1)
	if r.Status != requests.StatusDone || r.Route != requests.RouteStaff || !contains(r.Reasons, ReasonEGRNMissing) || !contains(r.Reasons, ReasonNoEmail) {
		t.Fatalf("заявка: %+v", r)
	}
	if len(h.rec.emails) != 0 || len(h.rec.comments) != 1 || len(h.rec.todos) != 1 {
		t.Fatalf("письма %d, комментарии %d, дела %d", len(h.rec.emails), len(h.rec.comments), len(h.rec.todos))
	}
	if len(h.rec.moves) != 1 || h.rec.moves[0] != "C5:UC_10SFAP" {
		t.Fatalf("стадия: %v", h.rec.moves)
	}
}

func TestConfidentOwnerMismatchAsksForOwner(t *testing.T) {
	h := newHarness(t)
	// Заявитель — не собственник; паспорт подтверждён MRZ и контактом.
	h.ocr.person = docs.Person{Last: "Посторонний", First: "Пётр", Middle: "Ильич"}
	h.ocr.mrz = docs.Person{Last: "ПОСТОРОННИЙ", First: "ПЕТР", Middle: "ИЛЬИЧ"}
	h.portal.contact = [3]string{"Посторонний", "Пётр", "Ильич"}
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	h.cycle(e)
	r := get(t, st, 1)
	if r.Status != requests.StatusWaitingDocuments || r.Route != requests.RouteResident || len(r.Reasons) != 1 || r.Reasons[0] != ReasonOwnerMismatch {
		t.Fatalf("заявка: %+v", r)
	}
	body := h.rec.emails[0].Body
	if !strings.Contains(body, "заявку должен подать собственник квартиры") || !strings.Contains(body, "любой из них") {
		t.Fatalf("письмо:\n%s", body)
	}
	// ФИО из выписки и паспорта в письмо не попадают (обращение — из контакта).
	if strings.Contains(body, "Пробная") || strings.Contains(body, "Посторонний") {
		t.Fatalf("в письме ФИО из документов:\n%s", body)
	}
	// В логе — только первые буквы фамилий и оценка сходства.
	logText := h.log.String()
	if !strings.Contains(logText, `"passport_last_initial":"П"`) || !strings.Contains(logText, `"close_parts":"0/3"`) ||
		!strings.Contains(logText, `"certain":true`) || strings.Contains(logText, "Посторонний") {
		t.Fatalf("диагностика сверки в логе: %s", logText)
	}
}

func TestSimilarOwnerIsUncertain(t *testing.T) {
	h := newHarness(t)
	// Имя расходится в две буквы (ошибка OCR или опечатка) — решает сотрудник.
	h.ocr.person = docs.Person{Last: "Пробная", First: "Алла", Middle: "Сергеевна"}
	h.ocr.mrz = docs.Person{Last: "ПРОБНАЯ", First: "АЛЛА", Middle: "СЕРГЕЕВНА"}
	h.portal.contact = [3]string{"Пробная", "Алла", "Сергеевна"}
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	h.cycle(e)
	r := get(t, st, 1)
	if r.Route != requests.RouteStaff || len(r.Reasons) != 1 || r.Reasons[0] != ReasonOwnerUncertain || len(h.rec.emails) != 0 {
		t.Fatalf("заявка: %+v, писем %d", r, len(h.rec.emails))
	}
	if !strings.Contains(h.log.String(), `"close_parts":"3/3"`) {
		t.Fatal("в логе нет оценки сходства")
	}
}

func TestReturnedDealIsProcessedAgain(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", map[string]any{fEGRN: nil, "movedTime": movedAt(h.now.Add(-time.Hour))})
	e, st := h.engine()
	h.cycle(e)
	if r := get(t, st, 1); r.Status != requests.StatusWaitingDocuments || r.Attempt != 1 {
		t.Fatalf("первая попытка: %+v", r)
	}
	// Жилец дослал выписку, сотрудник приложил её и вернул сделку на исходную стадию.
	h.now = h.now.Add(3 * time.Hour)
	h.portal.deals[0][fEGRN] = h.portal.fileField(12, "egrn")
	h.portal.deals[0]["movedTime"] = movedAt(h.now.Add(-time.Hour))
	sum := h.cycle(e)
	if sum.Reopened != 1 || sum.Processed != 1 {
		t.Fatalf("итог цикла: %+v", sum)
	}
	r := get(t, st, 1)
	if r.Status != requests.StatusDone || r.Verdict != "PASS" || r.Attempt != 2 || len(r.Reasons) != 0 || r.Route != "" {
		t.Fatalf("вторая попытка: %+v", r)
	}
	if len(h.rec.emails) != 2 || !strings.Contains(h.rec.emails[1].Body, h.rec.passwords[0]) {
		t.Fatalf("письма: %d", len(h.rec.emails))
	}
	if len(h.rec.moves) != 2 || h.rec.moves[1] != "C5:FINAL_INVOICE" {
		t.Fatalf("стадии: %v", h.rec.moves)
	}
	// Журнал: прошлая попытка сохранена под @1, переход записан.
	ctx := context.Background()
	for _, step := range []requests.Status{"emailing_resident@1", "moving_stage@1", requests.StepReopened, requests.StatusEmailing, requests.StatusMovingStage} {
		if a, ok, err := st.GetAction(ctx, 1, step); err != nil || !ok || a.State != requests.ActionDone {
			t.Fatalf("журнал %s: %+v ok=%v err=%v", step, a, ok, err)
		}
	}
	// done повторно не обрабатывается, даже если сделку снова двигали.
	h.now = h.now.Add(time.Hour)
	h.portal.deals[0]["movedTime"] = movedAt(h.now)
	if sum := h.cycle(e); sum.AlreadyDone != 1 || sum.Processed != 0 || len(h.rec.emails) != 2 {
		t.Fatalf("после done: %+v", sum)
	}
}

func TestSameResidentLetterAtMostDaily(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", map[string]any{fEGRN: nil, "movedTime": movedAt(h.now.Add(-time.Hour))})
	e, st := h.engine()
	h.cycle(e)
	if len(h.rec.emails) != 1 {
		t.Fatalf("писем: %d", len(h.rec.emails))
	}
	// Сотрудник вернул сделку через 2 часа, документы те же — письмо не повторяется,
	// сделка снова уходит ждать документы.
	returnDeal := func(after time.Duration) {
		h.now = h.now.Add(after)
		h.portal.deals[0]["movedTime"] = movedAt(h.now.Add(-time.Minute))
		if sum := h.cycle(e); sum.Reopened != 1 {
			t.Fatalf("итог цикла: %+v", sum)
		}
	}
	returnDeal(2 * time.Hour)
	r := get(t, st, 1)
	if r.Status != requests.StatusWaitingDocuments || r.Attempt != 2 || len(h.rec.emails) != 1 || len(h.rec.moves) != 2 {
		t.Fatalf("вторая попытка: %+v, писем %d, стадий %d", r, len(h.rec.emails), len(h.rec.moves))
	}
	if a, ok, _ := st.GetAction(context.Background(), 1, requests.StatusEmailingResident); !ok || a.Result != "skipped:same_reasons" {
		t.Fatalf("журнал письма: %+v", a)
	}
	// Через сутки после письма — то же письмо можно отправить снова.
	returnDeal(23 * time.Hour)
	if r := get(t, st, 1); r.Attempt != 3 || len(h.rec.emails) != 2 {
		t.Fatalf("третья попытка: %+v, писем %d", r, len(h.rec.emails))
	}
	// Другой набор причин — письмо сразу.
	h.portal.deals[0][fEGRN] = h.portal.fileField(12, "egrn")
	h.ocr.person = docs.Person{Last: "Посторонний", First: "Пётр", Middle: "Ильич"}
	h.ocr.mrz = docs.Person{Last: "ПОСТОРОННИЙ", First: "ПЕТР", Middle: "ИЛЬИЧ"}
	h.portal.contact = [3]string{"Посторонний", "Пётр", "Ильич"}
	returnDeal(time.Hour)
	if len(h.rec.emails) != 3 || !strings.Contains(h.rec.emails[2].Body, "собственник") {
		t.Fatalf("писем %d", len(h.rec.emails))
	}
}

func TestShadowResidentLetterHasNoPersonalData(t *testing.T) {
	h := newHarness(t)
	h.mode = config.ModeShadow
	h.portal.addDeal(1, "C5:NEW", map[string]any{fEGRN: nil, "movedTime": movedAt(h.now.Add(-time.Hour))})
	e, st := h.engine()
	h.cycle(e)
	if r := get(t, st, 1); r.Status != requests.StatusWaitingDocuments {
		t.Fatalf("заявка: %+v", r)
	}
	logText := h.log.String()
	if !strings.Contains(logText, "не приложена выписка из ЕГРН") || !strings.Contains(logText, "имя жильца") {
		t.Fatal("в логе нет теневого письма жильцу с заглушкой имени")
	}
	for _, s := range []string{"Анна", "Пробная", "anna@example.test"} {
		if strings.Contains(logText, s) {
			t.Fatalf("в логе ПДн: %q", s)
		}
	}
	// В тени стадия не меняется: сделка остаётся на исходной, но не «возвращена».
	if sum := h.cycle(e); sum.WaitingDocs != 1 || sum.Reopened != 0 {
		t.Fatalf("повторный цикл в тени: %+v", sum)
	}
}

func loadTemplates(t *testing.T) *messages.Templates {
	t.Helper()
	tmpl, err := messages.Load(os.DirFS(filepath.Join("..", "..", "..", "templates")))
	if err != nil {
		t.Fatal(err)
	}
	return tmpl
}

func TestOwnerMismatchOnlySubjectHasNoDocumentsHint(t *testing.T) {
	h := newHarness(t)
	h.ocr.person = docs.Person{Last: "Посторонний", First: "Пётр", Middle: "Ильич"}
	h.ocr.mrz = docs.Person{Last: "ПОСТОРОННИЙ", First: "ПЕТР", Middle: "ИЛЬИЧ"}
	h.portal.contact = [3]string{"Посторонний", "Пётр", "Ильич"}
	h.portal.addDeal(1, "C5:NEW", map[string]any{"title": fragmentTitle})
	e, _ := h.engine()
	h.cycle(e)
	if len(h.rec.emails) != 1 || h.rec.emails[0].Subject != "По вашей заявке № 1" {
		t.Fatalf("тема при единственной owner_mismatch: %+v", h.rec.emails)
	}
	// Архивное предупреждение стоит в ветке «пришлите документы» — здесь её нет.
	if strings.Contains(h.rec.emails[0].Body, "поторопитесь") {
		t.Fatalf("предупреждение об архиве в письме о смене заявителя:\n%s", h.rec.emails[0].Body)
	}
}

func TestResidentEmailArchiveNoticeAndNoAccount(t *testing.T) {
	// Форма фрагмента: предупреждение об архиве отдельным абзацем перед просьбой прислать документы.
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", map[string]any{"title": fragmentTitle, fEGRN: nil, fAccount: ""})
	// Постоянный доступ: предупреждения нет.
	h.portal.addDeal(2, "C5:NEW", map[string]any{fEGRN: nil, fAccount: ""})
	e, st := h.engine()
	h.cycle(e)
	if r := get(t, st, 1); r.Route != requests.RouteResident || !contains(r.Reasons, ReasonNoAccount) {
		t.Fatalf("заявка 1: %+v", r)
	}
	var withNotice, without actions.Email
	for _, m := range h.rec.emails {
		if strings.Contains(m.Subject, "№ 1") {
			withNotice = m
		} else {
			without = m
		}
	}
	notice := "Архив хранится 7 суток, поторопитесь.\n\nПришлите, пожалуйста, нужные документы"
	if !strings.Contains(withNotice.Body, notice) || !strings.HasSuffix(withNotice.Subject, ": нужны документы") {
		t.Fatalf("письмо формы фрагмента:\n%s\n%s", withNotice.Subject, withNotice.Body)
	}
	if strings.Contains(without.Body, "поторопитесь") || !strings.Contains(without.Body, "Пришлите, пожалуйста, нужные документы") {
		t.Fatalf("письмо ЕПД-формы:\n%s", without.Body)
	}
	for _, m := range []actions.Email{withNotice, without} {
		if !strings.Contains(m.Body, "Не указан номер лицевого счёта. Напишите его в ответ на это письмо — он есть в квитанции за жилищно-коммунальные услуги (ЕПД).") {
			t.Fatalf("нет абзаца о лицевом счёте:\n%s", m.Body)
		}
	}
}

func TestFileUnsupportedAndNotRecognizedLetters(t *testing.T) {
	// Файл не открылся (Word, архив, размер, повреждён) — коды файлов, а не устаревшие.
	if got := ReasonCode(docs.ReasonPassportUnsupported); got != ReasonPassportFileUnsupported {
		t.Fatalf("паспорт: %q", got)
	}
	if got := ReasonCode(docs.ReasonEGRNUnsupported); got != ReasonEGRNFileUnsupported {
		t.Fatalf("ЕГРН: %q", got)
	}
	tmpl := loadTemplates(t)
	_, body, err := tmpl.RenderResidentEmail(messages.ResidentEmail{DealID: 7, Service: "тест",
		Reasons: []string{ReasonPassportFileUnsupported, ReasonEGRNFileUnsupported, ReasonEGRNNotRecognized}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Не удалось открыть приложенный файл с паспортом. Пришлите его фотографией в формате JPG или PNG либо PDF-файлом.",
		"Не удалось открыть приложенный файл с выпиской ЕГРН. Пришлите его фотографией в формате JPG или PNG либо PDF-файлом.",
		"Не удалось прочитать выписку из ЕГРН. Пришлите её PDF-файлом, полученным на Госуслугах или на сайте Росреестра, — не фотографией и не сканом распечатки. Если в заявке не указан адрес квартиры, напишите его в ответ на это письмо.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("в письме нет абзаца %.30q\n%s", want, body)
		}
	}
}
