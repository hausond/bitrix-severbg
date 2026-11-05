package sshx_test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/sshx"
)

func TestGenerateKeyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service_key")
	pub, err := sshx.GenerateKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	line := sshx.PublicKeyLine(pub)
	if !strings.HasPrefix(line, "ssh-ed25519 ") || !strings.HasSuffix(line, " pc-admin") || strings.ContainsAny(line, "\r\n") {
		t.Errorf("строка публичного ключа: %q", line)
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("права на файл: %v %v", st, err)
		}
	}
	signer, err := sshx.LoadSigner(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(signer.PublicKey().Marshal()) != string(pub.Marshal()) {
		t.Error("загруженный ключ не совпал с созданным")
	}
	// Существующий файл не перезаписывается.
	before, _ := os.ReadFile(path)
	if _, err := sshx.GenerateKeyFile(path); !errors.Is(err, sshx.ErrKeyExists) {
		t.Errorf("ожидался ErrKeyExists: %v", err)
	}
	if after, _ := os.ReadFile(path); string(before) != string(after) {
		t.Error("существующий ключ перезаписан")
	}
}

func TestLoadSigner_Rejects(t *testing.T) {
	dir := t.TempDir()
	if _, err := sshx.LoadSigner(filepath.Join(dir, "missing")); err == nil {
		t.Error("нет файла — ошибка")
	}
	junk := filepath.Join(dir, "junk")
	if err := os.WriteFile(junk, []byte("secret-looking-text"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := sshx.LoadSigner(junk)
	if err == nil || strings.Contains(err.Error(), "secret-looking-text") || strings.Contains(err.Error(), dir) {
		t.Errorf("ошибка не должна содержать ни содержимое файла, ни путь: %v", err)
	}
	// Не ed25519 — отклоняется.
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(k, "")
	if err != nil {
		t.Fatal(err)
	}
	rsaPath := filepath.Join(dir, "rsa")
	if err := os.WriteFile(rsaPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := sshx.LoadSigner(rsaPath); err == nil {
		t.Error("RSA-ключ должен быть отклонён")
	}
}
