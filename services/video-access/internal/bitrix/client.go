// Package bitrix — тонкая обёртка над b24gosdk для чтения CRM Битрикс24.
//
// Что добавляет обёртка поверх SDK:
//   - whitelist методов: на этом этапе разрешено только чтение, любой другой
//     метод отклоняется до отправки запроса (проверка дважды — в Client.call
//     и в HTTP-транспорте, чтобы прямой вызов SDK тоже не прошёл);
//   - ограничение частоты (golang.org/x/time/rate, по умолчанию 2 запроса/с);
//   - повторы с экспоненциальной задержкой. SDK сам повторяет только
//     QUERY_LIMIT_EXCEEDED, а OPERATION_TIME_LIMIT — нет, поэтому встроенные
//     повторы SDK выключены и все повторы делаются здесь;
//   - типизированные ошибки (*Error) без URL вебхука в тексте.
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
	"sync/atomic"
	"time"

	b24 "github.com/bitrix24/b24gosdk"
	"golang.org/x/time/rate"
)

// allowedMethods — единственные методы, которые разрешено вызывать на этом этапе.
// Все они только читают данные. Добавлять сюда изменяющие методы (*.add,
// *.update, *.delete, crm.activity.*, bizproc.*, batch) — только осознанно,
// на следующих этапах проекта. crm.activity.list и crm.stagehistory.list —
// чтение (шаг 7.5: разбор писем сотрудников жильцам).
var allowedMethods = map[string]struct{}{
	"crm.category.list":     {},
	"crm.status.list":       {},
	"crm.item.fields":       {},
	"crm.item.list":         {},
	"crm.contact.get":       {},
	"user.get":              {},
	"crm.stagehistory.list": {},
	"crm.activity.list":     {},
	"user.current":          {}, // владелец вебхука — ответственный тестовых сделок (шаг 7.11)
	"crm.activity.get":      {}, // одно дело целиком — диагностика писем (шаг 8.1)
}

// downloadMethods — методы скачивания файлов. Разрешены только для запросов,
// которые делает Client.DownloadFile (GET без тела, ответ — байты файла),
// и не принимаются в Client.call. Тоже только читают.
var downloadMethods = map[string]struct{}{
	"crm.controller.item.getfile": {},
}

// IsMethodAllowed сообщает, входит ли метод в whitelist.
func IsMethodAllowed(method string) bool {
	_, ok := allowedMethods[normalizeMethod(method)]
	return ok
}

func normalizeMethod(method string) string {
	m := strings.ToLower(strings.TrimSpace(method))
	m = strings.TrimPrefix(m, "/")
	return strings.TrimSuffix(m, ".json")
}

// Options — настройки клиента. Нулевые значения заменяются значениями по умолчанию.
type Options struct {
	RateLimitRPS   float64       // запросов в секунду; по умолчанию 2
	RateLimitBurst int           // размер «всплеска»; по умолчанию 1
	MaxAttempts    int           // попыток на один вызов, включая первую; по умолчанию 6
	RetryBaseDelay time.Duration // первая пауза перед повтором; по умолчанию 1с
	RetryMaxDelay  time.Duration // потолок паузы; по умолчанию 30с
	RequestTimeout time.Duration // таймаут одного HTTP-запроса; по умолчанию 60с
	// DownloadTimeout — таймаут скачивания одного файла (вместе с телом);
	// по умолчанию 15 мин: на медленном канале файл в 3 МБ идёт минуты.
	DownloadTimeout time.Duration
	// DownloadIdleTimeout — сколько ждать следующих байтов файла; по умолчанию 45с.
	DownloadIdleTimeout time.Duration
	Logger              *slog.Logger
	Transport           http.RoundTripper // для тестов; nil — http.DefaultTransport
}

func (o *Options) setDefaults() {
	if o.RateLimitRPS <= 0 {
		o.RateLimitRPS = 2
	}
	if o.RateLimitBurst <= 0 {
		o.RateLimitBurst = 1
	}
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
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Transport == nil {
		o.Transport = http.DefaultTransport
	}
}

// Client — клиент Битрикс24 только для чтения. Один на портал, безопасен для
// использования из нескольких горутин.
type Client struct {
	core    *b24.Core
	http    *http.Client // скачивание файлов: без общего таймаута, срок — в контексте
	limiter *rate.Limiter
	opts    Options
	log     *slog.Logger
	secrets []string // подстроки, которые нельзя выводить (URL вебхука, токен)
	webhook *url.URL // секрет: только для сборки ссылок скачивания, не выводить
	guard   *guardTransport
}

