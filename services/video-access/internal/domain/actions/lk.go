package actions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"bitrix-auto/services/video-access/internal/domain/ipeye"
)

// LKAdmin — создание псевдопользователей и выдача прав через веб-ЛК IPEYE
// (реализация — ipeye.LK; в API этих методов нет).
type LKAdmin interface {
	CreateUser(ctx context.Context, u ipeye.NewUser) (int64, error)
	GrantWatch(ctx context.Context, login string, devcodes []string) error
}

// LKProvisioner — новый псевдопользователь создаётся, а недостающие права
// выдаются сервисом через веб-ЛК (права «эфир и архив», без специальных прав).
// Что сервис сам не делает, уходит сотруднику делом через Fallback:
//   - дом с камерами подъезда и этажа (manual_extra) — их выбирает сотрудник;
//   - лишние камеры или права администратора (Unfixable) — их сервис не снимает;
//   - логин, который ЛК не примет или который занят в другом кабинете IPEYE;
//   - пользователь со специальными правами (это не жилец — сервис его не меняет).
//
// Пароль, закрытие дел и удаление — как у Fallback (API IPEYE и CRM).
type LKProvisioner struct {
	LK       LKAdmin
	Fallback TodoProvisioner
	// NewPassword — первоначальный пароль (ЛК без него не создаёт пользователя);
	// жильцу уходит пароль, который сервис ставит следующим шагом через API.
	NewPassword func() (string, error)
	// Shadow — теневой режим: в ЛК ничего не меняется, только лог; заявка ждёт,
	// как после дела сотруднику.
	Shadow bool
	Log    *slog.Logger
}

// RequestUser создаёт псевдопользователя или выдаёт ему права через веб-ЛК;
// RequestResult.Created — сделано, можно сразу сверять права.
func (p LKProvisioner) RequestUser(ctx context.Context, r UserRequest) (RequestResult, error) {
	log := p.Log.With("deal", r.DealID, "login", MaskLogin(r.Login), "kind", string(r.Kind))
	if why := p.manualReason(r); why != "" {
		log.Info("IPEYE: веб-ЛК — не автоматически, дело сотруднику", "why", why)
		return p.Fallback.RequestUser(ctx, r)
	}
	if p.Shadow {
		log.Info("shadow: IPEYE веб-ЛК — "+map[RequestKind]string{RequestCreate: "создать псевдопользователя", RequestFixRights: "выдать права"}[r.Kind]+
			" (эфир и архив, без специальных прав)", "shadow", true, "cameras", len(r.Cameras))
		return RequestResult{}, nil
	}
	var err error
	switch r.Kind {
	case RequestCreate:
		var pw string
		if pw, err = p.NewPassword(); err != nil {
			return RequestResult{}, fmt.Errorf("%w: пароль: %v", ErrNotApplied, err)
		}
		_, err = p.LK.CreateUser(ctx, ipeye.NewUser{Login: r.Login, Password: pw, Devcodes: r.Cameras,
			Comment: fmt.Sprintf("ipeye-access: сделка %d", r.DealID)})
	case RequestFixRights:
		err = p.LK.GrantWatch(ctx, r.Login, r.Cameras)
	default:
		return RequestResult{}, fmt.Errorf("%w: неизвестный запрос %q", ErrNotApplied, r.Kind)
	}
	switch {
	case err == nil:
		return RequestResult{Created: true}, nil
	case errors.Is(err, ipeye.ErrLoginTaken), errors.Is(err, ipeye.ErrSpecialAccess) && ipeye.IsNotApplied(err):
		log.Warn("IPEYE: веб-ЛК не выполнил — дело сотруднику", "err", err.Error())
		return p.Fallback.RequestUser(ctx, r)
	case ipeye.IsNotApplied(err):
		return RequestResult{}, fmt.Errorf("%w: %v", ErrNotApplied, err)
	}
	return RequestResult{}, err
}

// manualReason — почему запрос не выполняется автоматически ("" — выполняется).
func (p LKProvisioner) manualReason(r UserRequest) string {
	switch {
	case r.ManualExtra:
		return "камеры подъезда и этажа выбирает сотрудник (manual_extra)"
	case r.Unfixable:
		return "в правах лишние камеры или права администратора"
	case len(r.Cameras) == 0:
		return "нет камер для выдачи"
	case r.Kind == RequestCreate && !ipeye.ValidLKLogin(strings.TrimSpace(r.Login)):
		return "логин не подходит ЛК (3–30 латинских букв, цифр, «_», «-»)"
	}
	return ""
}

// CompleteRequest закрывает дела сотруднику, если они были.
func (p LKProvisioner) CompleteRequest(ctx context.Context, dealID int64, ref string) error {
	return p.Fallback.CompleteRequest(ctx, dealID, ref)
}

// SetPassword меняет пароль через API IPEYE.
func (p LKProvisioner) SetPassword(ctx context.Context, login, password string) error {
	return p.Fallback.SetPassword(ctx, login, password)
}

// DeleteUser удаляет псевдопользователя через API IPEYE.
func (p LKProvisioner) DeleteUser(ctx context.Context, login string) error {
	return p.Fallback.DeleteUser(ctx, login)
}
