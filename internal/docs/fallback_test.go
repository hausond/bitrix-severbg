package docs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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

func TestOCRServiceMaxSideAndStats(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Write([]byte(`{"pages":["текст"],"ms":1500,"load_ms":200,"images":[{"page":0,"src_w":4000,"src_h":3000,"w":2000,"h":1500}]}`))
	}))
	defer srv.Close()
	svc, err := NewOCRService(srv.URL, "tesseract", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	svc = svc.WithMaxSide(2000)
	if svc.Name() != "tesseract-2000" {
		t.Fatalf("Name = %q", svc.Name())
	}
	st := &Stats{}
	if _, err := svc.RecognizeText(WithStats(context.Background(), st), []byte("%PDF-1.4 test file")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotQuery, "max_side=2000") {
		t.Fatalf("запрос %q без max_side", gotQuery)
	}
	items := st.Items()
	if len(items) != 1 {
		t.Fatalf("замеров %d", len(items))
	}
	s := items[0]
	if s.Op != OpTesseract || s.Format != FormatPDF || s.Pages != 1 || s.SrcMPix != 12 || s.MPix != 3 || s.ServerMS != 1500 || s.LoadMS != 200 {
		t.Fatalf("замер %+v", s)
	}
}