// New создаёт клиента по URL входящего вебхука вида
// https://<портал>.bitrix24.ru/rest/<user_id>/<secret>/.
func New(webhookURL string, opts Options) (*Client, error) {
	opts.setDefaults()
	secrets, err := webhookSecrets(webhookURL)
	if err != nil {
		return nil, err
	}
	webhook, _ := url.Parse(strings.TrimSpace(webhookURL)) // формат уже проверен

	guard := &guardTransport{next: opts.Transport}
	httpClient := &http.Client{
		Timeout:   opts.RequestTimeout,
		Transport: guard,
	}
	sdk := b24.NewClient(webhookURL,
		b24.WithHTTPClient(httpClient),
		// Одна попытка: повторы делает Client.call, чтобы покрыть и OPERATION_TIME_LIMIT.
		b24.WithRetry(b24.RetryConfig{MaxAttempts: 1, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond}),
	)

	return &Client{
		core:    sdk.Core(),
		http:    &http.Client{Transport: httpClient.Transport},
		limiter: rate.NewLimiter(rate.Limit(opts.RateLimitRPS), opts.RateLimitBurst),
		opts:    opts,
		log:     opts.Logger,
		secrets: secrets,
		webhook: webhook,
		guard:   guard,
	}, nil
}

// webhookSecrets проверяет формат URL вебхука и возвращает подстроки,
// которые нужно вычищать из любых сообщений. Сам URL в ошибку не попадает.
func webhookSecrets(webhookURL string) ([]string, error) {
	raw := strings.TrimSpace(webhookURL)
	if raw == "" {
		return nil, errors.New("B24_WEBHOOK_URL не задан")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("B24_WEBHOOK_URL имеет неверный формат (ожидается https://<портал>/rest/<user_id>/<secret>/)")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 3 || parts[0] != "rest" {
		return nil, errors.New("B24_WEBHOOK_URL имеет неверный формат (ожидается https://<портал>/rest/<user_id>/<secret>/)")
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

// call — единственная точка выхода к порталу: whitelist, лимит частоты, повторы.
func (c *Client) call(ctx context.Context, method string, params map[string]any) (*b24.CallResult, error) {
	if !IsMethodAllowed(method) {
		return nil, &Error{Method: method, Kind: KindMethodNotAllowed, Err: ErrMethodNotAllowed}
	}

	delay := c.opts.RetryBaseDelay
	for attempt := 1; ; attempt++ {
		if err := c.limiter.Wait(ctx); err != nil {
			return nil, err
		}
		started := time.Now()
		res, err := c.core.Call(ctx, method, params)
		if err == nil {
			c.log.Debug("битрикс24: вызов", "method", method, "attempt", attempt, "duration", time.Since(started).Round(time.Millisecond))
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
		if !e.Retryable() || attempt >= c.opts.MaxAttempts {
			return nil, e
		}
		c.log.Warn("битрикс24: повтор запроса",
			"method", method, "attempt", attempt, "code", e.Code, "http", e.HTTPStatus, "delay", delay)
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
		p := make(map[string]any, len(params)+1)
		for k, v := range params {
			p[k] = v
		}
		p["start"] = start

		res, err := c.call(ctx, method, p)
		if err != nil {
			return err
		}
		rows, err := decodeRows(method, res.Result, rowsKey)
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
		// Конец списка — отсутствие next, а не next == 0.
		if res.Next == nil || len(rows) == 0 {
			return nil
		}
		if *res.Next <= start {
			return unexpected(method, "курсор next не продвигается (start=%d, next=%d)", start, *res.Next)
		}
		start = *res.Next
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
// вне whitelist, даже если кто-то обратится к SDK в обход Client.call.
//
// Запросы скачивания (помечены downloadKey в контексте) — только GET: к методу
// из downloadMethods либо переадресация (redirect) с такого запроса на
// хранилище файлов. Переадресация на REST-путь не пропускается.
type guardTransport struct {
	next http.RoundTripper
	// registry — тестовые объекты, которые разрешено менять (см. testwrite.go).
	registry atomic.Pointer[TestRegistry]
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
