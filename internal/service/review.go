package service

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"ipeye-access/internal/actions"
	"ipeye-access/internal/messages"
	"ipeye-access/internal/store"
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
func (e *Engine) route(ctx context.Context, r *store.Request) error {
	var internal []string
	for _, c := range r.Reasons {
		if !e.resident[c] {
			internal = append(internal, c)
		}
	}
	if residentOnly(r.Reasons, e.resident) {
		r.Route = store.RouteResident
		e.log.Info("REVIEW: причины исправляет жилец — письмо жильцу", "deal", r.DealID, "reasons", joinCodes(r.Reasons))
		return e.advance(ctx, r, store.StatusEmailingResident)
	}
	r.Route = store.RouteStaff
	e.log.Info("REVIEW: заявку смотрит сотрудник", "deal", r.DealID, "reasons", joinCodes(r.Reasons),
		"internal", joinCodes(internal))
	return e.advance(ctx, r, store.StatusCommenting)
}

// emailResident — письмо жильцу: что не так с документами и что прислать (абзацы
// только сработавших причин, без кодов и без ФИО из документов). То же письмо
// (тот же набор причин) — не чаще resident_email_interval: иначе только перевод стадии.
func (e *Engine) emailResident(ctx context.Context, r *store.Request, dc *dealCtx) error {
	if err := dc.load(ctx); err != nil {
		if errors.Is(err, errDealNotFound) {
			return e.finishEarly(ctx, r, ReasonDealNotFound, "сделка не найдена на портале — обработка завершена")
		}
		return err
	}
	to := dc.email()
	if to == "" {
		// Контакт или email пропали после проверки — писать некуда.
		r.Reasons, r.Route = appendUnique(r.Reasons, ReasonNoEmail), store.RouteStaff
		e.log.Warn("у контакта нет email — заявка передаётся сотруднику", "deal", r.DealID)
		return e.advance(ctx, r, store.StatusCommenting)
	}
	sig := reasonSig(r.Reasons)
	now := e.d.Now()
	if sig == r.ResidentSig && !r.ResidentEmailedAt.IsZero() && now.Sub(r.ResidentEmailedAt) < e.opts.ResidentEmailInterval {
		// Решение тоже в журнале: письмо по этой попытке не отправлялось.
		if _, err := e.runAction(ctx, r, store.StatusEmailingResident, policyOnce, func(context.Context) (string, error) {
			return "skipped:same_reasons", nil
		}); err != nil {
			return err
		}
		e.log.Info("письмо жильцу с теми же причинами уже отправлялось — повторно не отправляется", "deal", r.DealID,
			"reasons", sig, "emailed_at", r.ResidentEmailedAt.UTC().Format(time.RFC3339), "interval", e.opts.ResidentEmailInterval.String())
		return e.advance(ctx, r, store.StatusMovingStage)
	}
	form := e.formByID(r.Form)
	data := messages.ResidentEmail{DealID: r.DealID, Name: dc.greeting(), Service: form.ServiceName, Reasons: r.Reasons,
		ArchiveNotice: form.ArchiveNotice}
	if e.shadow() {
		data.Name = "<имя жильца>"
	}
	subject, body, err := e.d.Templates.RenderResidentEmail(data)
	if err != nil {
		return err
	}
	res, err := e.runAction(ctx, r, store.StatusEmailingResident, policyOnce, func(actx context.Context) (string, error) {
		return "sent", e.d.CRM.SendEmail(actx, actions.Email{
			DealID: r.DealID, ContactID: dc.contact.ID, To: to, Subject: subject, Body: body,
		})
	})
	if err != nil {
		return err
	}
	if res == "sent" {
		r.ResidentSig, r.ResidentEmailedAt = sig, now
	}
	e.log.Info("шаг выполнен: письмо жильцу о документах", "deal", r.DealID, "contact", dc.contact.ID, "reasons", sig,
		"attempt", r.Attempt)
	return e.advance(ctx, r, store.StatusMovingStage)
}

func todoRef(id int64) string { return "todo:" + strconv.FormatInt(id, 10) }

// requestReview — дело ответственному: проверить заявку (внутренние причины).
func (e *Engine) requestReview(ctx context.Context, r *store.Request, dc *dealCtx) error {
	if err := dc.loadDeal(ctx); err != nil {
		if errors.Is(err, errDealNotFound) {
			return e.finishEarly(ctx, r, ReasonDealNotFound, "сделка не найдена на портале — обработка завершена")
		}
		return err
	}
	title, text, err := e.d.Templates.RenderReviewTask(messages.ReviewComment{
		DealID: r.DealID, Reasons: r.Reasons, HouseID: r.HouseID, Shadow: e.shadow(),
	})
	if err != nil {
		return err
	}
	res, err := e.runAction(ctx, r, store.StatusRequestingReview, policyOnce, func(actx context.Context) (string, error) {
		id, err := e.d.CRM.CreateTodo(actx, actions.Todo{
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
	return e.advance(ctx, r, store.StatusMovingStage)
}
