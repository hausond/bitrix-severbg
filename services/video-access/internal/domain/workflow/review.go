package workflow

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/services/video-access/internal/domain/actions"
	"bitrix-auto/services/video-access/internal/domain/messages"
	"bitrix-auto/services/video-access/internal/domain/requests"
)

// ---------- REVIEW: жилец или сотрудник ----------

// residentOnly — все причины из группы «жилец исправляет» (service.reason_groups):
// тогда письмо жильцу. Есть хоть одна внутренняя — заявку смотрит сотрудник
// (не просим документы, если дело не только в них).
func residentOnly(reasons []string, resident map[string]bool) bool {
	if len(reasons) == 0 {
		return false
	}
	for _, c := range reasons {
		if !resident[c] {
			return false
		}
	}
	return true
}

// reasonSig — набор причин письма (порядок не важен): по нему одинаковое письмо
// не отправляется чаще resident_email_interval.
func reasonSig(reasons []string) string {
	s := append([]string(nil), reasons...)
	sort.Strings(s)
	return strings.Join(s, ",")
}

// route — кто разбирает заявку REVIEW.
func (e *Engine) route(ctx context.Context, r *requests.State) error {
	var internal []string
	for _, c := range r.Reasons {
		if !e.resident[c] {
			internal = append(internal, c)
		}
	}
	if residentOnly(r.Reasons, e.resident) {
		r.Route = requests.RouteResident
		e.log.Info("REVIEW: причины исправляет жилец — письмо жильцу", "deal", r.DealID, "reasons", joinCodes(r.Reasons))
		return e.advance(ctx, r, requests.StatusEmailingResident)
	}
	r.Route = requests.RouteStaff
	e.log.Info("REVIEW: заявку смотрит сотрудник", "deal", r.DealID, "reasons", joinCodes(r.Reasons),
		"internal", joinCodes(internal))
	return e.advance(ctx, r, requests.StatusCommenting)
}

// emailResident — письмо жильцу: что не так с документами и что прислать (абзацы
// только сработавших причин, без кодов и без ФИО из документов). То же письмо
// (тот же набор причин) — не чаще resident_email_interval: иначе только перевод стадии.
func (e *Engine) emailResident(ctx context.Context, r *requests.State, dc *dealCtx) error {
	if err := dc.load(ctx); err != nil {
		if errors.Is(err, errDealNotFound) {
			return e.finishEarly(ctx, r, ReasonDealNotFound, "сделка не найдена на портале — обработка завершена")
		}
		return err
	}
	to := dc.email()
	if to == "" {
		// Контакт или email пропали после проверки — писать некуда.
		r.Reasons, r.Route = appendUnique(r.Reasons, ReasonNoEmail), requests.RouteStaff
		e.log.Warn("у контакта нет email — заявка передаётся сотруднику", "deal", r.DealID)
		return e.advance(ctx, r, requests.StatusCommenting)
	}
	if e.emailUnsupported(to) {
		return e.toStaffUnsupportedEmail(ctx, r)
	}
	sig := reasonSig(r.Reasons)
	now := e.d.Now()
	if sig == r.ResidentSig && !r.ResidentEmailedAt.IsZero() && now.Sub(r.ResidentEmailedAt) < e.opts.ResidentEmailInterval {
		// Решение тоже в журнале: письмо по этой попытке не отправлялось.
		if _, err := e.runAction(ctx, r, requests.StatusEmailingResident, policyOnce, func(context.Context) (string, error) {
			return "skipped:same_reasons", nil
		}); err != nil {
			return err
		}
		e.log.Info("письмо жильцу с теми же причинами уже отправлялось — повторно не отправляется", "deal", r.DealID,
			"reasons", sig, "emailed_at", r.ResidentEmailedAt.UTC().Format(time.RFC3339), "interval", e.opts.ResidentEmailInterval.String())
		return e.advance(ctx, r, requests.StatusMovingStage)
	}
	res, err := e.sendResidentLetter(ctx, r, dc, requests.StatusEmailingResident)
	if err != nil {
		return err
	}
	if res == "sent" {
		r.ResidentSig, r.ResidentEmailedAt = sig, now
	}
	e.log.Info("шаг выполнен: письмо жильцу о документах", "deal", r.DealID, "contact", dc.contact.ID, "reasons", sig,
		"attempt", r.Attempt)
	return e.advance(ctx, r, requests.StatusMovingStage)
}

