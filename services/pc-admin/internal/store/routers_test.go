package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/secretbox"
)

const (
	rtPwOne = "pw-example-router-1"
	rtPwTwo = "pw-example-router-2"
)

func secretPtr(s string) *domain.Secret { v := domain.Secret(s); return &v }

func routerRec(action string) domain.AuditRecord {
	return domain.AuditRecord{Actor: "tester", Caller: "test", RequestID: "req-example", Action: action, Result: domain.ResultOK}
}

func newRouter(id, host string, port int) domain.Router {
	return domain.Router{ID: id, Name: "Объект example " + id, Host: host, Port: port, Username: "admin-example", CreatedAt: t0, UpdatedAt: t0}
}

func mustCreateRouter(t *testing.T, s *Store, r domain.Router, pw string) {
	t.Helper()
	if err := s.CreateRouter(context.Background(), r, domain.Secret(pw), routerRec(domain.ActionRouterCreate)); err != nil {
		t.Fatal(err)
	}
}

func rawRouterPassword(t *testing.T, s *Store, id string) (string, bool) {
	t.Helper()
	var v sql.NullString
	if err := s.db.QueryRow("SELECT password_enc FROM routers WHERE id = ?", id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v.String, v.Valid
}

func TestRouterPasswordEncryptedAtRest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pc-admin.db")
	s := openAt(t, path, testBox(t))
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	raw, valid := rawRouterPassword(t, s, "r1")
	if !valid || !strings.HasPrefix(raw, secretbox.Prefix) || strings.Contains(raw, rtPwOne) {
		t.Fatalf("в базе: %q", raw)
	}
	r, err := s.GetRouter(context.Background(), "r1")
	if err != nil || !r.PasswordSet || r.State != domain.RouterUnchecked || r.CredentialsUpdatedAt == nil {
		t.Fatalf("роутер: %+v %v", r, err)
	}
	// Расшифровка — только отдельным вызовом.
	pw, err := s.RouterPassword(context.Background(), "r1")
	if err != nil || pw.Reveal() != rtPwOne {
		t.Fatalf("расшифровка: %v", err)
	}
	// Пароля нет ни в одном файле базы (основной и журнал WAL).
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{path, path + "-wal"} {
		data, err := os.ReadFile(f)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), rtPwOne) {
			t.Fatalf("пароль роутера открытым текстом в файле %s", filepath.Base(f))
		}
	}
}

func TestRouterPasswordKeyHandling(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pc-admin.db")
	s := openAt(t, path, testBox(t))
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	_ = s.Close()

	// Другой ключ: расшифровать нельзя.
	otherKey := make([]byte, secretbox.KeySize)
	otherKey[0] = 7
	other, _ := secretbox.New(otherKey)
	so := openAt(t, path, other)
	if _, err := so.RouterPassword(ctx, "r1"); !errors.Is(err, secretbox.ErrInvalid) {
		t.Fatalf("другой ключ: %v", err)
	}
	// Без ключа: ErrSecretsDisabled при чтении и при записи годного пароля; запись «не пароля» возможна.
	_ = so.Close()
	sn := openAt(t, path, nil)
	if _, err := sn.RouterPassword(ctx, "r1"); !errors.Is(err, ErrSecretsDisabled) {
		t.Fatalf("без ключа, чтение: %v", err)
	}
	err := sn.CreateRouter(ctx, newRouter("r2", "203.0.113.2", 22), domain.Secret(rtPwTwo), routerRec(domain.ActionRouterCreate))
	if !errors.Is(err, ErrSecretsDisabled) {
		t.Fatalf("без ключа, запись: %v", err)
	}
	if _, err := sn.GetRouter(ctx, "r2"); !errors.Is(err, ErrRouterNotFound) {
		t.Fatal("роутер создан, хотя пароль сохранить нельзя")
	}
	if err := sn.CreateRouter(ctx, newRouter("r3", "203.0.113.3", 22), "", routerRec(domain.ActionRouterCreate)); err != nil {
		t.Fatalf("без пароля ключ не нужен: %v", err)
	}
	// Роутер без пароля.
	if pw, err := sn.RouterPassword(ctx, "r3"); err != nil || pw != "" {
		t.Fatalf("роутер без пароля: пароль должен быть пустым без ошибки, получено %v", err)
	}
}

