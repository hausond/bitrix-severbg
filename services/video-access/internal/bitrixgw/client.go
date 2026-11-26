package bitrixgw

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	bgw "bitrix-auto/clients/go/bitrix-gateway"

	"bitrix-auto/services/video-access/internal/domain/actions"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
)

// Caller — имя вызывающего в ключах идемпотентности (как токен BITRIX_GW_TOKEN_VIDEO_ACCESS).
const Caller = "video-access"

// pageSize — размер страницы списков шлюза (максимум контракта): меньше HTTP-запросов,
// обращений к порталу столько же (шлюз читает страницы портала по 50).
const pageSize = 500

// Options — настройки клиента шлюза.
type Options struct {
	BaseURL string // VIDEO_ACCESS_BITRIX_GW_URL, например http://127.0.0.1:8083
	Token   string // VIDEO_ACCESS_BITRIX_GW_TOKEN — секрет, не логировать
	// Timeout — срок одного запроса к шлюзу (шлюз сам повторяет чтение и ждёт очередь
	// общего лимита, поэтому срок больше обычных 10 с); по умолчанию 5 мин.
	Timeout time.Duration
	// DownloadTimeout — срок скачивания файла; по умолчанию 15 мин.
	DownloadTimeout time.Duration
	// MaxAttempts — попыток чтения при 429, 502 и сетевых ошибках; по умолчанию 4.
	MaxAttempts int
	// RetryBaseDelay — первая пауза перед повтором чтения, если шлюз не прислал Retry-After.
	RetryBaseDelay time.Duration
	HTTPClient     *http.Client // для тестов; nil — новый клиент без общего таймаута
	Logger         *slog.Logger
}

// Client — источник данных Битрикс24 через bitrix-gateway: реализует
// workflow.Portal, actions.DealWriter и справочники, которые читает run.
// Безопасен для горутин.
type Client struct {
	api  *bgw.Client
	opts Options
	log  *slog.Logger
	// files — сделка файла: ссылки на файлы шлюз не отдаёт, скачивание идёт по
	// (сделка, поле, файл); сделку запоминаем при чтении сделок. Размер ограничен
	// (fileDealsMax): скачивают только недавно прочитанные файлы, старые записи
	// вытесняются, чтобы карта не росла при долгой работе.
	files *fileDeals
}

// fileDealsMax — сколько связей «файл → сделка» держать. Одна сделка — единицы
// файлов, за цикл их тысячи; запас многократно перекрывает рабочий набор.
const fileDealsMax = 20000

// fileDeals — карта «file_id → deal_id» с вытеснением по давности (LRU).
type fileDeals struct {
	cap int
	mu  sync.Mutex
	m   map[int64]*list.Element
	lru *list.List // front — недавно использованные; элемент — *fileDealEntry
}

type fileDealEntry struct {
	fileID int64
	dealID int64
}

func newFileDeals(capacity int) *fileDeals {
	return &fileDeals{cap: capacity, m: make(map[int64]*list.Element, capacity), lru: list.New()}
}

func (f *fileDeals) Store(fileID, dealID int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if el, ok := f.m[fileID]; ok {
		el.Value.(*fileDealEntry).dealID = dealID
		f.lru.MoveToFront(el)
		return
	}
	f.m[fileID] = f.lru.PushFront(&fileDealEntry{fileID: fileID, dealID: dealID})
	for f.lru.Len() > f.cap {
		oldest := f.lru.Back()
		if oldest == nil {
			break
		}
		f.lru.Remove(oldest)
		delete(f.m, oldest.Value.(*fileDealEntry).fileID)
	}
}

func (f *fileDeals) Load(fileID int64) (int64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	el, ok := f.m[fileID]
	if !ok {
		return 0, false
	}
	f.lru.MoveToFront(el)
	return el.Value.(*fileDealEntry).dealID, true
}

