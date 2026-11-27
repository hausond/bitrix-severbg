package bitrix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	b24 "github.com/bitrix24/b24gosdk"
)

// allowedMethods — читающие методы, которые разрешено вызывать через Client.call.
// Изменяющие методы сюда не добавляются: они живут в writeMethods (write.go) и
// уходят только через Client.writeOnce с меткой writeGrant.
var allowedMethods = map[string]struct{}{
	"crm.category.list":        {},
	"crm.status.list":          {},
	"crm.item.fields":          {},
	"crm.item.list":            {},
	"crm.item.get":             {},
	"crm.contact.get":          {},
	"crm.deal.productrows.get": {},
	"crm.stagehistory.list":    {},
	"crm.activity.list":        {},
	"crm.activity.get":         {}, // проверка дела после неоднозначного исхода закрытия
	"user.get":                 {},
	"user.current":             {},
}

// downloadMethods — методы скачивания файлов. Разрешены только для запросов,
// которые делает Client.DownloadFile (GET без тела, ответ — байты файла),
// и не принимаются в Client.call. Тоже только читают.
var downloadMethods = map[string]struct{}{
	"crm.controller.item.getfile": {},
}

// IsMethodAllowed сообщает, входит ли метод в whitelist чтения.
func IsMethodAllowed(method string) bool {
	_, ok := allowedMethods[normalizeMethod(method)]
	return ok
}

func normalizeMethod(method string) string {
	m := strings.ToLower(strings.TrimSpace(method))
	m = strings.TrimPrefix(m, "/")
	return strings.TrimSuffix(m, ".json")
}

// Limiter — общий лимит запросов к порталу (реализация — limiter.Queue).
// Wait ждёт своей очереди; ошибка — запрос к порталу не отправлялся.
type Limiter interface {
	Wait(ctx context.Context) error
}

// Observer получает исход каждого обращения к порталу (для метрик и /readyz).
// err == nil — успех. Вызывается синхронно и не должен блокироваться.
type Observer func(method string, err error)

// Options — настройки клиента. Нулевые значения заменяются значениями по умолчанию,
// кроме Limiter: без общего лимита клиент не создаётся.
type Options struct {
	Limiter        Limiter
	MaxAttempts    int           // попыток на одно чтение, включая первую; по умолчанию 6
	RetryBaseDelay time.Duration // первая пауза перед повтором; по умолчанию 1с
	RetryMaxDelay  time.Duration // потолок паузы; по умолчанию 30с
	RequestTimeout time.Duration // таймаут одного HTTP-запроса; по умолчанию 60с
	// DownloadTimeout — таймаут скачивания одного файла (вместе с телом);
	// по умолчанию 15 мин: на медленном канале файл в 3 МБ идёт минуты.
	DownloadTimeout time.Duration
	// DownloadIdleTimeout — сколько ждать следующих байтов файла; по умолчанию 45с.
	DownloadIdleTimeout time.Duration
	Observer            Observer
	Logger              *slog.Logger
	Transport           http.RoundTripper  // для тестов; nil — http.DefaultTransport
	PortalSent          PortalSendObserver // только для краткого пилотного замера
}

func (o *Options) setDefaults() {
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 6
	}
	if o.RetryBaseDelay <= 0 {
		o.RetryBaseDelay = time.Second
	}
	if o.RetryMaxDelay <= 0 {
		o.RetryMaxDelay = 30 * time.Second
	}
	if o.RetryMaxDelay < o.RetryBaseDelay {
		o.RetryMaxDelay = o.RetryBaseDelay
	}
	if o.RequestTimeout <= 0 {
		o.RequestTimeout = 60 * time.Second
	}
	if o.DownloadTimeout <= 0 {
		o.DownloadTimeout = 15 * time.Minute
	}
	if o.DownloadIdleTimeout <= 0 {
		o.DownloadIdleTimeout = 45 * time.Second
	}
	if o.Observer == nil {
		o.Observer = func(string, error) {}
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Transport == nil {
		o.Transport = http.DefaultTransport
	}
}