func TestRouterShortPasswordNotStored(t *testing.T) {
	s := open(t)
	for i, pw := range []string{"", "a", "abc"} {
		id := fmt.Sprintf("r%d", i)
		mustCreateRouter(t, s, newRouter(id, fmt.Sprintf("203.0.113.%d", i+1), 22), pw)
		r, _ := s.GetRouter(context.Background(), id)
		if _, valid := rawRouterPassword(t, s, id); valid || r.State != domain.RouterNoPass || r.PasswordSet || r.CredentialsUpdatedAt != nil {
			t.Fatalf("пароль %q: %+v", pw, r)
		}
	}
}

func TestRouterDuplicateHostPort(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	err := s.CreateRouter(ctx, newRouter("r2", "203.0.113.1", 22), "", routerRec(domain.ActionRouterCreate))
	if !errors.Is(err, ErrRouterDuplicate) {
		t.Fatalf("дубль: %v", err)
	}
	// Тот же адрес на другом порту — отдельный роутер.
	mustCreateRouter(t, s, newRouter("r3", "203.0.113.1", 2222), "")
	// Правка в занятую пару — тоже дубль.
	port := 2222
	p := domain.RouterPatch{Port: &port}
	if _, err := s.UpdateRouter(ctx, "r1", p, t0, routerRec(domain.ActionRouterUpdate)); !errors.Is(err, ErrRouterDuplicate) {
		t.Fatalf("правка в занятую пару: %v", err)
	}
}

