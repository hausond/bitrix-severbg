package docs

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
)

// PassportResult — ФИО, распознанное на странице паспорта.
type PassportResult struct {
	Person   Person
	DocType  string // INTPASSPORT_2011, INTPASSPORT_1997, … или NONE
	MRZ      Person // ФИО из машиночитаемой зоны, если она прочиталась
	MRZValid bool   // контрольные суммы MRZ сошлись
}

// Recognized — ФИО найдено (фамилия и имя).
func (p PassportResult) Recognized() bool { return p.Person.Last != "" && p.Person.First != "" }

// PassportRecognizer распознаёт паспорт РФ. Реализации: RussianDocsOCR через
// локальный сервис (OCRService); позже — Yandex Vision OCR (модель passport).
// На вход — байты файла (картинка или PDF). Возвращает все найденные
// документы; пустой срез — паспорт не найден.
type PassportRecognizer interface {
	RecognizePassport(ctx context.Context, data []byte) ([]PassportResult, error)
}

// TextRecognizer — OCR произвольного документа (фото/скан выписки ЕГРН).
// Возвращает текст по страницам.
type TextRecognizer interface {
	RecognizeText(ctx context.Context, data []byte) ([]string, error)
	Name() string
}

// PDFTextExtractor — текстовый слой PDF без OCR.
type PDFTextExtractor interface {
	ExtractPDFText(ctx context.Context, data []byte) ([]string, error)
}

// ErrUnsupported — файл не удалось прочитать как изображение или PDF.
var ErrUnsupported = errors.New("формат файла не поддерживается")

// ErrServiceUnavailable — сервис распознавания не отвечает или движок не включён.
var ErrServiceUnavailable = errors.New("сервис распознавания недоступен")

// OCRService — клиент локального сервиса ocrsvc (ocrsvc/server.py).
// Данные уходят только на localhost: адрес проверяется в NewOCRService.
type OCRService struct {
	base   *url.URL
	engine string // движок OCR текста: tesseract | paddle
	prep   string // предобработка для Tesseract: basic (по умолчанию) | norm | adaptive
	layout string // раскладка текста Tesseract: auto (по умолчанию) | rows
	// maxSide — длинная сторона изображения для OCR текста, passportMaxSide —
	// для паспорта (px; 0 — без уменьшения): сервис уменьшает страницы перед
	// распознаванием.
	maxSide, passportMaxSide int
	http                     *http.Client
}

// Предобработка изображения перед Tesseract (ocrsvc, параметр prep).
var PrepModes = []string{"basic", "deskew", "norm", "adaptive"}

// WithPrep — копия клиента с другой предобработкой для Tesseract
// («» и basic — как раньше: только увеличение и оттенки серого).
func (s *OCRService) WithPrep(prep string) *OCRService {
	c := *s
	if prep == "basic" {
		prep = ""
	}
	c.prep = prep
	return &c
}

// NewOCRService создаёт клиента. baseURL должен указывать на 127.0.0.1/localhost:
// документы содержат персональные данные и не должны покидать машину.
func NewOCRService(baseURL, engine string, timeout time.Duration) (*OCRService, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("адрес сервиса распознавания %q: неверный формат", baseURL)
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
	default:
		return nil, fmt.Errorf("сервис распознавания должен быть на localhost, а не %s: документы не должны покидать машину", u.Hostname())
	}
	if engine == "" {
		engine = "tesseract"
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	// Без прокси: запросы к localhost не должны уходить через корпоративный прокси.
	tr := &http.Transport{Proxy: nil}
	return &OCRService{base: u, engine: engine, http: &http.Client{Timeout: timeout, Transport: tr}}, nil
}

// WithLayout — копия клиента с другой раскладкой текста Tesseract: rows —
// слова собираются в строки страницы по вертикали (подпись и значение
// таблицы рядом), «» и auto — как решит Tesseract.
func (s *OCRService) WithLayout(layout string) *OCRService {
	c := *s
	if layout == "auto" {
		layout = ""
	}
	c.layout = layout
	return &c
}

// WithMaxSide — копия клиента, уменьшающего страницы для OCR текста до
// длинной стороны px (0 — исходный размер).
func (s *OCRService) WithMaxSide(px int) *OCRService {
	c := *s
	c.maxSide = px
	return &c
}

// WithPassportMaxSide — то же для распознавания паспорта.
func (s *OCRService) WithPassportMaxSide(px int) *OCRService {
	c := *s
	c.passportMaxSide = px
	return &c
}

// Name — движок OCR текста (с предобработкой и раскладкой, если они не базовые).
func (s *OCRService) Name() string {
	name := s.engine
	if s.engine == "tesseract" {
		if s.prep != "" {
			name += "-" + s.prep
		}
		if s.layout != "" {
			name += "-" + s.layout
		}
	}
	if s.maxSide > 0 {
		name += "-" + strconv.Itoa(s.maxSide)
	}
	return name
}

