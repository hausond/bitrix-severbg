package ipeyegw

import (
	"context"
	"net/http"

	igw "bitrix-auto/clients/go/ipeye-gateway"

	"bitrix-auto/services/video-access/internal/domain/ipeye"
)

// PseudoUser — псевдопользователь с группой и специальными правами (для
// диагностики: testdeals check). Логин — ПДн, кроме тестовых.
type PseudoUser struct {
	ID          int64
	Login       string
	UserGroupID int64
	Special     ipeye.SpecialAccess
	Cameras     map[string]ipeye.Rights
}

// GetPseudoUser читает псевдопользователя по логину; нет такого —
// ipeye.ErrUserNotFound.
func (c *Client) GetPseudoUser(ctx context.Context, login string) (PseudoUser, error) {
	var a igw.PseudoUserAccess
	err := c.read(ctx, "GET /v1/pseudo-users/{login}", func(ctx context.Context) (*http.Response, error) {
		return c.api.GetPseudoUser(ctx, login, &igw.GetPseudoUserParams{})
	}, &a)
	if err != nil {
		return PseudoUser{}, err
	}
	u := PseudoUser{ID: a.PseudoUserId, Login: a.Login, UserGroupID: a.UserGroupId, Special: fromSpecial(a.Special),
		Cameras: make(map[string]ipeye.Rights, len(a.Cameras))}
	for _, cr := range a.Cameras {
		u.Cameras[cr.Devcode] = fromRights(cr.Rights)
	}
	return u, nil
}