func TestRouterListFilterAndPaging(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	for i, name := range []string{"Школа example", "Больница example", "Школа-2 example", "Склад example"} {
		r := newRouter(fmt.Sprintf("r%d", i+1), fmt.Sprintf("203.0.113.%d", i+1), 22)
		r.Name = name
		mustCreateRouter(t, s, r, "")
	}
	if _, err := s.SetRouterCredentials(ctx, "r2", nil, secretPtr(rtPwOne), t0, routerRec(domain.ActionRouterCredentials)); err != nil {
		t.Fatal(err)
	}
	ids := func(f RouterFilter) string {
		items, err := s.ListRouters(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range items {
			out = append(out, r.ID)
		}
		return strings.Join(out, ",")
	}
	for name, tc := range map[string]struct {
		f    RouterFilter
		want string
	}{
		"все":                {RouterFilter{Limit: 10}, "r1,r2,r3,r4"},
		"лимит":              {RouterFilter{Limit: 2}, "r1,r2"},
		"после курсора":      {RouterFilter{AfterID: "r2", Limit: 10}, "r3,r4"},
		"состояние":          {RouterFilter{State: domain.RouterUnchecked, Limit: 10}, "r2"},
		"no_password":        {RouterFilter{State: domain.RouterNoPass, Limit: 10}, "r1,r3,r4"},
		"поиск без регистра": {RouterFilter{Query: "ШКОЛА", Limit: 10}, "r1,r3"},
		"поиск по адресу":    {RouterFilter{Query: "113.4", Limit: 10}, "r4"},
		"поиск и состояние":  {RouterFilter{Query: "школа", State: domain.RouterNoPass, Limit: 10}, "r1,r3"},
		"ничего":             {RouterFilter{Query: "нет такого", Limit: 10}, ""},
	} {
		if got := ids(tc.f); got != tc.want {
			t.Errorf("%s: %q, ожидалось %q", name, got, tc.want)
		}
	}
}

func TestRouterUpdateHostClearsFingerprints(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	fp := "SHA256:" + strings.Repeat("A", 43)
	other := "SHA256:" + strings.Repeat("B", 43)
	out := domain.RouterCheckOutcome{OK: true, Authenticated: true, Fingerprint: fp, Identity: "x"}
	if _, err := s.SaveRouterCheck(ctx, "r1", out, t0, routerRec(domain.ActionRouterCheck)); err != nil {
		t.Fatal(err)
	}
	bad := domain.RouterCheckOutcome{ErrorCode: domain.RouterErrHostKeyMismatch, Fingerprint: other}
	r, err := s.SaveRouterCheck(ctx, "r1", bad, t0, routerRec(domain.ActionRouterCheck))
	if err != nil || r.State != domain.RouterPaused || r.HostKeyPending != other {
		t.Fatalf("после несовпадения: %+v %v", r, err)
	}
	// Название меняется без последствий для отпечатка и паузы.
	name := "Новое название"
	if r, err = s.UpdateRouter(ctx, "r1", domain.RouterPatch{Name: &name}, t0, routerRec(domain.ActionRouterUpdate)); err != nil ||
		r.Name != name || r.State != domain.RouterPaused || r.HostKeyFingerprint != fp {
		t.Fatalf("после смены названия: %+v %v", r, err)
	}
	// Смена адреса — другой хост: отпечатки забываются, пауза host_key_mismatch снимается.
	host := "203.0.113.50"
	r, err = s.UpdateRouter(ctx, "r1", domain.RouterPatch{Host: &host}, t0, routerRec(domain.ActionRouterUpdate))
	if err != nil || r.Host != host || r.HostKeyFingerprint != "" || r.HostKeyPending != "" || r.State == domain.RouterPaused {
		t.Fatalf("после смены адреса: %+v %v", r, err)
	}
}

func TestRouterAuthPauseSurvivesHostChange(t *testing.T) {
	// Пауза из-за неверного пароля при смене адреса не снимается: пароль тот же, и на новом адресе он тоже неверен.
	ctx := context.Background()
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	bad := domain.RouterCheckOutcome{ErrorCode: domain.RouterErrAuthFailed}
	if _, err := s.SaveRouterCheck(ctx, "r1", bad, t0, routerRec(domain.ActionRouterCheck)); err != nil {
		t.Fatal(err)
	}
	host := "203.0.113.60"
	r, err := s.UpdateRouter(ctx, "r1", domain.RouterPatch{Host: &host}, t0, routerRec(domain.ActionRouterUpdate))
	if err != nil || r.State != domain.RouterPaused || r.PausedReason != domain.RouterPauseAuthFailed {
		t.Fatalf("пауза auth_failed после смены адреса: %+v %v", r, err)
	}
}

func TestRouterCredentials(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	rawBefore, _ := rawRouterPassword(t, s, "r1")

	// Только логин: пароль и состояние не меняются.
	user := "user-example"
	r, err := s.SetRouterCredentials(ctx, "r1", &user, nil, t0.Add(time.Hour), routerRec(domain.ActionRouterCredentials))
	if err != nil || r.Username != user || !r.PasswordSet || r.State != domain.RouterUnchecked {
		t.Fatalf("только логин: %+v %v", r, err)
	}
	if raw, _ := rawRouterPassword(t, s, "r1"); raw != rawBefore {
		t.Fatal("смена только логина изменила пароль")
	}
	if pw, err := s.RouterPassword(ctx, "r1"); err != nil || pw.Reveal() != rtPwOne {
		t.Fatalf("пароль после смены логина: %v", err)
	}
	// Пустой пароль «стирает» старый: роутер без пароля.
	r, err = s.SetRouterCredentials(ctx, "r1", nil, secretPtr(""), t0.Add(time.Hour), routerRec(domain.ActionRouterCredentials))
	if err != nil || r.State != domain.RouterNoPass || r.PasswordSet {
		t.Fatalf("после очистки: %+v %v", r, err)
	}
	if _, valid := rawRouterPassword(t, s, "r1"); valid {
		t.Fatal("пароль остался в базе")
	}
	// Новый пароль: шифртекст другой (nonce свой), состояние unchecked, время учётных данных обновлено.
	r, err = s.SetRouterCredentials(ctx, "r1", nil, secretPtr(rtPwTwo), t0.Add(2*time.Hour), routerRec(domain.ActionRouterCredentials))
	if err != nil || r.State != domain.RouterUnchecked || !r.PasswordSet || r.CredentialsUpdatedAt == nil || !r.CredentialsUpdatedAt.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("после нового пароля: %+v %v", r, err)
	}
	rawAfter, _ := rawRouterPassword(t, s, "r1")
	if rawAfter == rawBefore || strings.Contains(rawAfter, rtPwTwo) {
		t.Fatalf("шифртекст: %q", rawAfter)
	}
	if r.Username != user {
		t.Fatalf("логин не сохранился: %q", r.Username)
	}
	// Неизвестный роутер.
	if _, err := s.SetRouterCredentials(ctx, "нет", nil, secretPtr(rtPwOne), t0, routerRec(domain.ActionRouterCredentials)); !errors.Is(err, ErrRouterNotFound) {
		t.Fatalf("неизвестный роутер: %v", err)
	}
}

