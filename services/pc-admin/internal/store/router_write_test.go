package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

const (
	wrFinger = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	wrPw     = "pw-example-write"
)

func TestRouterWrite_ReadOnlyDefaultAndPatch(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.50", 22), wrPw)
	r, err := s.GetRouter(ctx, "r1")
	if err != nil || !r.ReadOnly || r.Access != nil {
		t.Fatalf("новый роутер: read_only=%v access=%v, %v", r.ReadOnly, r.Access, err)
	}
	off := false
	upd, err := s.UpdateRouter(ctx, "r1", domain.RouterPatch{ReadOnly: &off}, t0, routerRec(domain.ActionRouterUpdate))
	if err != nil || upd.ReadOnly {
		t.Fatalf("снятие read_only: %v %v", upd.ReadOnly, err)
	}
	on := true
	upd, err = s.UpdateRouter(ctx, "r1", domain.RouterPatch{ReadOnly: &on}, t0, routerRec(domain.ActionRouterUpdate))
	if err != nil || !upd.ReadOnly {
		t.Fatalf("возврат read_only: %v %v", upd.ReadOnly, err)
	}
}

func TestRouterWrite_SaveAccessAndRestrict(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.51", 22), wrPw)
	acc := domain.RouterAccess{Username: domain.AccessUser, KeyType: "ed25519", Fingerprint: wrFinger, InstalledAt: t0}

	// Пароль сохраняется, пока стирание не запрошено.
	r, err := s.SaveRouterAccess(ctx, "r1", acc, false, t0, routerRec(domain.ActionRouterInstallAccess))
	if err != nil || r.Access == nil || !r.PasswordSet || r.Access.RestrictState != domain.RestrictNone || r.Access.Fingerprint != wrFinger {
		t.Fatalf("доступ без стирания: %+v %v", r, err)
	}
	// Повторная запись заменяет доступ и сбрасывает ограничение.
	until := t0.Add(5 * time.Minute)
	if r, err = s.SetRouterRestrict(ctx, "r1", domain.RestrictPending, &until, t0, routerRec(domain.ActionRouterRestrictSSH)); err != nil ||
		r.Access.RestrictState != domain.RestrictPending || r.Access.RestrictUntil == nil || !r.Access.RestrictUntil.Equal(until) {
		t.Fatalf("ограничение pending: %+v %v", r.Access, err)
	}
	if r, err = s.SetRouterRestrict(ctx, "r1", domain.RestrictConfirmed, nil, t0, routerRec(domain.ActionRouterRestrictConfirm)); err != nil ||
		r.Access.RestrictState != domain.RestrictConfirmed || r.Access.RestrictUntil != nil {
		t.Fatalf("ограничение confirmed: %+v %v", r.Access, err)
	}
	if r, err = s.SaveRouterAccess(ctx, "r1", acc, true, t0, routerRec(domain.ActionRouterInstallAccess)); err != nil ||
		r.PasswordSet || r.Access.RestrictState != domain.RestrictNone {
		t.Fatalf("доступ со стиранием пароля: %+v %v", r, err)
	}
	if _, ok := rawRouterPassword(t, s, "r1"); ok {
		t.Fatal("пароль администратора остался в базе после стирания")
	}

	// Новые учётные данные возвращают вход по паролю: доступ по ключу снимается.
	pw := domain.Secret(wrPw)
	if r, err = s.SetRouterCredentials(ctx, "r1", nil, &pw, t0, routerRec(domain.ActionRouterCredentials)); err != nil || r.Access != nil {
		t.Fatalf("после смены учётных данных: %+v %v", r.Access, err)
	}
	if _, err = s.SetRouterRestrict(ctx, "r1", domain.RestrictPending, &until, t0, routerRec(domain.ActionRouterRestrictSSH)); !errors.Is(err, ErrNoRouterAccess) {
		t.Fatalf("ограничение без доступа: %v", err)
	}
	if _, err = s.SetRouterRestrict(ctx, "nope", domain.RestrictPending, &until, t0, routerRec(domain.ActionRouterRestrictSSH)); !errors.Is(err, ErrRouterNotFound) {
		t.Fatalf("ограничение у несуществующего роутера: %v", err)
	}
	if _, err = s.SaveRouterAccess(ctx, "nope", acc, false, t0, routerRec(domain.ActionRouterInstallAccess)); !errors.Is(err, ErrRouterNotFound) {
		t.Fatalf("доступ у несуществующего роутера: %v", err)
	}
}

func TestRouterWrite_AccessTableConstraintsAndCascade(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.52", 22), wrPw)
	now := formatTime(t0)
	for name, args := range map[string][]any{
		"неизвестный тип ключа":   {"r1", "pcadmin", "dsa", wrFinger, now, "none"},
		"неизвестное ограничение": {"r1", "pcadmin", "rsa", wrFinger, now, "forever"},
		"роутера нет":             {"ghost", "pcadmin", "rsa", wrFinger, now, "none"},
	} {
		if _, err := s.db.Exec(`INSERT INTO router_access (router_id, username, key_type, fingerprint, installed_at, restrict_state)
			VALUES (?, ?, ?, ?, ?, ?)`, args...); err == nil {
			t.Errorf("%s: строка принята", name)
		}
	}
	acc := domain.RouterAccess{Username: domain.AccessUser, KeyType: "rsa", Fingerprint: wrFinger, InstalledAt: t0}
	if _, err := s.SaveRouterAccess(ctx, "r1", acc, false, t0, routerRec(domain.ActionRouterInstallAccess)); err != nil {
		t.Fatal(err)
	}
	// Удаление роутера удаляет и сведения о доступе.
	if err := s.DeleteRouter(ctx, "r1", t0, routerRec(domain.ActionRouterDelete)); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM router_access").Scan(&n); err != nil || n != 0 {
		t.Fatalf("строк доступа после удаления роутера: %d %v", n, err)
	}
}
