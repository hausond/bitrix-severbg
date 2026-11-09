package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/smbshare"
)

const (
	lsUser = "example-smb-user"
	lsPass = "example-smb-secret-77"
)

// lsEnv задаёт настройки обменки через окружение; файла .env нет (путь не существует).
func lsEnv(t *testing.T, path string) string {
	t.Helper()
	for k, v := range map[string]string{
		"PC_ADMIN_SMB_USER": lsUser, "PC_ADMIN_SMB_PASSWORD": lsPass, "PC_ADMIN_SMB_DOMAIN": ".",
		"PC_ADMIN_1C_SHARE_HOST": "files.example.test", "PC_ADMIN_1C_SHARE_NAME": "share", "PC_ADMIN_1C_SHARE_PATH": path,
	} {
		t.Setenv(k, v)
	}
	return filepath.Join(t.TempDir(), "no-such.env")
}

// pathAwareDial — обменка, в которой есть только папка «Версии 1с» с файлом и подпапкой; корень — две папки.
func pathAwareDial() smbshare.Dialer {
	return func(_ context.Context, _ smbshare.Params) (smbshare.Reader, error) { return &treeReader{}, nil }
}

type treeReader struct{}

func (*treeReader) List(_ context.Context, dir string) ([]smbshare.Entry, error) {
	ts := time.Date(2026, 11, 8, 14, 50, 0, 0, time.UTC)
	switch dir {
	case "":
		return []smbshare.Entry{{Name: "Версии 1с", IsDir: true, ModTime: ts}, {Name: "Прочее", IsDir: true, ModTime: ts}}, nil
	case "Версии 1с":
		return []smbshare.Entry{{Name: "setuptc64_8_3_27_2342.rar", Size: 141230450, ModTime: ts},
			{Name: "Архив", IsDir: true, ModTime: ts}}, nil
	case "Версии 1с/Архив":
		return []smbshare.Entry{{Name: "old_8_3_9_2033.rar", Size: 1, ModTime: ts}}, nil
	}
	return nil, fmt.Errorf("%w", smbshare.ErrNotFound)
}
func (*treeReader) Stat(context.Context, string) (smbshare.Entry, error) {
	return smbshare.Entry{}, smbshare.ErrNotFound
}
func (*treeReader) Open(context.Context, string) (io.ReadCloser, error) {
	return nil, smbshare.ErrNotFound
}
func (*treeReader) Close() error { return nil }

func TestSmbLs_PrintsTreeWithoutSecrets(t *testing.T) {
	envFile := lsEnv(t, "Версии 1с")
	var out, errOut bytes.Buffer
	if code := smbLs([]string{"-env-file", envFile, "-depth", "2"}, &out, &errOut, pathAwareDial()); code != 0 {
		t.Fatalf("код %d: %s %s", code, out.String(), errOut.String())
	}
	text := out.String()
	for _, want := range []string{"setuptc64_8_3_27_2342.rar", "141230450 байт", "Архив/", "old_8_3_9_2033.rar"} {
		if !strings.Contains(text, want) {
			t.Errorf("в выводе нет %q:\n%s", want, text)
		}
	}
	// Глубина 1: вложенное не печатается.
	out.Reset()
	if code := smbLs([]string{"-env-file", envFile, "-depth", "1"}, &out, &errOut, pathAwareDial()); code != 0 {
		t.Fatal(code)
	}
	if strings.Contains(out.String(), "old_8_3_9_2033.rar") {
		t.Error("на глубине 1 вложенные файлы не печатаются")
	}
	if all := text + errOut.String(); strings.Contains(all, lsPass) || strings.Contains(all, lsUser) {
		t.Error("учётные данные попали в вывод")
	}
}

func TestSmbLs_PathNotFoundShowsRoot(t *testing.T) {
	envFile := lsEnv(t, "Версии 1С") // другая буква: пути нет
	var out, errOut bytes.Buffer
	if code := smbLs([]string{"-env-file", envFile}, &out, &errOut, pathAwareDial()); code != 0 {
		t.Fatalf("код %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "не найден") || !strings.Contains(out.String(), "Прочее/") || !strings.Contains(out.String(), "Версии 1с/") {
		t.Errorf("должен показать корень ресурса:\n%s", out.String())
	}
}

func TestSmbLs_DialErrorAndMissingSettings(t *testing.T) {
	envFile := lsEnv(t, "Версии 1с")
	var out, errOut bytes.Buffer
	dial := func(context.Context, smbshare.Params) (smbshare.Reader, error) {
		return nil, fmt.Errorf("%w: код 0xC000006D", smbshare.ErrAuth)
	}
	if code := smbLs([]string{"-env-file", envFile}, &out, &errOut, dial); code != 1 || !strings.Contains(errOut.String(), "не принята") {
		t.Errorf("код %d: %s", code, errOut.String())
	}
	if strings.Contains(errOut.String(), lsPass) || strings.Contains(errOut.String(), lsUser) {
		t.Error("ошибка не должна содержать учётные данные")
	}
	// Нет обязательной настройки — до подключения не доходит.
	t.Setenv("PC_ADMIN_SMB_PASSWORD", "")
	os.Unsetenv("PC_ADMIN_SMB_PASSWORD")
	errOut.Reset()
	called := false
	dial2 := func(context.Context, smbshare.Params) (smbshare.Reader, error) {
		called = true
		return nil, errors.New("x")
	}
	if code := smbLs([]string{"-env-file", envFile}, &out, &errOut, dial2); code != 1 || called || !strings.Contains(errOut.String(), "PC_ADMIN_SMB_PASSWORD") {
		t.Errorf("код %d, подключение=%v: %s", code, called, errOut.String())
	}
	if code := smbLs([]string{"-depth", "0"}, &out, &errOut, pathAwareDial()); code != 2 {
		t.Errorf("глубина 0: код %d", code)
	}
}
