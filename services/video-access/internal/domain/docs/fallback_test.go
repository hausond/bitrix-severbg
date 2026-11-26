package docs

import (
	"context"
	"strings"
	"testing"
)

// Все ФИО и адреса в тестах выдуманы.

// mapOCR — запасной OCR: текст по содержимому файла, с учётом вызовов.
type mapOCR struct {
	texts map[string]string
	calls []string
}

func (f *mapOCR) Name() string { return "fake" }

func (f *mapOCR) RecognizeText(_ context.Context, data []byte) ([]string, error) {
	f.calls = append(f.calls, string(data))
	return []string{f.texts[string(data)]}, nil
}

// egrnNoOwners — первая страница выписки: адрес есть, раздела 2 нет.
var egrnNoOwners = egrnModern[:strings.Index(egrnModern, "Раздел 2")]

const contractText = `ДОГОВОР НАЙМА ЖИЛОГО ПОМЕЩЕНИЯ № 1
г. Тестоград
Наймодатель Пробный Олег Петрович и наниматель Тестов Иван Иванович заключили договор`

// fallbackCase — работающая копия набора файлов: RunFallback затирает Data.
func fallbackCase() ([]string, []FallbackFile, *mapOCR) {
	files := []FallbackFile{
		{Data: []byte("contract"), Text: contractText},
		{Data: []byte("noise"), Text: "неразборчиво"},
		{Data: []byte("page1"), Text: egrnNoOwners},
	}
	fb := &mapOCR{texts: map[string]string{
		"contract": contractText,
		"noise":    "неразборчиво",
		"page1":    egrnModern, // запасной OCR прочитал и правообладателей
	}}
	return []string{contractText, "неразборчиво", egrnNoOwners}, files, fb
}

// TestRunFallbackClearsFileData: байты файлов освобождаются сразу после
// распознавания, а не держатся до возврата (в сделке может быть несколько сканов).
func TestRunFallbackClearsFileData(t *testing.T) {
	texts, files, _ := fallbackCase()
	p := &Processor{Fallback: &mapOCR{texts: map[string]string{}}}
	if _, err := p.RunFallback(context.Background(), texts, files, nil); err != nil {
		t.Fatal(err)
	}
	for i, f := range files {
		if f.Data != nil {
			t.Errorf("файл %d: данные не освобождены", i)
		}
	}
}

func TestRunFallbackStopsWhenEnough(t *testing.T) {
	texts, files, fb := fallbackCase()
	p := &Processor{Fallback: fb}
	in := CheckInput{Passports: []PassportResult{{Person: Person{Last: "Пробная", First: "Анна", Middle: "Сергеевна"}}}}
	res, err := p.RunFallback(context.Background(), texts, files, FallbackEnough(in, DefaultCheckConfig()))
	if err != nil {
		t.Fatal(err)
	}
	// Выписка — первой, после неё перечитывать нечего.
	if res.Files != 1 || len(fb.calls) != 1 || fb.calls[0] != "page1" {
		t.Fatalf("перечитано %d файлов (%v), ожидался один page1", res.Files, fb.calls)
	}
	if len(res.EGRN.Owners) != 2 || !res.EGRN.AddressFound {
		t.Fatalf("разбор: правообладателей %d, адрес %v", len(res.EGRN.Owners), res.EGRN.AddressFound)
	}
}

func TestRunFallbackContinuesOnMismatch(t *testing.T) {
	texts, files, fb := fallbackCase()
	p := &Processor{Fallback: fb}
	// ФИО паспорта нет среди правообладателей — запасной OCR читает все файлы.
	in := CheckInput{Passports: []PassportResult{{Person: Person{Last: "Другова", First: "Вера", Middle: "Павловна"}}}}
	res, err := p.RunFallback(context.Background(), texts, files, FallbackEnough(in, DefaultCheckConfig()))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"page1", "noise", "contract"}; strings.Join(fb.calls, ",") != strings.Join(want, ",") || res.Files != 3 {
		t.Fatalf("порядок %v, ожидался %v", fb.calls, want)
	}
}

func TestRunFallbackAllAndNotNeeded(t *testing.T) {
	texts, files, fb := fallbackCase()
	p := &Processor{Fallback: fb}
	if res, _ := p.RunFallback(context.Background(), texts, files, nil); res.Files != 3 {
		t.Fatalf("без условия остановки перечитано %d файлов, ожидалось 3", res.Files)
	}
	fb.calls = nil
	res, _ := p.RunFallback(context.Background(), []string{egrnModern}, files, nil)
	if res.Files != 0 || len(fb.calls) != 0 {
		t.Fatalf("главное уже найдено, а перечитано %d файлов", res.Files)
	}
}