func TestRouterDeleteKeepsAudit(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	if err := s.DeleteRouter(ctx, "r1", t0, routerRec(domain.ActionRouterDelete)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetRouter(ctx, "r1"); !errors.Is(err, ErrRouterNotFound) {
		t.Fatalf("после удаления: %v", err)
	}
	if err := s.DeleteRouter(ctx, "r1", t0, routerRec(domain.ActionRouterDelete)); !errors.Is(err, ErrRouterNotFound) {
		t.Fatalf("повторное удаление: %v", err)
	}
	items, err := s.ListAudit(ctx, AuditFilter{MachineID: "r1", Limit: 10})
	if err != nil || len(items) != 2 {
		t.Fatalf("аудит: %d записей, %v", len(items), err)
	}
	if items[0].Action != domain.ActionRouterDelete || items[1].Action != domain.ActionRouterCreate {
		t.Fatalf("аудит: %+v", items)
	}
	// Адрес освободился.
	mustCreateRouter(t, s, newRouter("r2", "203.0.113.1", 22), "")
}

func TestRouterAuditNeverHasSecrets(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	r := newRouter("r1", "203.0.113.1", 22)
	mustCreateRouter(t, s, r, rtPwOne)
	if _, err := s.SetRouterCredentials(ctx, "r1", nil, secretPtr(rtPwTwo), t0, routerRec(domain.ActionRouterCredentials)); err != nil {
		t.Fatal(err)
	}
	items, _ := s.ListAudit(ctx, AuditFilter{MachineID: "r1", Limit: 10})
	for _, it := range items {
		text := fmt.Sprintf("%+v", it)
		for _, leak := range []string{rtPwOne, rtPwTwo, r.Host, r.Name, r.Username} {
			if strings.Contains(text, leak) {
				t.Errorf("в аудите есть %q: %s", leak, text)
			}
		}
	}
}

func TestSaveRouterCheckTransitions(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	fp := "SHA256:" + strings.Repeat("A", 43)
	up := int64(3600)
	ok := domain.RouterCheckOutcome{OK: true, Authenticated: true, Fingerprint: fp, Identity: "id", BoardName: "hEX", Model: "RB750Gr3",
		ROSVersion: "7.14", UptimeSeconds: &up}
	r, err := s.SaveRouterCheck(ctx, "r1", ok, t0, routerRec(domain.ActionRouterCheck))
	if err != nil || r.State != domain.RouterOK || r.LastOKAt == nil || r.HostKeyFingerprint != fp || r.UptimeSeconds == nil || *r.UptimeSeconds != 3600 ||
		r.Identity != "id" || r.LastErrorCode != "" {
		t.Fatalf("успех: %+v %v", r, err)
	}
	// Отказ связи: unreachable, прежние сведения (identity, версия) остаются как «последние известные».
	unreach := domain.RouterCheckOutcome{ErrorCode: domain.RouterErrRefused}
	r, err = s.SaveRouterCheck(ctx, "r1", unreach, t0.Add(time.Minute), routerRec(domain.ActionRouterCheck))
	if err != nil || r.State != domain.RouterUnreachable || r.LastErrorCode != domain.RouterErrRefused || r.Identity != "id" || r.LastOKAt == nil {
		t.Fatalf("недоступен: %+v %v", r, err)
	}
	// Рукопожатие: безопасное объяснение сохраняется только для handshake.
	hs := domain.RouterCheckOutcome{ErrorCode: domain.RouterErrHandshake, ErrorDetail: "no common algorithm"}
	r, _ = s.SaveRouterCheck(ctx, "r1", hs, t0.Add(2*time.Minute), routerRec(domain.ActionRouterCheck))
	if r.LastErrorDetail != "no common algorithm" {
		t.Fatalf("detail: %q", r.LastErrorDetail)
	}
	r, _ = s.SaveRouterCheck(ctx, "r1", unreach, t0.Add(3*time.Minute), routerRec(domain.ActionRouterCheck))
	if r.LastErrorDetail != "" {
		t.Fatalf("detail остался после другой ошибки: %q", r.LastErrorDetail)
	}
	// Успех стирает ошибку.
	r, _ = s.SaveRouterCheck(ctx, "r1", ok, t0.Add(4*time.Minute), routerRec(domain.ActionRouterCheck))
	if r.State != domain.RouterOK || r.LastErrorCode != "" || r.LastErrorDetail != "" {
		t.Fatalf("после успеха: %+v", r)
	}
	// Роутер, удалённый во время проверки.
	if _, err := s.SaveRouterCheck(ctx, "нет", ok, t0, routerRec(domain.ActionRouterCheck)); !errors.Is(err, ErrRouterNotFound) {
		t.Fatalf("неизвестный: %v", err)
	}
}

func TestSaveRouterCheckDoesNotPinWithoutLogin(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	fp := "SHA256:" + strings.Repeat("A", 43)
	// Отказ входа и таймаут команд не запоминают отпечаток: пока вход не удался, ключу доверять нельзя.
	for _, out := range []domain.RouterCheckOutcome{
		{ErrorCode: domain.RouterErrAuthFailed, Fingerprint: fp},
		{ErrorCode: domain.RouterErrRefused, Fingerprint: fp},
		{ErrorCode: domain.RouterErrHandshake, Fingerprint: fp},
	} {
		if r, err := s.SaveRouterCheck(ctx, "r1", out, t0, routerRec(domain.ActionRouterCheck)); err != nil || r.HostKeyFingerprint != "" {
			t.Fatalf("%s: отпечаток запомнен: %+v %v", out.ErrorCode, r, err)
		}
		// Пауза от неверного пароля снимается, чтобы проверить следующий случай.
		_, _ = s.db.Exec("UPDATE routers SET state = 'unchecked', paused_reason = NULL WHERE id = 'r1'")
	}
	// Вход удался, но команда не выполнилась — отпечаток запоминается (ключ роутера уже подтверждён паролем).
	out := domain.RouterCheckOutcome{ErrorCode: domain.RouterErrCommandFailed, Authenticated: true, Fingerprint: fp}
	if r, err := s.SaveRouterCheck(ctx, "r1", out, t0, routerRec(domain.ActionRouterCheck)); err != nil || r.HostKeyFingerprint != fp {
		t.Fatalf("после успешного входа: %+v %v", r, err)
	}
}

// --- импорт ---

func importRow(line int, host string, port int, pw string) domain.RouterImportRow {
	return domain.RouterImportRow{Line: line, Name: fmt.Sprintf("Объект example %d", line), Host: host, Port: port, Password: domain.Secret(pw)}
}

func idGen() func() string {
	n := 0
	return func() string { n++; return fmt.Sprintf("imp%03d", n) }
}

func TestImportRoutersDryRunWritesNothing(t *testing.T) {
	ctx := context.Background()
	// Без ключа шифрования: пробный прогон допустим.
	s := openAt(t, filepath.Join(t.TempDir(), "pc-admin.db"), nil)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), "")
	rows := []domain.RouterImportRow{importRow(2, "203.0.113.1", 22, rtPwOne), importRow(3, "203.0.113.2", 22, rtPwOne), importRow(4, "203.0.113.3", 22, "")}
	calls := 0
	out, err := s.ImportRouters(ctx, rows, "admin", true, false, t0, idGen(), func(domain.RouterImportOutcome) domain.AuditRecord {
		calls++
		return routerRec(domain.ActionRouterImport)
	})
	if err != nil || out.Created != 2 || out.Skipped != 1 || out.Updated != 0 {
		t.Fatalf("пробный прогон: %+v %v", out, err)
	}
	if calls != 0 {
		t.Fatal("аудит записан при пробном прогоне")
	}
	items, _ := s.ListRouters(ctx, RouterFilter{Limit: 10})
	if len(items) != 1 {
		t.Fatalf("после пробного прогона в реестре %d роутеров", len(items))
	}
	var audits int
	_ = s.db.QueryRow("SELECT count(*) FROM audit_log WHERE action = ?", domain.ActionRouterImport).Scan(&audits)
	if audits != 0 {
		t.Fatalf("записей аудита импорта %d", audits)
	}
}

