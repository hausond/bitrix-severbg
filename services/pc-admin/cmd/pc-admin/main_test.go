package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/secretbox"
	"bitrix-auto/services/pc-admin/internal/sshx"
)

func TestKeygen_CreatesKeyAndPrintsPublicPart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service_key")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"ssh-keygen", "-out", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("код %d, stderr: %s", code, stderr.String())
	}
	line := strings.TrimSpace(stdout.String())
	signer, err := sshx.LoadSigner(path)
	if err != nil {
		t.Fatal(err)
	}
	if line != sshx.PublicKeyLine(signer.PublicKey()) || !strings.HasPrefix(line, "ssh-ed25519 ") {
		t.Errorf("в stdout должна быть только публичная часть: %q", line)
	}
	private, _ := os.ReadFile(path)
	body := strings.Split(strings.TrimSpace(string(private)), "\n")[1] // первая строка тела PEM
	if all := stdout.String() + stderr.String(); strings.Contains(all, "PRIVATE") || strings.Contains(all, body) {
		t.Error("приватная часть не должна попадать в вывод")
	}
}

func TestKeygen_DoesNotOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service_key")
	var out, errOut bytes.Buffer
	if code := run([]string{"ssh-keygen", "-out", path}, &out, &errOut); code != 0 {
		t.Fatal(errOut.String())
	}
	before, _ := os.ReadFile(path)
	errOut.Reset()
	if code := run([]string{"ssh-keygen", "-out", path}, &out, &errOut); code != 1 {
		t.Errorf("повторный запуск: код %d", code)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Error("существующий ключ перезаписан")
	}
}

func TestKeygen_RequiresOut(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"ssh-keygen"}, &stdout, &stderr); code != 2 {
		t.Errorf("без -out: код %d", code)
	}
	if code := run([]string{"неизвестная"}, &stdout, &stderr); code != 2 {
		t.Errorf("неизвестная команда: код %d", code)
	}
}

func TestSecretKeygen_CreatesKeyAndDoesNotOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret_key")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"secret-keygen", "-out", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("код %d, stderr: %s", code, stderr.String())
	}
	key, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := secretbox.ParseKey(string(key)); err != nil {
		t.Fatalf("файл не содержит корректный ключ: %v", err)
	}
	if all := stdout.String() + stderr.String(); strings.Contains(all, strings.TrimSpace(string(key))) {
		t.Error("ключ не должен попадать в вывод")
	}
	stderr.Reset()
	if code := run([]string{"secret-keygen", "-out", path}, &stdout, &stderr); code != 1 {
		t.Errorf("повторный запуск: код %d", code)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(key, after) {
		t.Error("существующий ключ перезаписан")
	}
	if code := run([]string{"secret-keygen"}, &stdout, &stderr); code != 2 {
		t.Errorf("без -out: код %d", code)
	}
}
