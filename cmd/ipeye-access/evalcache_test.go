package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"ipeye-access/internal/bitrix"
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

type countingOCR struct{ calls int }

func (c *countingOCR) Name() string { return "fake-prep" }
func (c *countingOCR) RecognizeText(context.Context, []byte) ([]string, error) {
	c.calls++
	return []string{"страница"}, nil
}

func TestEvalCacheText(t *testing.T) {
	c, err := newEvalCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ocr := &countingOCR{}
	ct := cachedText{c, ocr}
	for i := 0; i < 2; i++ {
		pages, err := ct.RecognizeText(context.Background(), []byte("файл"))
		if err != nil || len(pages) != 1 || pages[0] != "страница" {
			t.Fatalf("pages=%v err=%v", pages, err)
		}
	}
	if ocr.calls != 1 {
		t.Fatalf("OCR вызван %d раз, ожидался 1 (второй — из кэша)", ocr.calls)
	}
	ref := bitrix.FileRef{ID: 5, Field: "UF_X"}
	c.putFile(ref, []byte("данные"))
	if data, ok := c.getFile(ref); !ok || string(data) != "данные" {
		t.Fatalf("файл из кэша: %q %v", data, ok)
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
