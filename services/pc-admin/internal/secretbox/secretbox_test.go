package secretbox

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const example = "example-machine-password-42"

func newBox(t *testing.T) *Box {
	t.Helper()
	b, err := New(make([]byte, KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSealOpen_RoundTrip(t *testing.T) {
	b := newBox(t)
	for _, plain := range []string{example, "п@роль-ё", "a", strings.Repeat("x", 128)} {
		sealed, err := b.Seal(plain)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(sealed, Prefix) || !IsSealed(sealed) {
			t.Fatalf("формат: %q", sealed)
		}
		if len(plain) > 4 && strings.Contains(sealed, plain) {
			t.Fatal("открытый текст виден в шифртексте")
		}
		got, err := b.Open(sealed)
		if err != nil || got != plain {
			t.Fatalf("Open = %q, %v; ждали %q", got, err, plain)
		}
	}
}

func TestSeal_NonceDiffers(t *testing.T) {
	b := newBox(t)
	a, _ := b.Seal(example)
	c, _ := b.Seal(example)
	if a == c {
		t.Fatal("одинаковые значения дали одинаковый шифртекст: nonce не случайный")
	}
}

func TestOpen_Tampered(t *testing.T) {
	b := newBox(t)
	sealed, _ := b.Seal(example)
	raw, _ := base64.StdEncoding.DecodeString(sealed[len(Prefix):])
	flipped := append([]byte(nil), raw...)
	flipped[len(flipped)-1] ^= 0x01
	cases := map[string]string{
		"подмена байта": Prefix + base64.StdEncoding.EncodeToString(flipped),
		"обрезано":      Prefix + base64.StdEncoding.EncodeToString(raw[:10]),
		"пусто":         Prefix,
		"не base64":     Prefix + "***",
		"без префикса":  example,
		"пустая строка": "",
		"только nonce":  Prefix + base64.StdEncoding.EncodeToString(raw[:12]),
		"nonce и тег 0": Prefix + base64.StdEncoding.EncodeToString(make([]byte, 28)),
	}
	for name, v := range cases {
		got, err := b.Open(v)
		if !errors.Is(err, ErrInvalid) || got != "" {
			t.Errorf("%s: Open = %q, %v; ждали ErrInvalid", name, got, err)
		}
	}
}

func TestOpen_OtherKey(t *testing.T) {
	b := newBox(t)
	key := make([]byte, KeySize)
	key[0] = 1
	other, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := b.Seal(example)
	if _, err := other.Open(sealed); !errors.Is(err, ErrInvalid) {
		t.Fatalf("чужой ключ: %v", err)
	}
}

func TestIsSealed_LegacyLookalike(t *testing.T) {
	for _, v := range []string{"", example, "v1:abc", "v1:", "v1:***"} {
		if IsSealed(v) {
			t.Errorf("IsSealed(%q) = true", v)
		}
	}
}

func TestParseKey(t *testing.T) {
	good := base64.StdEncoding.EncodeToString(make([]byte, KeySize))
	if _, err := ParseKey(" " + good + "\r\n"); err != nil {
		t.Fatalf("корректный ключ: %v", err)
	}
	for name, v := range map[string]string{
		"пусто":     "",
		"короткий":  base64.StdEncoding.EncodeToString(make([]byte, 16)),
		"не base64": "###",
	} {
		_, err := ParseKey(v)
		if err == nil {
			t.Errorf("%s: ошибки нет", name)
			continue
		}
		if strings.Contains(err.Error(), v) && v != "" {
			t.Errorf("%s: значение в тексте ошибки", name)
		}
	}
}

func TestBox_NoLeakInFormat(t *testing.T) {
	b := newBox(t)
	for _, s := range []string{fmt.Sprintf("%v", b), fmt.Sprintf("%+v", b), fmt.Sprintf("%#v", b), fmt.Sprintf("%s", b)} {
		if strings.Contains(s, "aead") || strings.Contains(s, "0x") {
			t.Errorf("печать раскрывает устройство: %q", s)
		}
	}
}

func TestGenerateKeyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret_key")
	if err := GenerateKeyFile(path); err != nil {
		t.Fatal(err)
	}
	b, err := LoadKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := b.Seal(example)
	if got, err := b.Open(sealed); err != nil || got != example {
		t.Fatalf("Open = %q, %v", got, err)
	}
	before, _ := os.ReadFile(path)
	if err := GenerateKeyFile(path); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("повтор: %v; ждали ErrKeyExists", err)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("существующий ключ перезаписан")
	}
}

func TestLoadKeyFile_Errors(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadKeyFile(filepath.Join(dir, "нет")); err == nil {
		t.Fatal("нет файла: ошибки нет")
	}
	bad := filepath.Join(dir, "bad")
	if err := os.WriteFile(bad, []byte("not-a-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadKeyFile(bad)
	if err == nil || strings.Contains(err.Error(), "not-a-key") {
		t.Fatalf("ошибка = %v", err)
	}
}
