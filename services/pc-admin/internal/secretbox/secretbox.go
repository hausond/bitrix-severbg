// Package secretbox шифрует секреты в базе (пароли машин): AES-256-GCM из стандартной
// библиотеки, случайный nonce на каждое значение. Формат значения в столбце —
// «v1:» + base64(nonce || шифртекст). Ключ шифрования в базу, образ и git не попадает.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// Prefix — признак шифрованного значения (версия формата).
const Prefix = "v1:"

// KeySize — размер ключа AES-256 в байтах.
const KeySize = 32

// ErrInvalid — значение не расшифровалось: порча, подмена или другой ключ. Текст
// ошибки не содержит ни значения, ни ключа.
var ErrInvalid = errors.New("секрет не расшифровался: значение повреждено или ключ другой")

// ErrKeyExists — файл ключа уже есть: существующий не перезаписывается.
var ErrKeyExists = errors.New("файл ключа шифрования уже существует")

// Box — шифрование и расшифровка значений одним ключом. Безопасен для горутин.
// Значение ключа наружу не отдаётся ни одним методом.
type Box struct{ aead cipher.AEAD }

// String скрывает содержимое (fmt %v и %s).
func (*Box) String() string { return "[ключ шифрования скрыт]" }

// GoString скрывает содержимое (fmt %#v).
func (*Box) GoString() string { return "[ключ шифрования скрыт]" }

// New создаёт Box из ключа в 32 байта.
func New(key []byte) (*Box, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("ключ шифрования: ожидается %d байта", KeySize)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("ключ шифрования: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("ключ шифрования: %w", err)
	}
	return &Box{aead: aead}, nil
}

// ParseKey разбирает ключ: 32 байта в base64 (стандартный алфавит), пробелы и
// перевод строки по краям допускаются. Значение в ошибки не попадает.
func ParseKey(s string) (*Box, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, errors.New("ключ шифрования: ожидается base64")
	}
	if len(raw) != KeySize {
		return nil, fmt.Errorf("ключ шифрования: ожидается %d байта в base64", KeySize)
	}
	return New(raw)
}

// IsSealed — значение выглядит как шифрованное: префикс, корректный base64 и длина
// не меньше nonce + тег. Остальное (в том числе строка «v1:abc») — старое значение
// открытым текстом.
func IsSealed(s string) bool {
	if !strings.HasPrefix(s, Prefix) {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(s[len(Prefix):])
	// 12 байт nonce + 16 байт тега GCM.
	return err == nil && len(raw) >= 12+16
}

// Seal шифрует значение: «v1:» + base64(nonce || шифртекст), nonce случайный.
func (b *Box) Seal(plain string) (string, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("шифрование: %w", err)
	}
	out := b.aead.Seal(nonce, nonce, []byte(plain), nil)
	return Prefix + base64.StdEncoding.EncodeToString(out), nil
}

// Open расшифровывает значение, полученное из Seal. Порча, подмена, чужой ключ или
// значение не в формате — ErrInvalid (без паники).
func (b *Box) Open(sealed string) (string, error) {
	if !strings.HasPrefix(sealed, Prefix) {
		return "", ErrInvalid
	}
	raw, err := base64.StdEncoding.DecodeString(sealed[len(Prefix):])
	ns := b.aead.NonceSize()
	if err != nil || len(raw) < ns+b.aead.Overhead() {
		return "", ErrInvalid
	}
	plain, err := b.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", ErrInvalid
	}
	return string(plain), nil
}

// LoadKeyFile читает ключ из файла (base64, 32 байта). Содержимое файла и путь в
// ошибки не попадают.
func LoadKeyFile(path string) (*Box, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return nil, fmt.Errorf("чтение файла ключа шифрования: %w", err)
	}
	return ParseKey(string(raw))
}

// GenerateKeyFile создаёт случайный ключ AES-256 и записывает его в path
// (base64 и перевод строки; права только владельцу; существующий файл не
// перезаписывается — ErrKeyExists).
func GenerateKeyFile(path string) error {
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		return fmt.Errorf("генерация ключа шифрования: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return ErrKeyExists
	}
	if err != nil {
		return fmt.Errorf("создание файла ключа шифрования: %w", err)
	}
	if err := restrictToOwner(path); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return fmt.Errorf("права на файл ключа шифрования: %w", err)
	}
	if _, err := f.WriteString(base64.StdEncoding.EncodeToString(key) + "\n"); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return fmt.Errorf("запись ключа шифрования: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("запись ключа шифрования: %w", err)
	}
	return nil
}

// RestrictToOwner оставляет доступ к файлу только текущему пользователю (на Windows — через icacls; на других
// системах права 0600 уже заданы при создании файла).
func RestrictToOwner(path string) error { return restrictToOwner(path) }
