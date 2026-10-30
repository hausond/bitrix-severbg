// Package actions — изменяющие действия сервиса: псевдопользователи IPEYE и
// запись в CRM (стадия, комментарий, письмо, дело сотруднику). Здесь интерфейсы,
// реализация «создание пользователя — делом сотруднику» и теневые реализации,
// которые только пишут в лог, что было бы сделано.
//
// Правило для боевых реализаций: повтор после неоднозначной ошибки (сеть,
// таймаут, 5xx) недопустим для неидемпотентных действий — письмо, комментарий и
// дело создадутся дважды. Если реализация точно знает, что вызов не выполнен
// (отказ до отправки, 4xx валидации), она оборачивает ошибку в ErrNotApplied.
package actions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/services/video-access/internal/domain/ipeye"
	"bitrix-auto/services/video-access/internal/domain/messages"
)

// ErrNotApplied — действие точно не выполнено, повтор безопасен.
var ErrNotApplied = errors.New("действие не выполнено")

// RequestKind — что нужно сделать в ЛК IPEYE.
type RequestKind string

const (
	RequestCreate    RequestKind = "create"     // создать псевдопользователя
	RequestFixRights RequestKind = "fix_rights" // пользователь есть — добавить (исправить) права
)

// UserRequest — запрос сотруднику по псевдопользователю IPEYE жильца.
type UserRequest struct {
	Kind          RequestKind
	DealID        int64
	ResponsibleID int64  // ответственный по сделке
	Login         string // логин жильца (адрес с квартирой) — в лог только MaskLogin
	Group         string // группа(ы) устройств дома — как называть сотруднику
	// Missing — чего не хватает в правах (для RequestFixRights), без ПДн.
	Missing string
	// ManualExtra — камеры подъезда и этажа жильца сотрудник добавляет сам.
	ManualExtra bool
	// Cameras — devcode камер, на которые нужны права «эфир и архив»: при
	// создании — обязательные камеры дома, при исправлении — недостающие и без архива.
	Cameras []string
	// Unfixable — в правах есть то, что сервис сам не исправляет (лишние камеры,
	// права администратора): нужен сотрудник.
	Unfixable bool
}

// RequestResult — итог запроса на создание.
type RequestResult struct {
	// Ref — ссылка на запрос (например «todo:123»), закрывается CompleteRequest
	// после выдачи доступа; пусто — закрывать нечего.
	Ref string
	// Created — пользователь уже создан (автоматическая реализация): ждать не нужно.
	Created bool
}

// Provisioner — псевдопользователи IPEYE. Как создаётся новый пользователь,
// решает реализация: делом сотруднику (TodoProvisioner) или через веб-ЛК
// (LKProvisioner). Остальная логика сервиса от этого не зависит: она ждёт
// появления логина в ЛК и сверяет права.
type Provisioner interface {
	// RequestUser просит создать псевдопользователя. Неидемпотентен: повтор
	// после неоднозначной ошибки создаст второе дело.
	RequestUser(ctx context.Context, r UserRequest) (RequestResult, error)
	// CompleteRequest закрывает запрос (дело) после выдачи доступа.
	CompleteRequest(ctx context.Context, dealID int64, ref string) error
	// SetPassword меняет пароль существующего псевдопользователя (идемпотентно).
	SetPassword(ctx context.Context, login, password string) error
	// DeleteUser удаляет псевдопользователя (отзыв доступа).
	DeleteUser(ctx context.Context, login string) error
}

// UserAdmin — изменения существующего псевдопользователя (реализация — ipeye.Client).
type UserAdmin interface {
	ChangePassword(ctx context.Context, login, password string) error
	DeletePseudoUser(ctx context.Context, login string) error
}

// TodoProvisioner — новый псевдопользователь создаётся сотрудником: сервис
// ставит ответственному по сделке дело в CRM по шаблону ipeye_create_task.txt.
// Пароль и удаление — через API IPEYE (Users).
type TodoProvisioner struct {
	CRM       CRMWriter
	Users     UserAdmin
	Templates *messages.Templates
	Deadline  time.Duration // срок дела от момента создания
	Now       func() time.Time
	// MaskLogin — подставить в текст дела маскированный логин (теневой режим:
	// текст попадает в лог).
	MaskLogin bool
}

const todoRefPrefix = "todo:"

// RequestUser ставит дело сотруднику: создать псевдопользователя или добавить права.
func (p TodoProvisioner) RequestUser(ctx context.Context, r UserRequest) (RequestResult, error) {
	login := r.Login
	if p.MaskLogin {
		login = MaskLogin(login)
	}
	task := messages.CreateTask{DealID: r.DealID, Login: login, Group: r.Group, Missing: r.Missing, ManualExtra: r.ManualExtra}
	render := p.Templates.RenderCreateTask
	if r.Kind == RequestFixRights {
		render = p.Templates.RenderFixRightsTask
	}
	title, text, err := render(task)
	if err != nil {
		return RequestResult{}, fmt.Errorf("%w: %v", ErrNotApplied, err)
	}
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	id, err := p.CRM.CreateTodo(ctx, Todo{
		DealID: r.DealID, ResponsibleID: r.ResponsibleID, Title: title, Description: text,
		Deadline: now().Add(p.Deadline),
	})
	if err != nil {
		return RequestResult{}, err
	}
	return RequestResult{Ref: todoRefPrefix + strconv.FormatInt(id, 10)}, nil
}

