package documentsgw

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	dgw "bitrix-auto/clients/go/documents"

	"ipeye-access/internal/docs"
)

// MaxTimeout — предел срока одного запроса к сервису (стандарт §7: распознавание — до 300 с).
const MaxTimeout = 5 * time.Minute

// maxResponseBytes — предел читаемого ответа (тексты страниц), как у старого клиента.
const maxResponseBytes = 32 << 20

// Options — настройки клиента сервиса documents.
type Options struct {
	BaseURL string // VIDEO_ACCESS_DOCUMENTS_URL (или …_PADDLE_URL), например http://127.0.0.1:8010
	Token   string // VIDEO_ACCESS_DOCUMENTS_TOKEN — секрет, не логировать
	// Engine — движок OCR текста: tesseract (по умолчанию) | paddle.
	Engine string
	// Timeout — срок одного запроса (documents.ocr_timeout); 0 — MaxTimeout, больше MaxTimeout — ошибка.
	Timeout    time.Duration
	HTTPClient *http.Client // для тестов; nil — новый клиент с Timeout
}

// Client — распознавание через сервис documents. Безопасен для горутин; With… —
// копии с другими параметрами (как у docs.OCRService).
type Client struct {
	api    *dgw.Client
	host   string
	engine string // движок OCR текста: tesseract | paddle
	prep   string // предобработка Tesseract: "" (настройка сервиса, basic) | deskew | norm | adaptive
	layout string // раскладка Tesseract: "" (auto) | rows
	// maxSide — длинная сторона страниц для OCR текста, passportMaxSide — для
	// паспорта (px; 0 — без уменьшения).
	maxSide, passportMaxSide int
}

// New создаёт клиента. Токен в ошибки не попадает.
func New(o Options) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(o.BaseURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("адрес documents: ожидается http(s)://хост:порт (VIDEO_ACCESS_DOCUMENTS_URL)")
	}
	token := strings.TrimSpace(o.Token)
	if token == "" {
		return nil, errors.New("не задан токен documents (VIDEO_ACCESS_DOCUMENTS_TOKEN)")
	}
	switch {
	case o.Timeout <= 0:
		o.Timeout = MaxTimeout
	case o.Timeout > MaxTimeout:
		return nil, fmt.Errorf("срок запроса к documents %s больше %s (documents.ocr_timeout)", o.Timeout, MaxTimeout)
	}
	if o.Engine == "" {
		o.Engine = "tesseract"
	}
	if o.Engine != "tesseract" && o.Engine != "paddle" {
		return nil, fmt.Errorf("движок OCR текста: ожидается tesseract или paddle, получено %q", o.Engine)
	}
	if o.HTTPClient == nil {
		// Без прокси: сервис — во внутренней сети, документы не должны уходить через прокси.
		o.HTTPClient = &http.Client{Timeout: o.Timeout, Transport: &http.Transport{Proxy: nil}}
	}
	api, err := dgw.NewClient(strings.TrimSuffix(u.String(), "/"), dgw.WithHTTPClient(o.HTTPClient),
		dgw.WithRequestEditorFn(func(_ context.Context, req *http.Request) error {
			req.Header.Set("Authorization", "Bearer "+token)
			return nil
		}))
	if err != nil {
		return nil, fmt.Errorf("клиент documents: %w", err)
	}
	return &Client{api: api, host: u.Host, engine: o.Engine}, nil
}

// WithPrep — копия клиента с другой предобработкой для Tesseract («» и basic — базовая).
func (c *Client) WithPrep(prep string) *Client {
	cp := *c
	if prep == "basic" {
		prep = ""
	}
	cp.prep = prep
	return &cp
}

// WithLayout — копия клиента с другой раскладкой текста Tesseract («» и auto — как решит Tesseract).
func (c *Client) WithLayout(layout string) *Client {
	cp := *c
	if layout == "auto" {
		layout = ""
	}
	cp.layout = layout
	return &cp
}

// WithMaxSide — копия клиента, уменьшающего страницы для OCR текста до длинной стороны px.
func (c *Client) WithMaxSide(px int) *Client {
	cp := *c
	cp.maxSide = px
	return &cp
}

// WithPassportMaxSide — то же для распознавания паспорта.
func (c *Client) WithPassportMaxSide(px int) *Client {
	cp := *c
	cp.passportMaxSide = px
	return &cp
}

// Name — движок OCR текста с параметрами, как у docs.OCRService (ключ кэша распознавания).
func (c *Client) Name() string {
	name := c.engine
	if c.engine == "tesseract" {
		if c.prep != "" {
			name += "-" + c.prep
		}
		if c.layout != "" {
			name += "-" + c.layout
		}
	}
	if c.maxSide > 0 {
		name += "-" + strconv.Itoa(c.maxSide)
	}
	return name
}

// Health проверяет готовность сервиса (GET /readyz) и возвращает включённые движки.
func (c *Client) Health(ctx context.Context) ([]string, error) {
	resp, err := c.api.GetReadyz(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w (%s): %v", docs.ErrServiceUnavailable, c.host, unwrapURLError(err))
	}
	defer resp.Body.Close()
	var r dgw.Readiness
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r); err != nil {
		return nil, fmt.Errorf("%w (%s): неожиданный ответ /readyz (HTTP %d)", docs.ErrServiceUnavailable, c.host, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		var problems []string
		if r.Problems != nil {
			problems = *r.Problems
		}
		return nil, fmt.Errorf("%w (%s): не готов: %s", docs.ErrServiceUnavailable, c.host, strings.Join(problems, "; "))
	}
	engines := make([]string, 0, len(r.Engines))
	for _, e := range r.Engines {
		engines = append(engines, string(e))
	}
	return engines, nil
}