func TestImportRoutersCreateSkipUpdate(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	rawOld, _ := rawRouterPassword(t, s, "r1")
	rows := []domain.RouterImportRow{
		importRow(2, "203.0.113.1", 22, rtPwTwo), // существует
		importRow(3, "203.0.113.2", 22, rtPwTwo), // новый с паролем
		importRow(4, "203.0.113.3", 22, "ab"),    // новый, заглушка
		importRow(5, "203.0.113.4", 2200, ""),    // новый без пароля
	}
	rows[3].Username = "user-example"
	var audit domain.RouterImportOutcome
	mk := func(o domain.RouterImportOutcome) domain.AuditRecord {
		audit = o
		return routerRec(domain.ActionRouterImport)
	}

	ids := idGen()
	out, err := s.ImportRouters(ctx, rows, "admin", false, false, t0, ids, mk)
	if err != nil || out.Created != 3 || out.Skipped != 1 || out.Updated != 0 || audit.Created != out.Created || audit.Skipped != out.Skipped || audit.Updated != out.Updated {
		t.Fatalf("импорт: %+v %v", out, err)
	}
	// Существующий роутер не тронут: пароль прежний.
	if raw, _ := rawRouterPassword(t, s, "r1"); raw != rawOld {
		t.Fatal("существующий роутер изменён без update")
	}
	got := map[string]domain.Router{}
	items, _ := s.ListRouters(ctx, RouterFilter{Limit: 10})
	for _, r := range items {
		got[fmt.Sprintf("%s:%d", r.Host, r.Port)] = r
	}
	if len(got) != 4 {
		t.Fatalf("в реестре %d роутеров", len(got))
	}
	if r := got["203.0.113.2:22"]; r.State != domain.RouterUnchecked || !r.PasswordSet || r.Username != "admin" {
		t.Fatalf("новый с паролем: %+v", r)
	}
	if r := got["203.0.113.3:22"]; r.State != domain.RouterNoPass || r.PasswordSet {
		t.Fatalf("заглушка: %+v", r)
	}
	if r := got["203.0.113.4:2200"]; r.State != domain.RouterNoPass || r.Username != "user-example" {
		t.Fatalf("без пароля: %+v", r)
	}
	pw, err := s.RouterPassword(ctx, got["203.0.113.2:22"].ID)
	if err != nil || pw.Reveal() != rtPwTwo {
		t.Fatalf("пароль импортированного: %v", err)
	}

	// Повтор с update: существующий обновляется (название и пароль), заглушка пароль не стирает.
	rows2 := []domain.RouterImportRow{
		importRow(2, "203.0.113.1", 22, rtPwTwo),
		importRow(3, "203.0.113.2", 22, "xx"), // заглушка поверх годного пароля
		importRow(4, "203.0.113.9", 22, rtPwOne),
	}
	rows2[0].Name = "Переименован example"
	out, err = s.ImportRouters(ctx, rows2, "admin", false, true, t0.Add(time.Hour), ids, mk)
	if err != nil || out.Created != 1 || out.Updated != 2 || out.Skipped != 0 {
		t.Fatalf("импорт с update: %+v %v", out, err)
	}
	r1, _ := s.GetRouter(ctx, "r1")
	if r1.Name != "Переименован example" {
		t.Fatalf("название не обновлено: %q", r1.Name)
	}
	if pw, err := s.RouterPassword(ctx, "r1"); err != nil || pw.Reveal() != rtPwTwo {
		t.Fatalf("пароль не обновлён: %v", err)
	}
	if pw, err := s.RouterPassword(ctx, got["203.0.113.2:22"].ID); err != nil || pw.Reveal() != rtPwTwo {
		t.Fatalf("заглушка стёрла пароль: %v", err)
	}
	if r, _ := s.GetRouter(ctx, got["203.0.113.2:22"].ID); r.State == domain.RouterNoPass || !r.PasswordSet {
		t.Fatalf("состояние после заглушки: %+v", r)
	}
}