// Client — клиент Битрикс24 шлюза. Один на портал, безопасен для использования
// из нескольких горутин.
type Client struct {
	core    *b24.Core
	http    *http.Client // скачивание файлов: без общего таймаута, срок — в контексте
	limiter Limiter
	opts    Options
	log     *slog.Logger
	secrets []string // подстроки, которые нельзя выводить (URL вебхука, токен)
	webhook *url.URL // секрет: только для сборки ссылок скачивания, не выводить
}

// New создаёт клиента по URL входящего вебхука вида
// https://<портал>.bitrix24.ru/rest/<user_id>/<secret>/.
func New(webhookURL string, opts Options) (*Client, error) {
	if opts.Limiter == nil {
		return nil, errors.New("bitrix: не задан общий лимит запросов (Options.Limiter)")
	}
	opts.setDefaults()
	secrets, err := webhookSecrets(webhookURL)
	if err != nil {
		return nil, err
	}
	webhook, _ := url.Parse(strings.TrimSpace(webhookURL)) // формат уже проверен

	transport := opts.Transport
	if opts.PortalSent != nil {
		transport = portalSendTransport{next: transport, portal: webhook, observe: opts.PortalSent}
	}
	httpClient := &http.Client{
		Timeout:   opts.RequestTimeout,
		Transport: &guardTransport{next: transport},
	}
	sdk := b24.NewClient(webhookURL,
		b24.WithHTTPClient(httpClient),
		// Одна попытка: повторы делает Client.call, чтобы покрыть и OPERATION_TIME_LIMIT.
		b24.WithRetry(b24.RetryConfig{MaxAttempts: 1, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond}),
	)

	return &Client{
		core:    sdk.Core(),
		http:    &http.Client{Transport: httpClient.Transport},
		limiter: opts.Limiter,
		opts:    opts,
		log:     opts.Logger,
		secrets: secrets,
		webhook: webhook,
	}, nil
}

// webhookSecrets проверяет формат URL вебхука и возвращает подстроки,
// которые нужно вычищать из любых сообщений. Сам URL в ошибку не попадает.
func webhookSecrets(webhookURL string) ([]string, error) {
	raw := strings.TrimSpace(webhookURL)
	if raw == "" {
		return nil, errors.New("URL вебхука не задан")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("URL вебхука имеет неверный формат (ожидается https://<портал>/rest/<user_id>/<secret>/)")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 3 || parts[0] != "rest" {
		return nil, errors.New("URL вебхука имеет неверный формат (ожидается https://<портал>/rest/<user_id>/<secret>/)")
	}
	token := parts[len(parts)-1]
	secrets := []string{strings.TrimSuffix(raw, "/"), u.Path}
	if len(token) >= 4 {
		secrets = append(secrets, token)
	}
	return secrets, nil
}

// MaskWebhookURL возвращает URL вебхука, пригодный для вывода: только схема и хост.
func MaskWebhookURL(webhookURL string) string {
	u, err := url.Parse(strings.TrimSpace(webhookURL))
	if err != nil || u.Host == "" {
		return "***"
	}
	return u.Scheme + "://" + u.Host + "/rest/***/***/"
}

func (c *Client) redact(s string) string {
	for _, secret := range c.secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "***")
		}
	}
	// Подписанные ссылки на файлы несут свой токен доступа в query (token=…).
	return signedTokenRe.ReplaceAllString(s, "${1}***")
}

// signedTokenRe — параметры ссылок, дающие доступ к данным без вебхука.
var signedTokenRe = regexp.MustCompile(`(?i)((?:^|[?&\s"'])(?:token|auth|access_token)=)[^&\s"']+`)