// New создаёт клиента. Токен в ошибки не попадает.
func New(o Options) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(o.BaseURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("адрес bitrix-gateway: ожидается http(s)://хост:порт (VIDEO_ACCESS_BITRIX_GW_URL)")
	}
	if strings.TrimSpace(o.Token) == "" {
		return nil, errors.New("не задан токен bitrix-gateway (VIDEO_ACCESS_BITRIX_GW_TOKEN)")
	}
	if o.Timeout <= 0 {
		o.Timeout = 5 * time.Minute
	}
	if o.DownloadTimeout <= 0 {
		o.DownloadTimeout = 15 * time.Minute
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 4
	}
	if o.RetryBaseDelay <= 0 {
		o.RetryBaseDelay = time.Second
	}
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{}
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	token := strings.TrimSpace(o.Token)
	api, err := bgw.NewClient(strings.TrimSuffix(u.String(), "/"), bgw.WithHTTPClient(o.HTTPClient),
		bgw.WithRequestEditorFn(func(_ context.Context, req *http.Request) error {
			req.Header.Set("Authorization", "Bearer "+token)
			return nil
		}))
	if err != nil {
		return nil, fmt.Errorf("клиент bitrix-gateway: %w", err)
	}
	return &Client{api: api, opts: o, log: o.Logger, files: newFileDeals(fileDealsMax)}, nil
}

// read выполняет читающий запрос с повторами при 429 (после Retry-After), 502,
// 5xx и сетевых ошибках; out — куда разобрать JSON ответа 200.
func (c *Client) read(ctx context.Context, what string, call func(ctx context.Context) (*http.Response, error), out any) error {
	delay := c.opts.RetryBaseDelay
	for attempt := 1; ; attempt++ {
		rctx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
		resp, err := call(rctx)
		var callErr error
		if err != nil {
			callErr = transportError(what, err)
		} else {
			callErr = decode(what, resp, out)
		}
		cancel()
		if callErr == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var be *bitrix.Error
		if !errors.As(callErr, &be) || !be.Retryable() || attempt >= c.opts.MaxAttempts {
			return callErr
		}
		wait := delay
		if ra := retryAfter(resp); ra > 0 {
			wait = ra
		}
		c.log.Warn("bitrix-gateway: повтор чтения", "what", what, "attempt", attempt, "http", be.HTTPStatus,
			"delay_ms", wait.Milliseconds())
		if err := sleep(ctx, wait); err != nil {
			return err
		}
		delay *= 2
	}
}

// write выполняет запись один раз: сетевая ошибка после отправки — исход неизвестен.
func (c *Client) write(ctx context.Context, what string, call func(ctx context.Context) (*http.Response, error), out any) error {
	wctx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()
	resp, err := call(wctx)
	if err != nil {
		return fmt.Errorf("%w: %w", bitrix.ErrOutcomeUnknown, transportError(what, err))
	}
	return decode(what, resp, out)
}

func decode(what string, resp *http.Response, out any) error {
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return problemError(what, resp)
	}
	switch o := out.(type) {
	case nil:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	case fileSink:
		return o.readFrom(resp)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<20)).Decode(out); err != nil {
		return &bitrix.Error{Method: what, Kind: bitrix.KindUnexpectedResponse, Err: fmt.Errorf("ответ шлюза: %w", err)}
	}
	return nil
}

func retryAfter(resp *http.Response) time.Duration {
	if resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		return 0
	}
	sec, err := strconv.Atoi(resp.Header.Get("Retry-After"))
	if err != nil || sec <= 0 {
		return 0
	}
	return time.Duration(sec) * time.Second
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// idempotencyKey — <caller>:deal:<id>:<action>:<шаг.попытка> (метка автомата,
// actions.WithOperation) или, без метки, отпечаток тела запроса.
func idempotencyKey(ctx context.Context, dealID int64, action string, body any) string {
	key := Caller + ":deal:" + strconv.FormatInt(dealID, 10) + ":" + action
	if op, ok := actions.OperationFrom(ctx); ok {
		return key + ":" + op
	}
	raw, _ := json.Marshal(body)
	sum := sha256.Sum256(raw)
	return key + ":h" + hex.EncodeToString(sum[:8])
}

