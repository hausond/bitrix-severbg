package bitrixgw

import (
	"context"
	"net/http"
	"strings"
	"time"

	bgw "bitrix-auto/clients/go/bitrix-gateway"

	"bitrix-auto/services/video-access/internal/domain/bitrix"
)

// portalZone — смещение портала: время из шлюза (UTC) возвращается в том же
// виде, что отдаёт портал прямому клиенту (+03:00).
var portalZone = time.FixedZone("MSK", 3*60*60)

func portalTime(t time.Time) string { return t.In(portalZone).Format(time.RFC3339) }

// ListStages возвращает стадии воронки в порядке SORT.
func (c *Client) ListStages(ctx context.Context, categoryID int64) ([]bitrix.Stage, error) {
	var page bgw.StageList
	err := c.read(ctx, "listStages", func(ctx context.Context) (*http.Response, error) {
		return c.api.ListStages(ctx, categoryID, &bgw.ListStagesParams{})
	}, &page)
	if err != nil {
		return nil, err
	}
	out := make([]bitrix.Stage, 0, len(page.Items))
	for _, s := range page.Items {
		out = append(out, bitrix.Stage{StatusID: s.StageId, Name: s.Name, Sort: s.Sort, CategoryID: s.CategoryId,
			Semantics: map[bgw.StageSemantics]string{bgw.Success: "S", bgw.Failure: "F"}[s.Semantics]})
	}
	return out, nil
}

// DealFields возвращает описание полей сделки.
func (c *Client) DealFields(ctx context.Context) ([]bitrix.FieldMeta, error) {
	var page bgw.FieldMetaList
	err := c.read(ctx, "listDealFields", func(ctx context.Context) (*http.Response, error) {
		return c.api.ListDealFields(ctx, &bgw.ListDealFieldsParams{})
	}, &page)
	if err != nil {
		return nil, err
	}
	out := make([]bitrix.FieldMeta, 0, len(page.Items))
	for _, f := range page.Items {
		out = append(out, bitrix.FieldMeta{Code: f.Code, UpperName: f.UpperName, Type: f.Type, Title: f.Title,
			ListLabel: deref(f.ListLabel), FormLabel: deref(f.FormLabel), IsMultiple: f.IsMultiple,
			IsRequired: f.IsRequired, IsReadOnly: f.IsReadOnly, StatusType: deref(f.StatusType), Items: deref(f.Items)})
	}
	return out, nil
}

// ListStageHistory обходит переходы сделок воронки на стадию, начиная с since
// (RFC 3339; пусто — с начала), новые сначала.
func (c *Client) ListStageHistory(ctx context.Context, categoryID int64, stageID, since string,
	visit func(bitrix.StageMove) bool) error {
	limit := pageSize
	params := bgw.ListStageHistoryParams{CategoryId: categoryID, StageId: stageID, Limit: &limit}
	if since != "" {
		t, err := time.Parse(time.RFC3339, since)
		if err != nil {
			return &bitrix.Error{Method: "listStageHistory", Kind: bitrix.KindBadRequest, Description: "since: ожидается RFC 3339"}
		}
		params.Since = &t
	}
	for {
		var page bgw.StageMoveList
		err := c.read(ctx, "listStageHistory", func(ctx context.Context) (*http.Response, error) {
			return c.api.ListStageHistory(ctx, &params)
		}, &page)
		if err != nil {
			return err
		}
		for _, m := range page.Items {
			if !visit(bitrix.StageMove{DealID: m.DealId, StageID: m.StageId, CreatedTime: portalTime(m.MovedAt)}) {
				return nil
			}
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			return nil
		}
		params.Cursor = page.NextCursor
	}
}

// ListDealEmails возвращает исходящие письма сделки. Тема и текст — ПДн (в письме
// о доступе — пароль): не выводить без обезличивания.
func (c *Client) ListDealEmails(ctx context.Context, dealID int64) ([]bitrix.Activity, error) {
	limit := pageSize
	kind, dir := bgw.Email, bgw.Outgoing
	params := bgw.ListDealActivitiesParams{Type: &kind, Direction: &dir, Limit: &limit}
	var out []bitrix.Activity
	for {
		var page bgw.ActivityList
		err := c.read(ctx, "listDealActivities", func(ctx context.Context) (*http.Response, error) {
			return c.api.ListDealActivities(ctx, dealID, &params)
		}, &page)
		if err != nil {
			return nil, err
		}
		for _, a := range page.Items {
			out = append(out, bitrix.Activity{ID: a.Id, DealID: a.DealId, Subject: deref(a.Subject),
				Description: deref(a.Description), DescriptionType: descriptionType(a.DescriptionType),
				Created: portalTime(a.CreatedAt), AuthorID: deref(a.AuthorId), ResponsibleID: deref(a.AssigneeId)})
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			return out, nil
		}
		params.Cursor = page.NextCursor
	}
}

