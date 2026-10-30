package doccache

import (
	"context"
	"testing"

	"bitrix-auto/services/video-access/internal/domain/bitrix"
)

type countingOCR struct{ calls int }

func (c *countingOCR) Name() string { return "fake-prep" }
func (c *countingOCR) RecognizeText(context.Context, []byte) ([]string, error) {
	c.calls++
	return []string{"страница"}, nil
}

func TestEvalCacheText(t *testing.T) {
	c, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ocr := &countingOCR{}
	ct := NewText(c, ocr)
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
	c.PutFile(ref, []byte("данные"))
	if data, ok := c.GetFile(ref); !ok || string(data) != "данные" {
		t.Fatalf("файл из кэша: %q %v", data, ok)
	}
}