// CompleteRequest закрывает дела (ref — одна или несколько ссылок через запятую).
func (p TodoProvisioner) CompleteRequest(ctx context.Context, dealID int64, ref string) error {
	for _, one := range strings.Split(ref, ",") {
		if one = strings.TrimSpace(one); one == "" {
			continue
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(one, todoRefPrefix), 10, 64)
		if err != nil || !strings.HasPrefix(one, todoRefPrefix) {
			return fmt.Errorf("%w: неизвестная ссылка на запрос %q", ErrNotApplied, one)
		}
		if err := p.CRM.CompleteTodo(ctx, dealID, id); err != nil {
			return err
		}
	}
	return nil
}

// SetPassword меняет пароль через API IPEYE.
func (p TodoProvisioner) SetPassword(ctx context.Context, login, password string) error {
	return p.Users.ChangePassword(ctx, login, password)
}

// DeleteUser удаляет псевдопользователя через API IPEYE.
func (p TodoProvisioner) DeleteUser(ctx context.Context, login string) error {
	return p.Users.DeletePseudoUser(ctx, login)
}

// ShadowUsers — UserAdmin теневого режима: только лог.
type ShadowUsers struct{ Log *slog.Logger }

// ChangePassword пишет в лог смену пароля (пароль не выводится).
func (u ShadowUsers) ChangePassword(_ context.Context, login, _ string) error {
	u.Log.Info("shadow: IPEYE — сменить пароль псевдопользователя", "shadow", true, "login", MaskLogin(login))
	return nil
}

// DeletePseudoUser пишет в лог удаление.
func (u ShadowUsers) DeletePseudoUser(_ context.Context, login string) error {
	u.Log.Info("shadow: IPEYE — удалить псевдопользователя", "shadow", true, "login", MaskLogin(login))
	return nil
}

// Email — письмо жильцу через CRM (crm.activity.add, тип «письмо»).
type Email struct {
	DealID        int64
	ContactID     int64
	ResponsibleID int64  // ответственный по сделке — ответственный за письмо
	To            string // ПДн — не логировать
	Subject       string
	Body          string // содержит пароль — не логировать
}

// Todo — дело (универсальная активность) в сделке: crm.activity.todo.add.
type Todo struct {
	DealID        int64
	ResponsibleID int64 // 0 — ответственный по умолчанию (владелец вебхука)
	Title         string
	Description   string
	Deadline      time.Time
}

// CRMWriter — изменения в Битрикс24.
type CRMWriter interface {
	MoveStage(ctx context.Context, dealID int64, stageID string) error
	AddTimelineComment(ctx context.Context, dealID int64, text string) error
	SendEmail(ctx context.Context, m Email) error
	// CreateTodo ставит дело (crm.activity.todo.add) и возвращает его id.
	CreateTodo(ctx context.Context, t Todo) (int64, error)
	// CompleteTodo закрывает дело. В todo-API метода нет — crm.activity.update
	// с COMPLETED=Y (метод устаревший, замены нет; сверено 2026-10-26).
	CompleteTodo(ctx context.Context, dealID, todoID int64) error
}

// ShadowCRM только логирует намерение; к порталу не обращается.
type ShadowCRM struct{ Log *slog.Logger }

// MoveStage пишет в лог перевод стадии.
func (c ShadowCRM) MoveStage(_ context.Context, dealID int64, stageID string) error {
	c.Log.Info("shadow: CRM — перевести сделку на стадию", "shadow", true, "deal", dealID, "stage", stageID)
	return nil
}

// AddTimelineComment пишет в лог комментарий. Текст строится из кодов причин
// и шаблонов; логины в теневом режиме маскированы — ПДн в нём нет.
func (c ShadowCRM) AddTimelineComment(_ context.Context, dealID int64, text string) error {
	c.Log.Info("shadow: CRM — комментарий в таймлайн сделки", "shadow", true, "deal", dealID, "text", text)
	return nil
}

// SendEmail пишет в лог письмо. В теневом режиме тело отрендерено с
// заглушками вместо логина и пароля; адрес не выводится.
func (c ShadowCRM) SendEmail(_ context.Context, m Email) error {
	c.Log.Info("shadow: CRM — письмо жильцу (crm.activity.add)", "shadow", true, "deal", m.DealID,
		"contact", m.ContactID, "to", MaskEmail(m.To), "subject", m.Subject, "body", m.Body)
	return nil
}

// CreateTodo пишет в лог дело (логин в тексте уже маскирован) и возвращает id 0.
func (c ShadowCRM) CreateTodo(_ context.Context, t Todo) (int64, error) {
	c.Log.Info("shadow: CRM — дело ответственному (crm.activity.todo.add)", "shadow", true, "deal", t.DealID,
		"responsible", t.ResponsibleID, "deadline", t.Deadline.Format(time.RFC3339), "title", t.Title, "text", t.Description)
	return 0, nil
}

// CompleteTodo пишет в лог закрытие дела.
func (c ShadowCRM) CompleteTodo(_ context.Context, dealID, todoID int64) error {
	c.Log.Info("shadow: CRM — закрыть дело (crm.activity.update COMPLETED=Y)", "shadow", true, "deal", dealID, "todo", todoID)
	return nil
}

// MaskLogin — логин для логов (см. ipeye.MaskLogin).
func MaskLogin(login string) string { return ipeye.MaskLogin(login) }

// MaskEmail — адрес для логов: «i***@***».
func MaskEmail(email string) string {
	email = strings.TrimSpace(email)
	if email == "" {
		return "—"
	}
	r := []rune(email)
	return string(r[0]) + "***@***"
}