// RecognizePassport — RussianDocsOCR (POST /v1/passport).
func (c *Client) RecognizePassport(ctx context.Context, data []byte) ([]docs.PassportResult, error) {
	params := &dgw.RecognizePassportParams{}
	if c.passportMaxSide > 0 {
		params.MaxSide = &c.passportMaxSide
	}
	var resp dgw.PassportResult
	started := time.Now()
	err := c.call(ctx, docs.OpPassport, data, func(ctx context.Context, body io.Reader) (*http.Response, error) {
		return c.api.RecognizePassportWithBody(ctx, params, "application/octet-stream", body)
	}, &resp)
	if err != nil {
		return nil, err
	}
	addStat(ctx, docs.OpPassport, data, time.Since(started), meta{ms: resp.Ms, loadMS: resp.LoadMs, images: resp.Images})
	out := make([]docs.PassportResult, 0, len(resp.Documents))
	for _, d := range resp.Documents {
		r := docs.PassportResult{
			Person:  docs.Person{Last: deref(d.LastName), First: deref(d.FirstName), Middle: deref(d.MiddleName)},
			DocType: d.DocType,
		}
		if d.MrzChecksum != nil {
			r.MRZValid = *d.MrzChecksum
		}
		if p, ok := docs.PersonFromMRZ(deref(d.Mrz)); ok {
			r.MRZ = p
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// RecognizeText — OCR текста выбранным движком (POST /v1/ocr?engine=…).
func (c *Client) RecognizeText(ctx context.Context, data []byte) ([]string, error) {
	engine := dgw.RecognizeTextParamsEngine(c.engine)
	params := &dgw.RecognizeTextParams{Engine: &engine}
	if c.engine == "tesseract" {
		if c.prep != "" {
			prep := dgw.RecognizeTextParamsPrep(c.prep)
			params.Prep = &prep
		}
		if c.layout != "" {
			layout := dgw.RecognizeTextParamsLayout(c.layout)
			params.Layout = &layout
		}
	}
	if c.maxSide > 0 {
		params.MaxSide = &c.maxSide
	}
	var resp dgw.OCRResult
	started := time.Now()
	err := c.call(ctx, c.engine, data, func(ctx context.Context, body io.Reader) (*http.Response, error) {
		return c.api.RecognizeTextWithBody(ctx, params, "application/octet-stream", body)
	}, &resp)
	if err != nil {
		return nil, err
	}
	m := meta{ms: resp.Ms, loadMS: resp.LoadMs, images: resp.Images, pages: len(resp.Pages)}
	if resp.Retries != nil {
		m.retries = *resp.Retries
	}
	addStat(ctx, c.engine, data, time.Since(started), m)
	return resp.Pages, nil
}

// ExtractPDFText — текстовый слой PDF (POST /v1/pdf/text).
func (c *Client) ExtractPDFText(ctx context.Context, data []byte) ([]string, error) {
	var resp dgw.PDFTextResult
	started := time.Now()
	err := c.call(ctx, docs.OpPDFText, data, func(ctx context.Context, body io.Reader) (*http.Response, error) {
		return c.api.ExtractPDFTextWithBody(ctx, &dgw.ExtractPDFTextParams{}, "application/octet-stream", body)
	}, &resp)
	if err != nil {
		return nil, err
	}
	addStat(ctx, docs.OpPDFText, data, time.Since(started), meta{ms: resp.Ms, pages: len(resp.Pages)})
	return resp.Pages, nil
}

// call отправляет файл и разбирает ответ: 200 — в out, иначе — ошибка docs (см. doc.go).
func (c *Client) call(ctx context.Context, op string, data []byte,
	do func(ctx context.Context, body io.Reader) (*http.Response, error), out any,
) (err error) {
	started := time.Now()
	defer func() {
		if err != nil && !errors.Is(err, docs.ErrUnsupported) {
			if st := docs.StatsFrom(ctx); st != nil {
				st.Add(docs.OCRStat{Op: op, Format: docs.DetectFormat(data), Bytes: len(data), Elapsed: time.Since(started), Failed: true})
			}
		}
	}()
	resp, err := do(ctx, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("%w: %v", docs.ErrServiceUnavailable, unwrapURLError(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("%w: %v", docs.ErrServiceUnavailable, err)
	}
	if resp.StatusCode != http.StatusOK {
		return responseError(resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("сервис распознавания: неожиданный ответ: %w", err)
	}
	return nil
}

// responseError переводит problem+json в ошибку docs. В тексте — код, параметр и
// detail сервиса (тип исключения или что не так с запросом), без данных документа.
func responseError(status int, body []byte) error {
	var p dgw.ProblemDetails
	_ = json.Unmarshal(body, &p)
	detail, param := deref(p.Detail), deref(p.Param)
	switch {
	case status == http.StatusBadRequest && param == "body":
		return fmt.Errorf("%w: %s", docs.ErrUnsupported, detail)
	case status == http.StatusBadRequest:
		// Движок не включён или параметр не принят — ошибка настройки, не файла жильца.
		return fmt.Errorf("%w: запрос отклонён (%s): %s", docs.ErrServiceUnavailable, param, detail)
	case status == http.StatusUnauthorized:
		return fmt.Errorf("%w: токен не принят (VIDEO_ACCESS_DOCUMENTS_TOKEN)", docs.ErrServiceUnavailable)
	}
	if p.Code != "" {
		return fmt.Errorf("сервис распознавания: HTTP %d %s: %s", status, p.Code, detail)
	}
	return fmt.Errorf("сервис распознавания: HTTP %d", status)
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func unwrapURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
