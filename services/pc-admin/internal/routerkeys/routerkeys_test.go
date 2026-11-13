package routerkeys

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/secretbox"
)

func testBox(t *testing.T) *secretbox.Box {
	t.Helper()
	key := make([]byte, secretbox.KeySize)
	for i := range key {
		key[i] = byte(i + 1)
	}
	b, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestTypeFor(t *testing.T) {
	for in, want := range map[string]string{"7.14.3 (stable)": TypeEd25519, "7.1": TypeEd25519, "6.49.10 (long-term)": TypeRSA, "": TypeRSA, "x": TypeRSA} {
		if got := TypeFor(in); got != want {
			t.Errorf("TypeFor(%q) = %s, ожидалось %s", in, got, want)
		}
	}
}

func TestGenerateBothTypes(t *testing.T) {
	for _, typ := range []string{TypeEd25519, TypeRSA} {
		k, err := Generate(typ)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := Signer(k.PrivatePEM)
		if err != nil {
			t.Fatalf("%s: закрытый ключ не разобран: %v", typ, err)
		}
		// Открытый ключ совпадает со строкой для роутера и отпечатком.
		if got := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))); got != k.Authorized {
			t.Fatalf("%s: открытый ключ не совпал", typ)
		}
		if ssh.FingerprintSHA256(signer.PublicKey()) != k.Fingerprint || !strings.HasPrefix(k.Authorized, "ssh-") {
			t.Fatalf("%s: отпечаток %q", typ, k.Fingerprint)
		}
		if strings.ContainsAny(k.Authorized, "\n\r\"") {
			t.Fatalf("%s: в строке открытого ключа служебные символы", typ)
		}
	}
	if _, err := Generate("dsa"); err == nil {
		t.Fatal("неизвестный тип принят")
	}
}

func TestStoreRoundTripAndSealed(t *testing.T) {
	dir := t.TempDir()
	s := New(dir, testBox(t))
	k, err := Generate(TypeEd25519)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save("router-1", k.PrivatePEM); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "router-1.key"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "PRIVATE KEY") || !secretbox.IsSealed(strings.TrimSpace(string(raw))) {
		t.Fatal("закрытый ключ лежит в открытом виде")
	}
	signer, err := s.Load("router-1")
	if err != nil || ssh.FingerprintSHA256(signer.PublicKey()) != k.Fingerprint {
		t.Fatalf("чтение: %v", err)
	}
	if _, err := s.Load("router-2"); !errors.Is(err, ErrNoKey) {
		t.Fatalf("нет ключа: %v", err)
	}
	if err := s.Remove("router-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove("router-1"); err != nil {
		t.Fatalf("повторное удаление: %v", err)
	}
	if _, err := s.Load("router-1"); !errors.Is(err, ErrNoKey) {
		t.Fatalf("после удаления: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) != 0 {
		t.Fatalf("остались временные файлы: %v", left)
	}
}

func TestStoreRejectsPathTraversalAndUnconfigured(t *testing.T) {
	s := New(t.TempDir(), testBox(t))
	for _, id := range []string{"../x", `a\b`, "a/b", "", strings.Repeat("a", 65)} {
		if err := s.Save(id, "x"); err == nil {
			t.Errorf("идентификатор %q принят", id)
		}
	}
	if err := New("", testBox(t)).Save("r", "x"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("без каталога: %v", err)
	}
	if err := New(t.TempDir(), nil).Save("r", "x"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("без ключа шифрования: %v", err)
	}
	var nilStore *Store
	if nilStore.Available() {
		t.Fatal("nil-хранилище доступно")
	}
}

func TestOtherKeyCannotOpen(t *testing.T) {
	dir := t.TempDir()
	k, _ := Generate(TypeEd25519)
	if err := New(dir, testBox(t)).Save("r", k.PrivatePEM); err != nil {
		t.Fatal(err)
	}
	other := make([]byte, secretbox.KeySize)
	b2, _ := secretbox.New(other)
	if _, err := New(dir, b2).Load("r"); err == nil {
		t.Fatal("ключ расшифрован чужим ключом шифрования")
	}
}
