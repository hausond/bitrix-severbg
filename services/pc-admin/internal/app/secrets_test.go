package app

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/secretbox"
	"bitrix-auto/services/pc-admin/internal/store"
)

const legacyPw = "example-legacy-machine-pw"

func TestMigrateLegacyPasswords(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pc-admin.db")
	now := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)

	st, err := store.Open(ctx, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := domain.Machine{ID: "0001", Name: "PC-1", IP: "11.100.0.1", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateMachine(ctx, m, domain.AuditRecord{Actor: "admin.test", Caller: "panel",
		Action: domain.ActionMachineCreate, Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE machines SET ssh_password = ?", legacyPw); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	// Без ключа: пароль остаётся рабочим, в журнале предупреждение с числом записей, без значений.
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	st, err = store.Open(ctx, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateLegacyPasswords(ctx, st, log); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetMachine(ctx, "0001")
	if got.SSHPassword.Reveal() != legacyPw {
		t.Error("без ключа старый пароль должен остаться как есть")
	}
	if !strings.Contains(logs.String(), `"level":"WARN"`) || !strings.Contains(logs.String(), `"count":1`) ||
		strings.Contains(logs.String(), legacyPw) {
		t.Errorf("журнал без ключа: %s", logs.String())
	}
	_ = st.Close()

	// С ключом: один раз шифруется, журнал без значений; повторный запуск ничего не делает.
	logs.Reset()
	box, _ := secretbox.New(make([]byte, secretbox.KeySize))
	st, err = store.Open(ctx, path, nil, store.WithSecretBox(box))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := migrateLegacyPasswords(ctx, st, log); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetMachine(ctx, "0001")
	if !secretbox.IsSealed(got.SSHPassword.Reveal()) || strings.Contains(logs.String(), legacyPw) ||
		!strings.Contains(logs.String(), `"count":1`) {
		t.Errorf("после шифрования: журнал %s", logs.String())
	}
	if plain, err := st.RevealPassword(got.SSHPassword); err != nil || plain != legacyPw {
		t.Errorf("расшифровка: %v", err)
	}
	logs.Reset()
	if err := migrateLegacyPasswords(ctx, st, log); err != nil || logs.Len() != 0 {
		t.Errorf("повторный запуск: %v, журнал %q", err, logs.String())
	}
}