// sendResidentLetter рендерит письмо жильцу о документах (причины заявки) и
// отправляет его действием step журнала (policyOnce). Возвращает результат действия:
// "sent" или сохранённый результат, если шаг уже выполнен.
func (e *Engine) sendResidentLetter(ctx context.Context, r *requests.State, dc *dealCtx, step requests.Status) (string, error) {
	form := e.formByID(r.Form)
	data := messages.ResidentEmail{DealID: r.DealID, Name: dc.greeting(), Service: form.ServiceName, Reasons: r.Reasons,
		ArchiveNotice: form.ArchiveNotice}
	if e.shadowDeal(r.DealID) {
		data.Name = "<имя жильца>"
	}
	subject, body, err := e.d.Templates.RenderResidentEmail(data)
	if err != nil {
		return "", err
	}
	return e.runAction(ctx, r, step, policyOnce, func(actx context.Context) (string, error) {
		return "sent", e.crm(r.DealID).SendEmail(actx, actions.Email{
			DealID: r.DealID, ContactID: dc.contact.ID, ResponsibleID: dc.deal.AssignedByID, To: dc.email(), Subject: subject, Body: body,
		})
	})
}

// resendPrefix — шаги журнала повторной отправки письма жильцу (testdeals send-letter).
const resendPrefix = "resend:emailing_resident:"

// ResendResidentEmail повторно отправляет письмо жильцу о документах тем же кодом,
// что и рабочий цикл (шаг 8.1, testdeals send-letter). Только для живых тестовых
// сделок (LiveDeals): лимит «то же письмо раз в сутки» для них не действует. Стадия
// и статус заявки не меняются; отправка — отдельный шаг журнала resend:emailing_resident:N.
func (e *Engine) ResendResidentEmail(ctx context.Context, dealID int64) (requests.Status, error) {
	if e.shadowDeal(dealID) {
		return "", fmt.Errorf("сделка %d не из тестовых (LiveDeals) — повторная отправка запрещена", dealID)
	}
	r, ok, err := e.d.Store.Get(ctx, dealID)
	if err != nil {
		return "", err
	}
	if !ok || r.Route != requests.RouteResident || len(r.Reasons) == 0 || r.ResidentEmailedAt.IsZero() {
		return "", fmt.Errorf("сделка %d: письмо жильцу о документах сервис не отправлял — повторять нечего", dealID)
	}
	acts, err := e.d.Store.Actions(ctx, dealID)
	if err != nil {
		return "", err
	}
	n := 1
	for _, a := range acts {
		if strings.HasPrefix(string(a.Step), resendPrefix) {
			n++
		}
	}
	dc := &dealCtx{e: e, id: dealID}
	if err := dc.load(ctx); err != nil {
		return "", err
	}
	if dc.email() == "" {
		return "", fmt.Errorf("сделка %d: у контакта нет email", dealID)
	}
	step := requests.Status(resendPrefix + strconv.Itoa(n))
	if _, err := e.sendResidentLetter(ctx, &r, dc, step); err != nil {
		return step, err
	}
	e.log.Info("письмо жильцу о документах отправлено повторно", "deal", dealID, "contact", dc.contact.ID,
		"reasons", reasonSig(r.Reasons), "step", step)
	return step, nil
}

func todoRef(id int64) string { return "todo:" + strconv.FormatInt(id, 10) }

// requestReview — дело ответственному: проверить заявку (внутренние причины).
func (e *Engine) requestReview(ctx context.Context, r *requests.State, dc *dealCtx) error {
	if err := dc.loadDeal(ctx); err != nil {
		if errors.Is(err, errDealNotFound) {
			return e.finishEarly(ctx, r, ReasonDealNotFound, "сделка не найдена на портале — обработка завершена")
		}
		return err
	}
	title, text, err := e.d.Templates.RenderReviewTask(messages.ReviewComment{
		DealID: r.DealID, Reasons: r.Reasons, HouseID: r.HouseID, Shadow: e.shadowDeal(r.DealID),
	})
	if err != nil {
		return err
	}
	res, err := e.runAction(ctx, r, requests.StatusRequestingReview, policyOnce, func(actx context.Context) (string, error) {
		id, err := e.crm(r.DealID).CreateTodo(actx, actions.Todo{
			DealID: r.DealID, ResponsibleID: dc.deal.AssignedByID, Title: title, Description: text,
			Deadline: e.d.Now().Add(e.opts.TodoDeadline),
		})
		if err != nil {
			return "", err
		}
		return todoRef(id), nil
	})
	if err != nil {
		return err
	}
	e.log.Info("шаг выполнен: дело сотруднику «проверить заявку»", "deal", r.DealID, "todo", res,
		"responsible", dc.deal.AssignedByID)
	return e.advance(ctx, r, requests.StatusMovingStage)
}
