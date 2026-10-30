package documentsgw

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/video-access/internal/domain/docs"
)

const testToken = "example-token-documents-0001"

// fakeDocuments — сервис documents на httptest: проверяет токен и тело, отвечает status/body.
type fakeDocuments struct {
	t       *testing.T
	status  int
	body    string
	gotPath string
	gotRaw  string // query
	gotBody string
}

func (f *fakeDocuments) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"type":"about:blank","title":"Требуется авторизация","status":401,"code":"unauthorized"}`)
		return
	}
	b, _ := io.ReadAll(r.Body)
	f.gotPath, f.gotRaw, f.gotBody = r.URL.Path, r.URL.RawQuery, string(b)
	if r.Method == http.MethodPost && r.Header.Get("Content-Type") != "application/octet-stream" {
		f.t.Errorf("Content-Type = %q", r.Header.Get("Content-Type"))
	}
	ct := "application/json"
	if f.status >= 400 {
		ct = "application/problem+json"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(f.status)
	_, _ = io.WriteString(w, f.body)
}

func newTest(t *testing.T, status int, body string) (*Client, *fakeDocuments) {
	t.Helper()
	f := &fakeDocuments{t: t, status: status, body: body}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := New(Options{BaseURL: srv.URL, Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	return c, f
}

func TestNew_Validation(t *testing.T) {
	cases := []struct {
		name string
		opts Options
	}{
		{"bad_url", Options{BaseURL: "127.0.0.1:8010", Token: testToken}},
		{"no_token", Options{BaseURL: "http://127.0.0.1:8010"}},
		{"timeout_too_long", Options{BaseURL: "http://127.0.0.1:8010", Token: testToken, Timeout: 6 * time.Minute}},
		{"bad_engine", Options{BaseURL: "http://127.0.0.1:8010", Token: testToken, Engine: "easyocr"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(tc.opts)
			if err == nil {
				t.Fatal("ожидалась ошибка")
			}
			if strings.Contains(err.Error(), testToken) {
				t.Errorf("токен в ошибке: %v", err)
			}
		})
	}
}

func TestRecognizePassport_NullsAndParams(t *testing.T) {
	c, f := newTest(t, 200, `{"documents":[
		{"page":0,"doc_type":"INTPASSPORT_2011","last_name":"Тестов","first_name":"Учебный","middle_name":null,
		 "mrz":null,"quality":{}},
		{"page":0,"doc_type":"NONE","last_name":null,"first_name":null,"middle_name":null,"mrz":null,"quality":{}}],
		"images":[{"page":0,"src_w":4000,"src_h":3000,"w":1600,"h":1200}],"load_ms":5,"ms":900}`)
	got, err := c.WithPassportMaxSide(1600).RecognizePassport(context.Background(), []byte("jpeg"))
	if err != nil {
		t.Fatal(err)
	}
	if f.gotPath != "/v1/passport" || f.gotRaw != "max_side=1600" || f.gotBody != "jpeg" {
		t.Errorf("запрос %s?%s тело %q", f.gotPath, f.gotRaw, f.gotBody)
	}
	if len(got) != 2 {
		t.Fatalf("документов %d", len(got))
	}
	want := docs.Person{Last: "Тестов", First: "Учебный"}
	if got[0].Person != want || got[0].DocType != "INTPASSPORT_2011" || got[0].MRZValid {
		t.Errorf("первый документ: %+v", got[0])
	}
	if got[1].Recognized() || got[1].DocType != "NONE" {
		t.Errorf("второй документ: %+v", got[1])
	}
}

func TestRecognizePassport_Empty(t *testing.T) {
	c, f := newTest(t, 200, `{"documents":[],"images":[],"load_ms":0,"ms":1}`)
	got, err := c.RecognizePassport(context.Background(), []byte("x"))
	if err != nil || got != nil {
		t.Fatalf("got %v, %v", got, err)
	}
	if f.gotRaw != "" {
		t.Errorf("без max_side query должен быть пустым: %q", f.gotRaw)
	}
}

func TestRecognizeText_Query(t *testing.T) {
	cases := []struct {
		name  string
		build func(*Client) *Client
		want  string
		label string
	}{
		{"defaults", func(c *Client) *Client { return c.WithPrep("basic").WithLayout("auto") }, "engine=tesseract", "tesseract"},
		{"prep_layout_side", func(c *Client) *Client { return c.WithPrep("norm").WithLayout("rows").WithMaxSide(2500) },
			"engine=tesseract&layout=rows&max_side=2500&prep=norm", "tesseract-norm-rows-2500"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, f := newTest(t, 200, `{"pages":["стр 1","стр 2"],"images":[],"load_ms":0,"retries":1,"ms":3}`)
			r := tc.build(c)
			pages, err := r.RecognizeText(context.Background(), []byte("png"))
			if err != nil {
				t.Fatal(err)
			}
			if f.gotPath != "/v1/ocr" || f.gotRaw != tc.want {
				t.Errorf("запрос %s?%s, want ?%s", f.gotPath, f.gotRaw, tc.want)
			}
			if len(pages) != 2 || pages[1] != "стр 2" {
				t.Errorf("страницы: %q", pages)
			}
			if r.Name() != tc.label {
				t.Errorf("Name() = %q, want %q", r.Name(), tc.label)
			}
		})
	}
}

func TestRecognizeText_PaddleIgnoresTesseractParams(t *testing.T) {
	f := &fakeDocuments{t: t, status: 200, body: `{"pages":[""],"images":[],"load_ms":0,"ms":3}`}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c, err := New(Options{BaseURL: srv.URL, Token: testToken, Engine: "paddle"})
	if err != nil {
		t.Fatal(err)
	}
	r := c.WithPrep("norm").WithMaxSide(2000)
	if _, err := r.RecognizeText(context.Background(), []byte("png")); err != nil {
		t.Fatal(err)
	}
	if f.gotRaw != "engine=paddle&max_side=2000" || r.Name() != "paddle-2000" {
		t.Errorf("query %q, name %q", f.gotRaw, r.Name())
	}
}

func TestExtractPDFText(t *testing.T) {
	c, f := newTest(t, 200, `{"pages":["слой"],"page_count":12,"ms":40}`)
	pages, err := c.ExtractPDFText(context.Background(), []byte("%PDF-"))
	if err != nil || len(pages) != 1 || pages[0] != "слой" || f.gotPath != "/v1/pdf/text" {
		t.Fatalf("pages %q, err %v, path %s", pages, err, f.gotPath)
	}
}

func TestErrors(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		body        string
		unsupported bool
		unavailable bool
	}{
		{"bad_file", 400, `{"type":"about:blank","title":"Неверный запрос","status":400,"code":"validation_failed",` +
			`"detail":"изображение не читается: UnidentifiedImageError","param":"body"}`, true, false},
		{"engine_disabled", 400, `{"type":"about:blank","title":"Неверный запрос","status":400,` +
			`"code":"validation_failed","detail":"движок paddle не включён в этом процессе","param":"engine"}`, false, true},
		{"too_large", 413, `{"type":"about:blank","title":"Файл слишком большой","status":413,` +
			`"code":"payload_too_large","detail":"файл больше 40 МБ","param":"body"}`, false, false},
		{"internal", 500, `{"type":"about:blank","title":"Внутренняя ошибка","status":500,"code":"internal",` +
			`"detail":"RuntimeError"}`, false, false},
		{"not_json", 502, `bad gateway`, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTest(t, tc.status, tc.body)
			_, err := c.RecognizeText(context.Background(), []byte("x"))
			if err == nil {
				t.Fatal("ожидалась ошибка")
			}
			if errors.Is(err, docs.ErrUnsupported) != tc.unsupported || errors.Is(err, docs.ErrServiceUnavailable) != tc.unavailable {
				t.Errorf("ошибка %v: unsupported=%v unavailable=%v", err, errors.Is(err, docs.ErrUnsupported), errors.Is(err, docs.ErrServiceUnavailable))
			}
		})
	}
}

func TestUnauthorized(t *testing.T) {
	f := &fakeDocuments{t: t, status: 200}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c, err := New(Options{BaseURL: srv.URL, Token: "example-token-other"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.ExtractPDFText(context.Background(), []byte("%PDF-"))
	if !errors.Is(err, docs.ErrServiceUnavailable) || strings.Contains(err.Error(), "example-token") {
		t.Fatalf("ошибка %v", err)
	}
}

func TestNetworkErrorIsUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c, err := New(Options{BaseURL: url, Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.RecognizePassport(context.Background(), []byte("x")); !errors.Is(err, docs.ErrServiceUnavailable) {
		t.Fatalf("ошибка %v", err)
	}
	if _, err := c.Health(context.Background()); !errors.Is(err, docs.ErrServiceUnavailable) {
		t.Fatalf("Health: %v", err)
	}
}

func TestHealth(t *testing.T) {
	c, f := newTest(t, 200, `{"status":"ok","engines":["passport","pdf","tesseract"]}`)
	engines, err := c.Health(context.Background())
	if err != nil || strings.Join(engines, ",") != "passport,pdf,tesseract" || f.gotPath != "/readyz" {
		t.Fatalf("engines %v, err %v, path %s", engines, err, f.gotPath)
	}
	c, _ = newTest(t, 503, `{"status":"unavailable","engines":["tesseract"],"problems":["не найден исполняемый файл Tesseract"]}`)
	_, err = c.Health(context.Background())
	if !errors.Is(err, docs.ErrServiceUnavailable) || !strings.Contains(err.Error(), "Tesseract") {
		t.Fatalf("ошибка %v", err)
	}
}

func TestStats(t *testing.T) {
	c, _ := newTest(t, 200, `{"pages":["a"],"images":[{"page":0,"src_w":4000,"src_h":3000,"w":2000,"h":1500}],`+
		`"load_ms":7,"retries":1,"ms":1200}`)
	st := &docs.Stats{}
	ctx := docs.WithStats(context.Background(), st)
	if _, err := c.RecognizeText(ctx, []byte{0xFF, 0xD8, 0xFF, 0xE0}); err != nil {
		t.Fatal(err)
	}
	got := st.Items()
	if len(got) != 1 || got[0].Op != "tesseract" || got[0].ServerMS != 1200 || got[0].LoadMS != 7 || got[0].Retries != 1 ||
		got[0].Pages != 1 || got[0].SrcMPix != 12 || got[0].MPix != 3 {
		t.Fatalf("замер %+v", got)
	}
}
