package main

import (
	"context"
	"errors"
	"strings"

	"bitrix-auto/services/video-access/internal/domain/bitrix"
)

// peopleCache кэширует ответственных и контакты, чтобы не запрашивать их повторно.
type peopleCache struct {
	a          *cli
	users      map[int64]bitrix.User
	contacts   map[int64]bitrix.Contact
	usersOff   bool // нет права user — больше не пытаемся
	userFailed map[int64]bool
}

func newPeopleCache(a *cli) *peopleCache {
	return &peopleCache{a: a, users: map[int64]bitrix.User{}, contacts: map[int64]bitrix.Contact{}, userFailed: map[int64]bool{}}
}

func (p *peopleCache) user(ctx context.Context, id int64) (bitrix.User, bool) {
	if u, ok := p.users[id]; ok {
		return u, true
	}
	if p.usersOff || p.userFailed[id] {
		return bitrix.User{}, false
	}
	u, err := p.a.client.GetUser(ctx, id)
	if err != nil {
		if errors.Is(err, bitrix.ErrInsufficientScope) {
			p.usersOff = true
			p.a.log.Warn("имена ответственных не получены: у вебхука нет права user (или user_brief)")
		} else {
			p.userFailed[id] = true
			p.a.log.Warn("ответственный не получен", "id", id, "err", err.Error())
		}
		return bitrix.User{}, false
	}
	p.users[id] = u
	return u, true
}

func (p *peopleCache) contact(ctx context.Context, id int64) (bitrix.Contact, error) {
	if c, ok := p.contacts[id]; ok {
		return c, nil
	}
	c, err := p.a.client.GetContact(ctx, id)
	if err != nil {
		return bitrix.Contact{}, err
	}
	p.contacts[id] = c
	return c, nil
}

// orDash — «—» вместо пустой строки.
func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}