// redactJSON заменяет секреты в сыром JSON. Токен вебхука состоит из латиницы
// и цифр, поэтому замена на "***" не ломает JSON и находит его и внутри
// экранированных URL (https:\/\/…\/rest\/1\/<токен>\/…).
func (c *Client) redactJSON(raw json.RawMessage) json.RawMessage {
	out := []byte(raw)
	for _, secret := range c.secrets {
		if secret != "" && bytes.Contains(out, []byte(secret)) {
			out = bytes.ReplaceAll(out, []byte(secret), []byte("***"))
		}
	}
	return out
}

// wait — очередь общего лимита. Отказ очереди — *Error с KindRateLimited:
// запрос в портал не уходил, повторять можно после Retry-After.
func (c *Client) wait(ctx context.Context, method string) error {
	err := c.limiter.Wait(ctx)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return &Error{Method: method, Kind: KindRateLimited, Err: err}
}

// call — единственная точка выхода к порталу для чтения: whitelist, лимит, повторы.
func (c *Client) call(ctx context.Context, method string, params map[string]any) (*b24.CallResult, error) {
	if !IsMethodAllowed(method) {
		return nil, &Error{Method: method, Kind: KindMethodNotAllowed, Err: ErrMethodNotAllowed}
	}

	delay := c.opts.RetryBaseDelay
	for attempt := 1; ; attempt++ {
		if err := c.wait(ctx, method); err != nil {
			return nil, err
		}
		started := time.Now()
		res, err := c.core.Call(ctx, method, params)
		if err == nil {
			c.opts.Observer(method, nil)
			c.log.Debug("битрикс24: вызов", "method", method, "attempt", attempt,
				"duration_ms", time.Since(started).Milliseconds())
			// Портал сам кладёт токен вебхука в данные: у файловых полей
			// crm.item.list есть urlMachine вида …/rest/<user>/<токен>/crm.controller.item.getFile.
			// Вычищаем секрет из ответа до того, как он попадёт куда-либо дальше.
			res.Result = c.redactJSON(res.Result)
			return res, nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}

		e := classify(method, err, c.redact)
		c.opts.Observer(method, e)
		if !e.Retryable() || attempt >= c.opts.MaxAttempts {
			return nil, e
		}
		c.log.Warn("битрикс24: повтор запроса",
			"method", method, "attempt", attempt, "code", e.Code, "http", e.HTTPStatus, "delay_ms", delay.Milliseconds())
		if err := sleep(ctx, delay); err != nil {
			return nil, err
		}
		delay *= 2
		if delay > c.opts.RetryMaxDelay {
			delay = c.opts.RetryMaxDelay
		}
	}
}

// listAll проходит по всем страницам списочного метода через start/next.
// rowsKey — ключ, под которым лежит массив строк в result ("" — result сам массив).
// visit возвращает false, чтобы прекратить обход без запроса следующей страницы.
//
// Свой обход вместо Pager из SDK: так каждая страница идёт через call
// (whitelist, лимит, повторы OPERATION_TIME_LIMIT).
func (c *Client) listAll(ctx context.Context, method string, params map[string]any, rowsKey string,
	visit func(row json.RawMessage) (bool, error)) error {
	start := 0
	for {
		rows, next, err := c.listPage(ctx, method, params, rowsKey, start)
		if err != nil {
			return err
		}
		for _, row := range rows {
			more, err := visit(row)
			if err != nil {
				return err
			}
			if !more {
				return nil
			}
		}
		if next < 0 {
			return nil
		}
		start = next
	}
}

// listPage читает одну страницу портала с позиции start. next — позиция
// следующей страницы, -1 — страниц больше нет.
func (c *Client) listPage(ctx context.Context, method string, params map[string]any, rowsKey string,
	start int) ([]json.RawMessage, int, error) {
	p := make(map[string]any, len(params)+1)
	for k, v := range params {
		p[k] = v
	}
	p["start"] = start

	res, err := c.call(ctx, method, p)
	if err != nil {
		return nil, 0, err
	}
	rows, err := decodeRows(method, res.Result, rowsKey)
	if err != nil {
		return nil, 0, err
	}
	// Конец списка — отсутствие next, а не next == 0.
	if res.Next == nil || len(rows) == 0 {
		return rows, -1, nil
	}
	if *res.Next <= start {
		return nil, 0, unexpected(method, "курсор next не продвигается (start=%d, next=%d)", start, *res.Next)
	}
	return rows, *res.Next, nil
}

