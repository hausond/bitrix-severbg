// Package routerkeys — закрытые ключи сервиса для входа на роутеры MikroTik (шаг 10.19c). Ключ — один на роутер,
// лежит в каталоге PC_ADMIN_ROUTER_KEY_DIR файлом «<id роутера>.key» с шифрованным содержимым (secretbox, тот же
// ключ шифрования, что у паролей). Открытый текст закрытого ключа существует только в памяти на время входа.
package routerkeys

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/secretbox"
)

// Типы ключей. RouterOS 7 — ed25519; RouterOS 6 — RSA (поддержка ed25519 для входа в версии 6 документацией не
// подтверждена; проверить на тестовом роутере).
const (
	TypeEd25519 = "ed25519"
	TypeRSA     = "rsa"
	rsaBits     = 3072
)

// Ошибки хранилища.
var (
	// ErrNotConfigured — каталог ключей не задан.
	ErrNotConfigured = errors.New("каталог ключей роутеров не задан")
	// ErrNoKey — для роутера нет закрытого ключа.
	ErrNoKey = errors.New("закрытого ключа роутера нет")
)

var idRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// Key — созданная пара: закрытый ключ (PEM, только в памяти) и сведения об открытом.
type Key struct {
	Type string
	// PrivatePEM — закрытый ключ в PEM (PKCS#8 для ed25519, PKCS#1 для RSA).
	PrivatePEM string
	// Authorized — строка открытого ключа «ssh-ed25519 AAAA…» без комментария и перевода строки.
	Authorized string
	// Fingerprint — «SHA256:…».
	Fingerprint string
}

// TypeFor выбирает тип ключа по версии RouterOS: 7 и выше — ed25519, иначе (и версия не разобрана) — RSA.
func TypeFor(rosVersion string) string {
	n := 0
	for i := 0; i < len(rosVersion) && rosVersion[i] >= '0' && rosVersion[i] <= '9'; i++ {
		n = n*10 + int(rosVersion[i]-'0')
	}
	if n >= 7 {
		return TypeEd25519
	}
	return TypeRSA
}

// Generate создаёт новую пару ключей указанного типа.
func Generate(keyType string) (Key, error) {
	var (
		der  []byte
		kind string
		pub  ssh.PublicKey
		err  error
	)
	switch keyType {
	case TypeEd25519:
		var (
			pk ed25519.PublicKey
			sk ed25519.PrivateKey
		)
		if pk, sk, err = ed25519.GenerateKey(rand.Reader); err != nil {
			return Key{}, fmt.Errorf("создание ключа: %w", err)
		}
		if der, err = x509.MarshalPKCS8PrivateKey(sk); err != nil {
			return Key{}, fmt.Errorf("создание ключа: %w", err)
		}
		kind = "PRIVATE KEY"
		if pub, err = ssh.NewPublicKey(pk); err != nil {
			return Key{}, fmt.Errorf("создание ключа: %w", err)
		}
	case TypeRSA:
		sk, gerr := rsa.GenerateKey(rand.Reader, rsaBits)
		if gerr != nil {
			return Key{}, fmt.Errorf("создание ключа: %w", gerr)
		}
		der, kind = x509.MarshalPKCS1PrivateKey(sk), "RSA PRIVATE KEY"
		if pub, err = ssh.NewPublicKey(&sk.PublicKey); err != nil {
			return Key{}, fmt.Errorf("создание ключа: %w", err)
		}
	default:
		return Key{}, fmt.Errorf("тип ключа %q не поддерживается", keyType)
	}
	return Key{
		Type:        keyType,
		PrivatePEM:  string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})),
		Authorized:  strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))),
		Fingerprint: ssh.FingerprintSHA256(pub),
	}, nil
}

// Signer разбирает закрытый ключ из PEM.
func Signer(privatePEM string) (ssh.Signer, error) {
	s, err := ssh.ParsePrivateKey([]byte(privatePEM))
	if err != nil {
		return nil, errors.New("закрытый ключ роутера не разобран")
	}
	return s, nil
}

// Store — каталог закрытых ключей.
type Store struct {
	dir string
	box *secretbox.Box
}

// New создаёт хранилище. Пустой каталог или нет ключа шифрования — хранилище недоступно (методы возвращают
// ErrNotConfigured, пока ключа нет).
func New(dir string, box *secretbox.Box) *Store { return &Store{dir: dir, box: box} }

// Available — можно ли сохранять и читать ключи.
func (s *Store) Available() bool { return s != nil && s.dir != "" && s.box != nil }

func (s *Store) path(routerID string) (string, error) {
	if !s.Available() {
		return "", ErrNotConfigured
	}
	if !idRe.MatchString(routerID) {
		return "", errors.New("недопустимый идентификатор роутера")
	}
	return filepath.Join(s.dir, routerID+".key"), nil
}

// Save записывает закрытый ключ роутера (шифрованным; существующий файл заменяется). Права — только владельцу.
func (s *Store) Save(routerID, privatePEM string) error {
	p, err := s.path(routerID)
	if err != nil {
		return err
	}
	sealed, err := s.box.Seal(privatePEM)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("каталог ключей роутеров: %w", unwrapPath(err))
	}
	tmp := p + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("запись ключа роутера: %w", unwrapPath(err))
	}
	if err := secretbox.RestrictToOwner(tmp); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("права на файл ключа роутера: %w", err)
	}
	if _, err := f.WriteString(sealed); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("запись ключа роутера: %w", unwrapPath(err))
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("запись ключа роутера: %w", unwrapPath(err))
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("запись ключа роутера: %w", unwrapPath(err))
	}
	return nil
}

// Load читает и расшифровывает закрытый ключ роутера; нет файла — ErrNoKey.
func (s *Store) Load(routerID string) (ssh.Signer, error) {
	p, err := s.path(routerID)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoKey
	}
	if err != nil {
		return nil, fmt.Errorf("чтение ключа роутера: %w", unwrapPath(err))
	}
	plain, err := s.box.Open(strings.TrimSpace(string(raw)))
	if err != nil {
		return nil, err
	}
	return Signer(plain)
}

// Remove удаляет закрытый ключ роутера; отсутствие файла не ошибка.
func (s *Store) Remove(routerID string) error {
	p, err := s.path(routerID)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("удаление ключа роутера: %w", unwrapPath(err))
	}
	return nil
}

// unwrapPath убирает из ошибки файловой системы путь (в нём может быть каталог развёртывания).
func unwrapPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
