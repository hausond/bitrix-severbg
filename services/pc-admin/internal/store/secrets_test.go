package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/secretbox"
)

const examplePw = "example-machine-pw-77"

// rawPassword читает столбец ssh_password напрямую: что реально лежит в базе.
func rawPassword(t *testing.T, s *Store, id string) (string, bool) {
	t.Helper()
	var v sql.NullString
	if err := s.db.QueryRow("SELECT ssh_password FROM machines WHERE id = ?", id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v.String, v.Valid
}

func withPassword(id, ip, pw string) domain.Machine {
	m := machine(id, ip)
	m.SSHPassword = domain.Secret(pw)
	return m
}

func TestSecrets_StoredEncrypted(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.CreateMachine(ctx, withPassword("0001", "11.100.0.1", examplePw), rec(domain.ActionMachineCreate)); err != nil {
		t.Fatal(err)
	}
	raw, ok := rawPassword(t, s, "0001")
	if !ok || !strings.HasPrefix(raw, secretbox.Prefix) || strings.Contains(raw, examplePw) {
		t.Fatalf("в столбце не шифртекст: %q", raw)
	}
	got, _ := s.GetMachine(ctx, "0001")
	if plain, err := s.RevealPassword(got.SSHPassword); err != nil || plain != examplePw {
		t.Fatalf("RevealPassword: %q, %v", plain, err)
	}

	// Правка другого поля не перешифровывает пароль: значение в столбце то же.
	name := "PC-новое"
	if _, err := s.UpdateMachine(ctx, "0001", domain.MachinePatch{Name: &name}, t0, rec(domain.ActionMachineUpdate)); err != nil {
		t.Fatal(err)
	}
	if after, _ := rawPassword(t, s, "0001"); after != raw {
		t.Error("пароль перешифрован при правке другого поля")
	}
	// Новый пароль — новый шифртекст, не равный прежнему.
	pw := domain.Secret(examplePw)
	if _, err := s.UpdateMachine(ctx, "0001", domain.MachinePatch{Password: &pw}, t0, rec(domain.ActionMachineUpdate)); err != nil {
		t.Fatal(err)
	}
	if after, _ := rawPassword(t, s, "0001"); after == raw || !secretbox.IsSealed(after) {
		t.Errorf("смена пароля: %q", after)
	}
}

func TestSecrets_NoKey_CannotSetPassword(t *testing.T) {
	ctx := context.Background()
	s := openAt(t, filepath.Join(t.TempDir(), "pc-admin.db"), nil)
	err := s.CreateMachine(ctx, withPassword("0001", "11.100.0.1", examplePw), rec(domain.ActionMachineCreate))
	if !errors.Is(err, ErrSecretsDisabled) {
		t.Fatalf("создание с паролем без ключа: %v", err)
	}
	if _, gerr := s.GetMachine(ctx, "0001"); !errors.Is(gerr, ErrNotFound) {
		t.Error("машина создана, хотя пароль не принят")
	}
	// Без пароля работает как раньше.
	if err := s.CreateMachine(ctx, machine("0002", "11.100.0.2"), rec(domain.ActionMachineCreate)); err != nil {
		t.Fatal(err)
	}
	pw := domain.Secret(examplePw)
	if _, err := s.UpdateMachine(ctx, "0002", domain.MachinePatch{Password: &pw}, t0, rec(domain.ActionMachineUpdate)); !errors.Is(err, ErrSecretsDisabled) {
		t.Fatalf("PATCH пароля без ключа: %v", err)
	}
	// Сброс пароля без ключа допустим: ничего секретного не пишется.
	empty := domain.Secret("")
	if _, err := s.UpdateMachine(ctx, "0002", domain.MachinePatch{Password: &empty}, t0, rec(domain.ActionMachineUpdate)); err != nil {
		t.Fatalf("сброс пароля без ключа: %v", err)
	}
}

func TestSecrets_LegacyPlaintext(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pc-admin.db")

	// Старая установка: без ключа в столбце открытый текст (в том числе похожий на шифртекст).
	s := openAt(t, path, nil)
	for i, pw := range []string{examplePw, "v1:abc"} {
		id := "000" + string(rune('1'+i))
		if err := s.CreateMachine(ctx, machine(id, "11.100.0."+string(rune('1'+i))), rec(domain.ActionMachineCreate)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec("UPDATE machines SET ssh_password = ? WHERE id = ?", pw, id); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.CountLegacyPasswords(ctx); err != nil || n != 2 {
		t.Fatalf("CountLegacyPasswords = %d, %v", n, err)
	}
	if n, err := s.EncryptLegacyPasswords(ctx); err != nil || n != 0 {
		t.Fatalf("без ключа шифровать нечем: %d, %v", n, err)
	}
	m, _ := s.GetMachine(ctx, "0001")
	if plain, err := s.RevealPassword(m.SSHPassword); err != nil || plain != examplePw {
		t.Fatalf("без ключа старое значение остаётся рабочим: %q, %v", plain, err)
	}
	_ = s.Close()

	// Тот же файл с ключом: один раз шифруется, значение читается прежним.
	s2 := openAt(t, path, testBox(t))
	if n, err := s2.EncryptLegacyPasswords(ctx); err != nil || n != 2 {
		t.Fatalf("EncryptLegacyPasswords = %d, %v", n, err)
	}
	for id, want := range map[string]string{"0001": examplePw, "0002": "v1:abc"} {
		raw, _ := rawPassword(t, s2, id)
		if !secretbox.IsSealed(raw) || strings.Contains(raw, want) {
			t.Errorf("%s: в столбце %q", id, raw)
		}
		m, _ := s2.GetMachine(ctx, id)
		if plain, err := s2.RevealPassword(m.SSHPassword); err != nil || plain != want {
			t.Errorf("%s: после шифрования %q, %v", id, plain, err)
		}
	}
	if n, err := s2.EncryptLegacyPasswords(ctx); err != nil || n != 0 {
		t.Errorf("повторный запуск: %d, %v", n, err)
	}
	if n, _ := s2.CountLegacyPasswords(ctx); n != 0 {
		t.Errorf("осталось открытых паролей: %d", n)
	}
}

func TestSecrets_RevealErrors(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pc-admin.db")
	s := openAt(t, path, testBox(t))
	if err := s.CreateMachine(ctx, withPassword("0001", "11.100.0.1", examplePw), rec(domain.ActionMachineCreate)); err != nil {
		t.Fatal(err)
	}
	m, _ := s.GetMachine(ctx, "0001")

	// Порча шифртекста: ошибка, не паника, значения в тексте нет.
	broken := domain.Secret(strings.TrimSuffix(m.SSHPassword.Reveal(), "=") + "A")
	if len(broken) > 8 {
		broken = broken[:len(broken)-6] + "AAAAAA"
	}
	if _, err := s.RevealPassword(broken); !errors.Is(err, secretbox.ErrInvalid) {
		t.Errorf("порча: %v", err)
	}
	// Другой ключ.
	otherKey := make([]byte, secretbox.KeySize)
	otherKey[3] = 9
	other, _ := secretbox.New(otherKey)
	so := openAt(t, filepath.Join(t.TempDir(), "other.db"), other)
	if _, err := so.RevealPassword(m.SSHPassword); !errors.Is(err, secretbox.ErrInvalid) {
		t.Errorf("чужой ключ: %v", err)
	}
	// Шифртекст без ключа.
	sn := openAt(t, filepath.Join(t.TempDir(), "nokey.db"), nil)
	if _, err := sn.RevealPassword(m.SSHPassword); !errors.Is(err, ErrSecretsDisabled) {
		t.Errorf("шифртекст без ключа: %v", err)
	}
	// Пусто — пароля нет.
	if plain, err := sn.RevealPassword(""); err != nil || plain != "" {
		t.Errorf("пусто: %q, %v", plain, err)
	}
}

func TestSecrets_ErasedOnKeyInstalled(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.CreateMachine(ctx, withPassword("0001", "11.100.0.1", examplePw), rec(domain.ActionMachineCreate)); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateMachine(ctx, machine("0002", "11.100.0.2"), rec(domain.ActionMachineCreate)); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkKeyInstalled(ctx, "0001", t0, rec(domain.ActionInstallKey)); err != nil {
		t.Fatal(err)
	}
	if raw, ok := rawPassword(t, s, "0001"); ok || raw != "" {
		t.Errorf("пароль не стёрт: %q", raw)
	}
	m, _ := s.GetMachine(ctx, "0001")
	if !m.SSHKeyInstalled || m.SSHPassword != "" {
		t.Errorf("машина после установки ключа: ключ=%v пароль задан=%v", m.SSHKeyInstalled, m.SSHPassword != "")
	}
	entries, err := s.ListAudit(ctx, AuditFilter{MachineID: "0001", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	erased := 0
	for _, e := range entries {
		if strings.Contains(e.Detail, "стёрт") {
			erased++
		}
		if strings.Contains(e.Detail, examplePw) || strings.Contains(e.Detail, secretbox.Prefix) {
			t.Errorf("в аудите значение пароля: %q", e.Detail)
		}
	}
	if erased != 1 {
		t.Errorf("записей о стирании: %d, ждали 1", erased)
	}

	// Машина без пароля: лишней записи о стирании нет.
	if err := s.MarkKeyInstalled(ctx, "0002", t0, rec(domain.ActionInstallKey)); err != nil {
		t.Fatal(err)
	}
	entries, _ = s.ListAudit(ctx, AuditFilter{MachineID: "0002", Limit: 50})
	for _, e := range entries {
		if strings.Contains(e.Detail, "стёрт") {
			t.Errorf("запись о стирании у машины без пароля: %q", e.Detail)
		}
	}
	if err := s.MarkKeyInstalled(ctx, "нет", t0, rec(domain.ActionInstallKey)); !errors.Is(err, ErrNotFound) {
		t.Errorf("нет машины: %v", err)
	}
}

// Миграция 0004 стирает пароли у машин, где ключ уже стоит; остальные не трогает.
func TestMigration0004_ErasesInstalledPasswords(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pc-admin.db")
	s := openAt(t, path, nil)
	for _, id := range []string{"0001", "0002"} {
		if err := s.CreateMachine(ctx, machine(id, "11.100.0."+id[3:]), rec(domain.ActionMachineCreate)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec("UPDATE machines SET ssh_password = ? WHERE id = ?", examplePw, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec("UPDATE machines SET ssh_key_installed = 1 WHERE id = '0001'"); err != nil {
		t.Fatal(err)
	}
	// Возвращаем базу в состояние до 0004.
	if _, err := s.db.Exec("DELETE FROM schema_migrations WHERE version = '0004_erase_installed_passwords'"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	s2 := openAt(t, path, nil)
	if _, ok := rawPassword(t, s2, "0001"); ok {
		t.Error("пароль машины с установленным ключом не стёрт")
	}
	if raw, ok := rawPassword(t, s2, "0002"); !ok || raw != examplePw {
		t.Errorf("пароль машины без ключа затронут: %q", raw)
	}
}