// Cursor — позиция в списке портала: Start — начало страницы портала (start),
// Skip — сколько строк этой страницы уже отдано. Нулевое значение — начало списка.
type Cursor struct {
	Start int
	Skip  int
}

// page собирает до limit строк, начиная с cur. next == nil — строк больше нет.
// Страницы портала (по 50) читаются по одной, пока не наберётся limit.
func (c *Client) page(ctx context.Context, method string, params map[string]any, rowsKey string,
	cur Cursor, limit int) ([]json.RawMessage, *Cursor, error) {
	var out []json.RawMessage
	for {
		rows, next, err := c.listPage(ctx, method, params, rowsKey, cur.Start)
		if err != nil {
			return nil, nil, err
		}
		if cur.Skip > len(rows) {
			cur.Skip = len(rows)
		}
		rows = rows[cur.Skip:]
		need := limit - len(out)
		if len(rows) > need {
			out = append(out, rows[:need]...)
			return out, &Cursor{Start: cur.Start, Skip: cur.Skip + need}, nil
		}
		out = append(out, rows...)
		if next < 0 {
			return out, nil, nil
		}
		cur = Cursor{Start: next}
		if len(out) == limit {
			return out, &cur, nil
		}
	}
}

func decodeRows(method string, result json.RawMessage, rowsKey string) ([]json.RawMessage, error) {
	raw := result
	if rowsKey != "" {
		if b24.IsEmpty(raw) {
			return nil, nil
		}
		inner, ok := b24.Unwrap(raw, rowsKey)
		if !ok {
			keys, _ := b24.Keys(raw)
			return nil, unexpected(method, "в result нет ключа %q (есть: %v)", rowsKey, keys)
		}
		raw = inner
	}
	if b24.IsEmpty(raw) {
		return nil, nil
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, unexpected(method, "ожидался массив: %v", err)
	}
	return rows, nil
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

// guardTransport — второй рубеж защиты: не выпускает в сеть запрос к методу
// вне whitelist чтения, даже если кто-то обратится к SDK в обход Client.call.
// Запись проходит только с меткой writeGrant в контексте (roundTripWrite).
//
// Запросы скачивания (помечены downloadKey в контексте) — только GET: к методу
// из downloadMethods либо переадресация (redirect) с такого запроса на
// хранилище файлов. Переадресация на REST-путь не пропускается.
type guardTransport struct {
	next http.RoundTripper
}

// downloadKey помечает контекст запросов Client.DownloadFile.
type downloadKey struct{}

func (t *guardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	path := strings.TrimSuffix(req.URL.Path, "/")
	method := normalizeMethod(path[strings.LastIndex(path, "/")+1:])
	if req.Context().Value(downloadKey{}) != nil {
		if req.Method != http.MethodGet {
			return nil, fmt.Errorf("%w: скачивание только через GET", ErrMethodNotAllowed)
		}
		_, isDownload := downloadMethods[method]
		isRedirect := req.Response != nil && !strings.Contains(req.URL.Path, "/rest/")
		if isDownload || isRedirect {
			return t.next.RoundTrip(req)
		}
		return nil, fmt.Errorf("%w: %s", ErrMethodNotAllowed, method)
	}
	if g, ok := req.Context().Value(writeKey{}).(writeGrant); ok {
		return t.roundTripWrite(req, g)
	}
	if !IsMethodAllowed(method) {
		return nil, fmt.Errorf("%w: %s", ErrMethodNotAllowed, method)
	}
	return t.next.RoundTrip(req)
}
