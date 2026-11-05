package sshx

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"golang.org/x/crypto/ssh"
)

// KeyComment — комментарий в строке публичного ключа сервиса.
const KeyComment = "pc-admin"

// ErrKeyExists — файл ключа уже есть: существующий ключ не перезаписывается.
var ErrKeyExists = errors.New("файл ключа уже существует")

// LoadSigner читает приватный ключ ed25519 из файла в формате OpenSSH. Ключ с
// парольной фразой не поддерживается. Содержимое файла в ошибки не попадает.
func LoadSigner(path string) (ssh.Signer, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err // без пути в тексте: путь уже известен вызывающему
		}
		return nil, fmt.Errorf("чтение файла ключа: %w", err)
	}
	signer, err := ssh.ParsePrivateKey(raw)
	var missing *ssh.PassphraseMissingError
	switch {
	case errors.As(err, &missing):
		return nil, errors.New("ключ с парольной фразой не поддерживается")
	case err != nil:
		return nil, errors.New("файл не содержит приватный ключ в формате OpenSSH")
	case signer.PublicKey().Type() != ssh.KeyAlgoED25519:
		return nil, fmt.Errorf("ожидается ключ %s", ssh.KeyAlgoED25519)
	}
	return signer, nil
}

// PublicKeyLine — строка публичного ключа для authorized_keys: «ssh-ed25519 <base64> pc-admin».
func PublicKeyLine(pub ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) + " " + KeyComment
}

// GenerateKeyFile создаёт пару ed25519: приватный ключ записывается в path
// (OpenSSH, права только владельцу, существующий файл не перезаписывается —
// ErrKeyExists), возвращается публичная часть.
func GenerateKeyFile(path string) (ssh.PublicKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("генерация ключа: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, KeyComment)
	if err != nil {
		return nil, fmt.Errorf("кодирование ключа: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil, ErrKeyExists
	}
	if err != nil {
		return nil, fmt.Errorf("создание файла ключа: %w", err)
	}
	if err := restrictToOwner(path); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("права на файл ключа: %w", err)
	}
	if _, err := f.Write(pem.EncodeToMemory(block)); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("запись ключа: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("запись ключа: %w", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil, fmt.Errorf("публичный ключ: %w", err)
	}
	return sshPub, nil
}