// ListDeals обходит сделки по фильтру страницами шлюза; visit возвращает false,
// чтобы остановиться.
func (c *Client) ListDeals(ctx context.Context, q bitrix.DealQuery, visit func(bitrix.Deal) bool) error {
	params := dealParams(q)
	for {
		var page dealList
		err := c.read(ctx, "listDeals", func(ctx context.Context) (*http.Response, error) {
			return c.api.ListDeals(ctx, &params)
		}, &page)
		if err != nil {
			return err
		}
		for _, gd := range page.Items {
			d, err := c.toDeal(gd)
			if err != nil {
				return err
			}
			if !visit(d) {
				return nil
			}
		}
		if page.NextCursor == "" {
			return nil
		}
		next := page.NextCursor
		params.Cursor = &next
	}
}

func dealParams(q bitrix.DealQuery) bgw.ListDealsParams {
	limit := pageSize
	order := bgw.IdAsc
	if q.NewestFirst {
		order = bgw.IdDesc
	}
	p := bgw.ListDealsParams{CategoryId: q.CategoryID, Order: &order, Limit: &limit}
	if len(q.StageIDs) > 0 {
		stages := append([]string(nil), q.StageIDs...)
		p.StageId = &stages
	}
	if len(q.IDs) > 0 {
		ids := append([]int64(nil), q.IDs...)
		p.Id = &ids
	}
	if len(q.Select) > 0 && !(len(q.Select) == 1 && q.Select[0] == "*") {
		sel := append([]string(nil), q.Select...)
		p.Select = &sel
	}
	return p
}

// dealList — страница сделок шлюза; поля сделки — сырые значения портала (без
// перевода чисел в float, как их отдал бы прямой клиент).
type dealList struct {
	Items      []gatewayDeal `json:"items"`
	NextCursor string        `json:"next_cursor"`
}

type gatewayDeal struct {
	ID         int64                      `json:"id"`
	Title      string                     `json:"title"`
	CategoryID int64                      `json:"category_id"`
	StageID    string                     `json:"stage_id"`
	AssigneeID int64                      `json:"assignee_id"`
	CreatedAt  time.Time                  `json:"created_at"`
	MovedAt    *time.Time                 `json:"moved_at"`
	ContactIDs []int64                    `json:"contact_ids"`
	Files      []bgw.FileRef              `json:"files"`
	Fields     map[string]json.RawMessage `json:"fields"`
}

// fileMarker — urlMachine файлов из шлюза: подписи ссылок шлюз не отдаёт, файл
// скачивается через GET /v1/deals/{deal_id}/files/{file_id}. Нужен, чтобы
// bitrix.DealFiles видел файл (без urlMachine он файл пропускает).
const fileMarker = "bitrix-gateway:file"

// toDeal — сделка шлюза в виде bitrix.Deal, как её отдал бы прямой клиент:
// время — строкой портала со смещением, файловые поля — с меткой fileMarker.
func (c *Client) toDeal(g gatewayDeal) (bitrix.Deal, error) {
	fields := make(map[string]json.RawMessage, len(g.Fields))
	for k, v := range g.Fields {
		fields[k] = v
	}
	byField := map[string][]map[string]any{}
	for _, f := range g.Files {
		byField[f.Field] = append(byField[f.Field], map[string]any{"id": f.Id, "urlMachine": fileMarker})
		c.files.Store(f.Id, g.ID)
	}
	for field, files := range byField {
		raw, err := json.Marshal(files)
		if err != nil {
			return bitrix.Deal{}, err
		}
		fields[field] = raw
	}
	d := bitrix.Deal{
		ID: g.ID, Title: g.Title, CategoryID: g.CategoryID, StageID: g.StageID, AssignedByID: g.AssigneeID,
		Opportunity: rawFloat(fields["opportunity"]), CurrencyID: rawString(fields["currencyId"]),
		CreatedTime: rawString(fields["createdTime"]), MovedTime: rawString(fields["movedTime"]),
		ContactIDs: g.ContactIDs, Fields: fields,
	}
	if d.CreatedTime == "" && !g.CreatedAt.IsZero() {
		d.CreatedTime = g.CreatedAt.Format(time.RFC3339)
	}
	if d.MovedTime == "" && g.MovedAt != nil {
		d.MovedTime = g.MovedAt.Format(time.RFC3339)
	}
	return d, nil
}

