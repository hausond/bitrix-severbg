package main

import (
	"os"
	"path/filepath"
	"testing"

	"bitrix-auto/services/video-access/internal/domain/bitrix"
)

func TestReadWriteDealSet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "set.txt")
	if err := writeDealSet(path, []candidate{{deal: bitrix.Deal{ID: 12}}, {deal: bitrix.Deal{ID: 7}}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(mustRead(t, path), []byte("\n# комментарий\n12\n  9 \n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	ids, err := readDealSet(path)
	if err != nil || len(ids) != 3 || ids[0] != 12 || ids[1] != 7 || ids[2] != 9 {
		t.Fatalf("ids=%v err=%v", ids, err)
	}
	if err := os.WriteFile(path, []byte("abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readDealSet(path); err == nil {
		t.Fatal("строка не-ID должна быть ошибкой")
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