// Health проверяет, что сервис запущен, и возвращает список движков.
func (s *OCRService) Health(ctx context.Context) ([]string, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.base.JoinPath("/readyz").String(), nil)
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w (%s): %v", ErrServiceUnavailable, s.base.Host, unwrapURLError(err))
	}
	defer resp.Body.Close()
	var h struct {
		Engines  []string `json:"engines"`
		Problems []string `json:"problems"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		return nil, fmt.Errorf("%w: неожиданный ответ /readyz", ErrServiceUnavailable)
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w (%s): нет /readyz — перезапустите ocrsvc (старая версия)", ErrServiceUnavailable, s.base.Host)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w (%s): не готов: %s", ErrServiceUnavailable, s.base.Host, strings.Join(h.Problems, "; "))
	}
	return h.Engines, nil
}

func (s *OCRService) post(ctx context.Context, op, path string, query url.Values, data []byte, out any) (err error) {
	started := time.Now()
	if st := StatsFrom(ctx); st != nil {
		defer func() {
			if err != nil && !errors.Is(err, ErrUnsupported) {
				st.Add(OCRStat{Op: op, Format: DetectFormat(data), Bytes: len(data), Elapsed: time.Since(started), Failed: true})
			}
		}()
	}
	u := s.base.JoinPath(path)
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := s.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrServiceUnavailable, unwrapURLError(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrServiceUnavailable, err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		switch resp.StatusCode {
		case http.StatusUnprocessableEntity:
			return fmt.Errorf("%w: %s", ErrUnsupported, e.Error)
		case http.StatusNotImplemented:
			return fmt.Errorf("%w: %s", ErrServiceUnavailable, e.Error)
		}
		return fmt.Errorf("сервис распознавания: HTTP %d: %s", resp.StatusCode, e.Error)
	}
	if st := StatsFrom(ctx); st != nil {
		st.Add(responseStat(op, data, body, time.Since(started)))
	}
	return json.Unmarshal(body, out)
}

// responseStat — замер по служебным полям ответа ocrsvc (время, размеры страниц).
func responseStat(op string, data, body []byte, elapsed time.Duration) OCRStat {
	var meta struct {
		MS      int `json:"ms"`
		LoadMS  int `json:"load_ms"`
		Retries int `json:"retries"`
		Images  []struct {
			W    int `json:"w"`
			H    int `json:"h"`
			SrcW int `json:"src_w"`
			SrcH int `json:"src_h"`
		} `json:"images"`
		Pages []json.RawMessage `json:"pages"`
	}
	_ = json.Unmarshal(body, &meta)
	st := OCRStat{Op: op, Format: DetectFormat(data), Bytes: len(data), Elapsed: elapsed,
		ServerMS: meta.MS, LoadMS: meta.LoadMS, Retries: meta.Retries, Pages: len(meta.Pages)}
	if len(meta.Images) > 0 {
		st.Pages = len(meta.Images)
	}
	for _, im := range meta.Images {
		src := float64(im.SrcW*im.SrcH) / 1e6
		st.SrcMPix += src
		st.MPix += float64(im.W*im.H) / 1e6
		st.MaxSrcMPix = max(st.MaxSrcMPix, src)
	}
	return st
}

// RecognizePassport — RussianDocsOCR (POST /v1/passport).
func (s *OCRService) RecognizePassport(ctx context.Context, data []byte) ([]PassportResult, error) {
	var resp struct {
		Documents []struct {
			DocType     string `json:"doc_type"`
			LastName    string `json:"last_name"`
			FirstName   string `json:"first_name"`
			MiddleName  string `json:"middle_name"`
			MRZ         string `json:"mrz"`
			MRZChecksum bool   `json:"mrz_checksum"`
		} `json:"documents"`
	}
	var q url.Values
	if s.passportMaxSide > 0 {
		q = url.Values{"max_side": {strconv.Itoa(s.passportMaxSide)}}
	}
	if err := s.post(ctx, OpPassport, "/v1/passport", q, data, &resp); err != nil {
		return nil, err
	}
	var out []PassportResult
	for _, d := range resp.Documents {
		r := PassportResult{
			Person:   Person{Last: d.LastName, First: d.FirstName, Middle: d.MiddleName},
			DocType:  d.DocType,
			MRZValid: d.MRZChecksum,
		}
		if p, ok := PersonFromMRZ(d.MRZ); ok {
			r.MRZ = p
		}
		out = append(out, r)
	}
	return out, nil
}

// RecognizeText — OCR текста выбранным движком (POST /v1/ocr?engine=…).
func (s *OCRService) RecognizeText(ctx context.Context, data []byte) ([]string, error) {
	var resp struct {
		Pages []string `json:"pages"`
	}
	q := url.Values{"engine": {s.engine}}
	if s.engine == "tesseract" {
		if s.prep != "" {
			q.Set("prep", s.prep)
		}
		if s.layout != "" {
			q.Set("layout", s.layout)
		}
	}
	if s.maxSide > 0 {
		q.Set("max_side", strconv.Itoa(s.maxSide))
	}
	if err := s.post(ctx, s.engine, "/v1/ocr", q, data, &resp); err != nil {
		return nil, err
	}
	return resp.Pages, nil
}

// ExtractPDFText — текстовый слой PDF (POST /v1/pdf/text).
func (s *OCRService) ExtractPDFText(ctx context.Context, data []byte) ([]string, error) {
	var resp struct {
		Pages []string `json:"pages"`
	}
	if err := s.post(ctx, OpPDFText, "/v1/pdf/text", nil, data, &resp); err != nil {
		return nil, err
	}
	return resp.Pages, nil
}

func unwrapURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