func TestImportRoutersNeedsKeyForPasswords(t *testing.T) {
	ctx := context.Background()
	s := openAt(t, filepath.Join(t.TempDir(), "pc-admin.db"), nil)
	rows := []domain.RouterImportRow{importRow(2, "203.0.113.1", 22, ""), importRow(3, "203.0.113.2", 22, rtPwOne)}
	_, err := s.ImportRouters(ctx, rows, "admin", false, false, t0, idGen(), func(domain.RouterImportOutcome) domain.AuditRecord {
		return routerRec(domain.ActionRouterImport)
	})
	if !errors.Is(err, ErrSecretsDisabled) {
		t.Fatalf("без ключа: %v", err)
	}
	// Отказ до записи: ни одной строки не создано.
	if items, _ := s.ListRouters(ctx, RouterFilter{Limit: 10}); len(items) != 0 {
		t.Fatalf("создано %d роутеров", len(items))
	}
	// Без годных паролей ключ не нужен.
	if _, err := s.ImportRouters(ctx, rows[:1], "admin", false, false, t0, idGen(), func(domain.RouterImportOutcome) domain.AuditRecord {
		return routerRec(domain.ActionRouterImport)
	}); err != nil {
		t.Fatalf("без паролей: %v", err)
	}
}

// --- миграция ---