func rawString(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func rawFloat(raw json.RawMessage) float64 {
	f, _ := strconv.ParseFloat(strings.TrimSpace(rawString(raw)), 64)
	return f
}

// GetContact возвращает контакт (ПДн — не логировать).
func (c *Client) GetContact(ctx context.Context, id int64) (bitrix.Contact, error) {
	var gc bgw.Contact
	err := c.read(ctx, "getContact", func(ctx context.Context) (*http.Response, error) {
		return c.api.GetContact(ctx, id, &bgw.GetContactParams{})
	}, &gc)
	if err != nil {
		return bitrix.Contact{}, err
	}
	return bitrix.Contact{ID: gc.Id, Name: deref(gc.Name), SecondName: deref(gc.SecondName), LastName: deref(gc.LastName),
		Emails: multifields(gc.Emails), Phones: multifields(gc.Phones)}, nil
}

func multifields(in []bgw.Multifield) []bitrix.Multifield {
	var out []bitrix.Multifield
	for _, m := range in {
		if v := strings.TrimSpace(m.Value); v != "" {
			out = append(out, bitrix.Multifield{ID: m.Id, Value: v, ValueType: deref(m.ValueType)})
		}
	}
	return out
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// DownloadFile скачивает файл сделки через шлюз. Данные — только в памяти; имя
// файла может содержать ПДн — не выводить. Больше maxBytes — bitrix.ErrFileTooLarge.
func (c *Client) DownloadFile(ctx context.Context, ref bitrix.FileRef, maxBytes int64) (bitrix.File, error) {
	dealID, ok := c.files.Load(ref.ID)
	if !ok {
		return bitrix.File{}, &bitrix.Error{Method: "downloadDealFile", Kind: bitrix.KindBadRequest,
			Description: "файл не из сделок, прочитанных через шлюз"}
	}
	var f bitrix.File
	err := c.read(ctx, "downloadDealFile", func(ctx context.Context) (*http.Response, error) {
		dctx, cancel := context.WithTimeout(ctx, c.opts.DownloadTimeout)
		resp, err := c.api.DownloadDealFile(dctx, dealID, ref.ID, &bgw.DownloadDealFileParams{Field: ref.Field})
		if err != nil {
			cancel()
			return nil, err
		}
		resp.Body = cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
		return resp, nil
	}, fileSink{f: &f, maxBytes: maxBytes})
	if err != nil {
		return bitrix.File{}, err
	}
	f.Ref = ref
	return f, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// fileSink — приёмник ответа для read: вместо разбора JSON читает байты файла.
type fileSink struct {
	f        *bitrix.File
	maxBytes int64
}

func (s fileSink) readFrom(resp *http.Response) error {
	limit := s.maxBytes
	if limit <= 0 {
		limit = 1 << 30
	}
	if resp.ContentLength > limit {
		return &bitrix.Error{Method: "downloadDealFile", Kind: bitrix.KindBadRequest, Err: bitrix.ErrFileTooLarge,
			Description: fmt.Sprintf("файл %d байт, предел %d", resp.ContentLength, limit)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return &bitrix.Error{Method: "downloadDealFile", Kind: bitrix.KindTransport, Err: errors.New("файл не дочитан")}
	}
	if int64(len(data)) > limit {
		clear(data)
		return &bitrix.Error{Method: "downloadDealFile", Kind: bitrix.KindBadRequest, Err: bitrix.ErrFileTooLarge,
			Description: fmt.Sprintf("файл больше %d байт", limit)}
	}
	s.f.Data, s.f.ContentType = data, resp.Header.Get("Content-Type")
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		s.f.Name = params["filename"]
	}
	return nil
}
