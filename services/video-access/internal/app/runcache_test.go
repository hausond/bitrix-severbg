package app

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"bitrix-auto/services/video-access/internal/doccache"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/docs"
)

// countingPortal считает обращения к «порталу».
type countingPortal struct {
	listed, contacts, downloads int
}

func (f *countingPortal) ListDeals(_ context.Context, _ bitrix.DealQuery, _ func(bitrix.Deal) bool) error {
	f.listed++
	return nil
}

func (f *countingPortal) GetContact(_ context.Context, id int64) (bitrix.Contact, error) {
	f.contacts++
	return bitrix.Contact{ID: id, Name: "Тест"}, nil
}

func (f *countingPortal) DownloadFile(_ context.Context, ref bitrix.FileRef, _ int64) (bitrix.File, error) {
	f.downloads++
	return bitrix.File{Ref: ref, Data: []byte("0123456789")}, nil
}

func TestCachedPortal(t *testing.T) {
	ctx := context.Background()
	cache, err := openRunCache(filepath.Join(t.TempDir(), "cache"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &countingPortal{}
	p := cachedPortal{Portal: fake, cache: cache}
	ref := bitrix.FileRef{Field: "UF_TEST", ID: 77}

	for i := 0; i < 3; i++ {
		f, err := p.DownloadFile(ctx, ref, 1<<20)
		if err != nil || string(f.Data) != "0123456789" || f.Ref != ref {
			t.Fatalf("файл: %+v %v", f, err)
		}
		c, err := p.GetContact(ctx, 5)
		if err != nil || c.ID != 5 || c.Name != "Тест" {
			t.Fatalf("контакт: %+v %v", c, err)
		}
		if err := p.ListDeals(ctx, bitrix.DealQuery{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if fake.downloads != 1 || fake.contacts != 1 {
		t.Errorf("к порталу: файлов %d, контактов %d (ожидалось по одному)", fake.downloads, fake.contacts)
	}
	if fake.listed != 3 {
		t.Errorf("сделки всегда читаются с портала: %d", fake.listed)
	}

	// Предел размера действует и на файл из кэша.
	if _, err := p.DownloadFile(ctx, ref, 5); !errors.Is(err, bitrix.ErrFileTooLarge) {
		t.Errorf("файл из кэша больше предела: %v", err)
	}
}

// Ключи кэша общие с evaluate: распознанное там берётся и в run.
func TestWrapProcessor_SharesCacheWithEvaluate(t *testing.T) {
	ctx := context.Background()
	cache, err := openRunCache(filepath.Join(t.TempDir(), "cache"))
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("%PDF-fake")
	// Как у evaluate: тексты — под ключом dataKey(data, "ocr-"+Name()).
	cache.PutJSON("text", doccache.DataKey(data, "ocr-tess"), []string{"страница"})

	next := &countingText{name: "tess"}
	proc := &docs.Processor{OCR: next, Passport: stubPassport{}, PDF: stubPDF{}}
	wrapProcessor(proc, stubPDF{}, cache, "passport")

	pages, err := proc.OCR.RecognizeText(ctx, data)
	if err != nil || len(pages) != 1 || pages[0] != "страница" || next.calls != 0 {
		t.Fatalf("из кэша: %v %v, вызовов движка %d", pages, err, next.calls)
	}
	other := []byte("другой файл")
	if _, err := proc.OCR.RecognizeText(ctx, other); err != nil || next.calls != 1 {
		t.Fatalf("новый файл: %v, вызовов %d", err, next.calls)
	}
	if _, err := proc.OCR.RecognizeText(ctx, other); err != nil || next.calls != 1 {
		t.Fatalf("повтор того же файла идёт из кэша: %v, вызовов %d", err, next.calls)
	}
	if proc.Fallback != nil {
		t.Error("запасной OCR не должен появиться из ничего")
	}
}

type countingText struct {
	name  string
	calls int
}

func (c *countingText) Name() string { return c.name }
func (c *countingText) RecognizeText(context.Context, []byte) ([]string, error) {
	c.calls++
	return []string{"распознано"}, nil
}

type stubPassport struct{}

func (stubPassport) RecognizePassport(context.Context, []byte) ([]docs.PassportResult, error) {
	return nil, nil
}

type stubPDF struct{}

func (stubPDF) ExtractPDFText(context.Context, []byte) ([]string, error) { return nil, nil }

func TestOpenRunCache_NeedsDir(t *testing.T) {
	if _, err := openRunCache(""); !errors.Is(err, errCacheDir) {
		t.Errorf("пустой каталог: %v", err)
	}
}