func descriptionType(t *bgw.ActivityDescriptionType) int64 {
	if t == nil {
		return 0
	}
	return map[bgw.ActivityDescriptionType]int64{bgw.Text: 1, bgw.Bbcode: 2, bgw.Html: 3}[*t]
}

// CurrentUser возвращает владельца вебхука шлюза.
func (c *Client) CurrentUser(ctx context.Context) (bitrix.User, error) {
	var u bgw.User
	err := c.read(ctx, "getCurrentUser", func(ctx context.Context) (*http.Response, error) {
		return c.api.GetCurrentUser(ctx, &bgw.GetCurrentUserParams{})
	}, &u)
	return toUser(u), err
}

// GetUser возвращает сотрудника портала.
func (c *Client) GetUser(ctx context.Context, id int64) (bitrix.User, error) {
	var u bgw.User
	err := c.read(ctx, "getUser", func(ctx context.Context) (*http.Response, error) {
		return c.api.GetUser(ctx, id, &bgw.GetUserParams{})
	}, &u)
	return toUser(u), err
}

func toUser(u bgw.User) bitrix.User {
	return bitrix.User{ID: u.Id, Name: deref(u.Name), SecondName: deref(u.SecondName), LastName: deref(u.LastName),
		Email: deref(u.Email)}
}

// MoveStage переводит сделку на стадию (шлюз сам сверяет стадию после
// неоднозначного исхода; 504 — bitrix.ErrOutcomeUnknown).
func (c *Client) MoveStage(ctx context.Context, dealID int64, stageID string) error {
	if strings.TrimSpace(stageID) == "" {
		return &bitrix.Error{Method: "updateDealStage", Kind: bitrix.KindBadRequest, Description: "стадия не задана"}
	}
	body := bgw.StageUpdate{StageId: stageID}
	key := idempotencyKey(ctx, dealID, "move-stage", body)
	return c.write(ctx, "updateDealStage", func(ctx context.Context) (*http.Response, error) {
		return c.api.UpdateDealStage(ctx, dealID, &bgw.UpdateDealStageParams{IdempotencyKey: key}, body)
	}, nil)
}

// AddTimelineComment пишет комментарий в таймлайн сделки и возвращает его id.
func (c *Client) AddTimelineComment(ctx context.Context, dealID int64, text string) (int64, error) {
	body := bgw.TimelineCommentCreate{Text: text}
	key := idempotencyKey(ctx, dealID, "comment", body)
	var out bgw.TimelineComment
	err := c.write(ctx, "createDealComment", func(ctx context.Context) (*http.Response, error) {
		return c.api.CreateDealComment(ctx, dealID, &bgw.CreateDealCommentParams{IdempotencyKey: key}, body)
	}, &out)
	return out.TimelineCommentId, err
}

// CreateTodo ставит дело в сделке и возвращает его id.
func (c *Client) CreateTodo(ctx context.Context, t bitrix.TodoSpec) (int64, error) {
	body := bgw.TodoCreate{Title: t.Title, Deadline: t.Deadline}
	if t.Description != "" {
		body.Description = &t.Description
	}
	if t.ResponsibleID > 0 {
		body.AssigneeId = &t.ResponsibleID
	}
	key := idempotencyKey(ctx, t.DealID, "create-todo", body)
	var out bgw.Todo
	err := c.write(ctx, "createDealTodo", func(ctx context.Context) (*http.Response, error) {
		return c.api.CreateDealTodo(ctx, t.DealID, &bgw.CreateDealTodoParams{IdempotencyKey: key}, body)
	}, &out)
	return out.TodoId, err
}

// SendEmail отправляет письмо контакту сделки и возвращает id дела-письма.
// Отправитель и ответственный задаёт политика шлюза (From и ResponsibleID из
// EmailSpec шлюз не принимает). Адрес, тема и текст — ПДн и секреты, в лог не писать.
func (c *Client) SendEmail(ctx context.Context, m bitrix.EmailSpec) (int64, error) {
	body := bgw.EmailCreate{ContactId: m.ContactID, To: bgwEmail(m.To), Subject: m.Subject, Html: m.HTML}
	key := idempotencyKey(ctx, m.DealID, "send-email", body)
	var out bgw.EmailSent
	err := c.write(ctx, "sendDealEmail", func(ctx context.Context) (*http.Response, error) {
		return c.api.SendDealEmail(ctx, m.DealID, &bgw.SendDealEmailParams{IdempotencyKey: key}, body)
	}, &out)
	return out.ActivityId, err
}

// CompleteTodo закрывает дело сделки (шлюз сверяет дело после неоднозначного исхода).
func (c *Client) CompleteTodo(ctx context.Context, dealID, todoID int64) error {
	key := idempotencyKey(ctx, dealID, "complete-todo-"+strings.TrimSpace(itoa(todoID)), nil)
	return c.write(ctx, "completeDealTodo", func(ctx context.Context) (*http.Response, error) {
		return c.api.CompleteDealTodo(ctx, dealID, todoID, &bgw.CompleteDealTodoParams{IdempotencyKey: key})
	}, nil)
}