func TestMigration0013KeepsMachines(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pc-admin.db")
	s := openAt(t, path, testBox(t))
	m := withPassword("m1", "203.0.113.200", "pw-example-machine")
	if err := s.CreateMachine(ctx, m, rec("machine_create")); err != nil {
		t.Fatal(err)
	}
	machinesBefore, _ := s.ListMachines(ctx, MachineFilter{Limit: 10})
	rawBefore, _ := rawPassword(t, s, "m1")
	// Возвращаем базу в состояние до миграции 0013: таблицы роутеров нет, записи о миграции нет.
	// Миграция 0016 меняет таблицу роутеров и зависит от неё — откатываем и её, чтобы она применилась заново.
	// Миграция 0017 добавляет столбец в routers и свои таблицы — откатываем и её.
	for _, q := range []string{"DROP TABLE router_events", "DROP TABLE router_poll_state", "DROP TABLE router_poller_state",
		"DROP INDEX router_clients_present", "ALTER TABLE router_clients DROP COLUMN present", "ALTER TABLE router_clients DROP COLUMN gone_at",
		"ALTER TABLE router_clients DROP COLUMN dhcp_hostname", "ALTER TABLE router_clients DROP COLUMN lease_comment",
		"DROP TABLE router_access", "DROP TABLE routers",
		"DELETE FROM schema_migrations WHERE version IN ('0013_routers', '0016_router_write', '0017_router_poll')"} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Close()

	s2 := openAt(t, path, testBox(t))
	var n int
	if err := s2.db.QueryRow("SELECT count(*) FROM routers").Scan(&n); err != nil || n != 0 {
		t.Fatalf("таблица роутеров после миграции: %d, %v", n, err)
	}
	var applied int
	_ = s2.db.QueryRow("SELECT count(*) FROM schema_migrations WHERE version = '0013_routers'").Scan(&applied)
	if applied != 1 {
		t.Fatal("миграция 0013 не отмечена")
	}
	machinesAfter, err := s2.ListMachines(ctx, MachineFilter{Limit: 10})
	if err != nil || len(machinesAfter) != len(machinesBefore) || machinesAfter[0].ID != "m1" {
		t.Fatalf("машины после миграции: %d, %v", len(machinesAfter), err)
	}
	if rawAfter, _ := rawPassword(t, s2, "m1"); rawAfter != rawBefore {
		t.Fatal("миграция изменила данные машины")
	}
	// Реестр роутеров работает и не связан с машинами: тот же IP допустим и там и там.
	mustCreateRouter(t, s2, newRouter("r1", "203.0.113.200", 22), rtPwOne)
	// Повторное открытие — миграции идемпотентны.
	_ = s2.Close()
	s3 := openAt(t, path, testBox(t))
	if _, err := s3.GetRouter(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
}

func TestRoutersTableConstraints(t *testing.T) {
	s := open(t)
	now := formatTime(t0)
	insert := func(state, reason, code string) error {
		_, err := s.db.Exec(`INSERT INTO routers (id, name, host, port, username, state, paused_reason, last_error_code, created_at, updated_at)
			VALUES (?, 'n', ?, 22, 'u', ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?)`, "c"+state+reason+code, "203.0.113."+fmt.Sprint(len(state)+len(reason)+len(code)),
			state, reason, code, now, now)
		return err
	}
	for name, args := range map[string][3]string{
		"неизвестное состояние":  {"broken", "", ""},
		"пауза без причины":      {"paused", "", ""},
		"причина без паузы":      {"ok", "auth_failed", ""},
		"неизвестная причина":    {"paused", "weird", ""},
		"неизвестный код ошибки": {"unreachable", "", "weird"},
	} {
		if err := insert(args[0], args[1], args[2]); err == nil {
			t.Errorf("%s: строка принята", name)
		}
	}
	if err := insert("paused", "auth_failed", "auth_failed"); err != nil {
		t.Fatalf("допустимая строка: %v", err)
	}
	if _, err := s.db.Exec("INSERT INTO routers (id, name, host, port, username, created_at, updated_at) VALUES ('p0', 'n', '203.0.113.99', 0, 'u', ?, ?)", now, now); err == nil {
		t.Fatal("порт 0 принят")
	}
	if _, err := s.db.Exec("INSERT INTO routers (id, name, host, port, username, created_at, updated_at) VALUES ('p1', 'n', '203.0.113.99', 70000, 'u', ?, ?)", now, now); err == nil {
		t.Fatal("порт 70000 принят")
	}
}

func TestRouterLoginOnlyChangeUnpausesAuthFailure(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	mustCreateRouter(t, s, newRouter("r2", "203.0.113.2", 22), "")
	bad := domain.RouterCheckOutcome{ErrorCode: domain.RouterErrAuthFailed}
	if _, err := s.SaveRouterCheck(ctx, "r1", bad, t0, routerRec(domain.ActionRouterCheck)); err != nil {
		t.Fatal(err)
	}
	user := "other-example"
	r, err := s.SetRouterCredentials(ctx, "r1", &user, nil, t0, routerRec(domain.ActionRouterCredentials))
	if err != nil || r.State != domain.RouterUnchecked || r.PausedReason != "" || r.LastErrorCode != "" {
		t.Fatalf("после смены логина: %+v %v", r, err)
	}
	// Роутер без пароля остаётся без пароля.
	r, err = s.SetRouterCredentials(ctx, "r2", &user, nil, t0, routerRec(domain.ActionRouterCredentials))
	if err != nil || r.State != domain.RouterNoPass || r.PasswordSet || r.Username != user {
		t.Fatalf("роутер без пароля: %+v %v", r, err)
	}
	// Пауза из-за ключа хоста от смены логина не снимается.
	other := "SHA256:" + strings.Repeat("B", 43)
	fp := "SHA256:" + strings.Repeat("A", 43)
	_, _ = s.SaveRouterCheck(ctx, "r1", domain.RouterCheckOutcome{OK: true, Authenticated: true, Fingerprint: fp}, t0, routerRec(domain.ActionRouterCheck))
	_, _ = s.SaveRouterCheck(ctx, "r1", domain.RouterCheckOutcome{ErrorCode: domain.RouterErrHostKeyMismatch, Fingerprint: other}, t0, routerRec(domain.ActionRouterCheck))
	user2 := "third-example"
	r, err = s.SetRouterCredentials(ctx, "r1", &user2, nil, t0, routerRec(domain.ActionRouterCredentials))
	if err != nil || r.State != domain.RouterPaused || r.PausedReason != domain.RouterPauseHostKeyMismatch {
		t.Fatalf("пауза host_key_mismatch после смены логина: %+v %v", r, err)
	}
}

// Роутер, заведённый раньше с другим портом (порт Winbox из таблицы), находится по адресу: импорт его не дублирует,
// а с update переносит на порт импорта и записывает пароль.
func TestImportRoutersMatchesByHostWhenPortDiffers(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	mustCreateRouter(t, s, newRouter("old1", "203.0.113.1", 62291), "")
	// Два роутера на одном адресе с разными портами: однозначного совпадения нет — строка создаёт новый.
	mustCreateRouter(t, s, newRouter("old2a", "203.0.113.2", 62291), "")
	mustCreateRouter(t, s, newRouter("old2b", "203.0.113.2", 62292), "")
	rows := []domain.RouterImportRow{
		importRow(2, "203.0.113.1", domain.ImportRouterPort, rtPwTwo),
		importRow(3, "203.0.113.2", domain.ImportRouterPort, rtPwTwo),
	}
	noAudit := func(domain.RouterImportOutcome) domain.AuditRecord { return routerRec(domain.ActionRouterImport) }

	out, err := s.ImportRouters(ctx, rows, "admin", false, false, t0, idGen(), noAudit)
	if err != nil || out.Created != 1 || out.Skipped != 1 || out.Updated != 0 {
		t.Fatalf("без update: %+v %v", out, err)
	}
	if r, _ := s.GetRouter(ctx, "old1"); r.Port != 62291 || r.PasswordSet {
		t.Fatalf("без update роутер тронут: %+v", r)
	}

	out, err = s.ImportRouters(ctx, rows[:1], "admin", false, true, t0.Add(time.Hour), idGen(), noAudit)
	if err != nil || out.Created != 0 || out.Updated != 1 {
		t.Fatalf("с update: %+v %v", out, err)
	}
	r, err := s.GetRouter(ctx, "old1")
	if err != nil || r.Port != domain.ImportRouterPort || !r.PasswordSet || r.State != domain.RouterUnchecked {
		t.Fatalf("после update: %+v %v", r, err)
	}
	if pw, err := s.RouterPassword(ctx, "old1"); err != nil || pw.Reveal() != rtPwTwo {
		t.Fatalf("пароль: %v", err)
	}
	items, _ := s.ListRouters(ctx, RouterFilter{Limit: 10})
	if len(items) != 4 {
		t.Fatalf("в реестре %d роутеров, ожидалось 4 (без дублей старого)", len(items))
	}
}
