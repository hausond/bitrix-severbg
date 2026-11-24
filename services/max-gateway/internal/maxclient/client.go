// Package maxclient отправляет сообщения в чат MAX через официальный Bot API по
// HTTP (stdlib net/http). Доверие к сертификатам НУЦ Минцифры обеспечивает
// internal/maxhttp: свой транспорт с системным пулом плюс встроенный корневой CA.
//
// Формат Bot API: POST {base}/messages?chat_id=<id>, заголовок
// "Authorization: <токен бота>" (без схемы Bearer), тело {"text": "..."}; в ответ
// приходит {"message": {"body": {"mid": "..."}}}. Проверка токена — GET {base}/me.
package maxclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/services/max-gateway/internal/maxhttp"
)

// DefaultTimeout — таймаут одного вызова, если контекст не задал свой срок раньше.
const DefaultTimeout = 15 * time.Second

// maxBody — предел тела ответа MAX (защита от неожиданного объёма).
const maxBody = 1 << 20

// Sender — то, что нужно движку оповещений: отправить текст в чат.
type Sender interface {
	Send(ctx context.Context, chatID int64, text string) (messageID string, err error)
}

// Error — ошибка вызова MAX: текст очищен от токена, повторяемость вычислена.
type Error struct {
	Op        string // send, me
	Retryable bool
	msg       string
	cause     error
}

func (e *Error) Error() string { return e.Op + ": " + e.msg }

// Unwrap отдаёт исходную ошибку для errors.Is/As.
func (e *Error) Unwrap() error { return e.cause }

// IsRetryable сообщает, имеет ли смысл повторять вызов: сеть, таймаут, 5xx, 429,
// а также отмена/истечение контекста. Постоянные ошибки (неверный токен, чат не
// найден, бот не в чате, прочие 4xx) не повторяются, чтобы не плодить дубли.
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	var ne *Error
	if errors.As(err, &ne) {
		return ne.Retryable
	}
	return false
}

// clientError — ошибка HTTP-ответа MAX: код и текст (без токена).
type clientError struct {
	status int
	code   string
	detail string
}

func (e *clientError) Error() string {
	if e.code != "" {
		return fmt.Sprintf("HTTP %d: %s", e.status, e.code)
	}
	return fmt.Sprintf("HTTP %d", e.status)
}

// Options — настройки клиента.
type Options struct {
	// Token — токен бота MAX (секрет, не логируется).
	Token string
	// BaseURL — адрес API (например https://platform-api2.max.ru); пусто — DefaultAPIURL.
	BaseURL string
	// ExtraCAFile — путь к дополнительному файлу сертификатов НУЦ (MAX_GW_EXTRA_CA_FILE).
	ExtraCAFile string
	// HTTPClient — подмена HTTP-клиента (тесты). nil — maxhttp.NewClient.
	HTTPClient *http.Client
	// Timeout — таймаут одного вызова (по умолчанию DefaultTimeout).
	Timeout time.Duration
}

// DefaultAPIURL — адрес Bot API MAX по умолчанию (подписан сертификатами НУЦ).
const DefaultAPIURL = "https://platform-api2.max.ru"

// Client — клиент Bot API MAX.
type Client struct {
	base    string
	token   string
	timeout time.Duration
	hc      *http.Client
}

var _ Sender = (*Client)(nil)

// New создаёт клиента. Токен хранится только внутри и не попадает в ошибки.
func New(o Options) (*Client, error) {
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if strings.TrimSpace(o.Token) == "" {
		return nil, errors.New("клиент MAX: не задан токен бота")
	}
	hc := o.HTTPClient
	if hc == nil {
		var err error
		if hc, err = maxhttp.NewClient(o.ExtraCAFile); err != nil {
			return nil, fmt.Errorf("клиент MAX: доверие к сертификатам: %w", err)
		}
	}
	base := strings.TrimRight(strings.TrimSpace(o.BaseURL), "/")
	if base == "" {
		base = DefaultAPIURL
	}
	if _, err := url.Parse(base); err != nil {
		return nil, fmt.Errorf("клиент MAX: неверный адрес API: %w", err)
	}
	return &Client{base: base, token: o.Token, timeout: o.Timeout, hc: hc}, nil
}

// messageResponse — ответ POST /messages: {"message":{"body":{"mid":...}}}.
type messageResponse struct {
	Message struct {
		Body struct {
			Mid string `json:"mid"`
		} `json:"body"`
	} `json:"message"`
}

// errorResponse — тело ошибки Bot API: {"code": "...", "message": "..."}.
type errorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Send отправляет обычный текст в чат и возвращает id сообщения.
func (c *Client) Send(ctx context.Context, chatID int64, text string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", c.wrap("send", errors.New("пустой текст сообщения"), false)
	}
	if chatID == 0 {
		return "", c.wrap("send", errors.New("не задан id чата"), false)
	}
	payload, err := json.Marshal(map[string]any{"text": text, "attachments": nil})
	if err != nil {
		return "", c.wrap("send", err, false)
	}
	q := url.Values{}
	q.Set("chat_id", strconv.FormatInt(chatID, 10))
	raw, err := c.do(ctx, http.MethodPost, "/messages", q, payload)
	if err != nil {
		return "", c.wrapRaw("send", err)
	}
	var out messageResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", c.wrap("send", errors.New("ответ MAX не разобран"), false)
	}
	if out.Message.Body.Mid == "" {
		return "", c.wrap("send", errors.New("в ответе MAX нет id сообщения (сообщение, вероятно, отправлено)"), false)
	}
	return out.Message.Body.Mid, nil
}

// Me проверяет токен (GET /me).
func (c *Client) Me(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodGet, "/me", nil, nil)
	if err != nil {
		return c.wrapRaw("me", err)
	}
	return nil
}

// do выполняет запрос и возвращает тело ответа; ошибку классифицирует.
func (c *Client) do(ctx context.Context, method, path string, q url.Values, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", c.token)
	req.Header.Set("User-Agent", "max-gateway")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, &clientError{status: 0, detail: err.Error()}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, &clientError{status: resp.StatusCode, detail: "чтение ответа: " + err.Error()}
	}
	if resp.StatusCode != http.StatusOK {
		var e errorResponse
		_ = json.Unmarshal(data, &e)
		detail := e.Message
		if detail == "" {
			detail = http.StatusText(resp.StatusCode)
		}
		return nil, &clientError{status: resp.StatusCode, code: e.Code, detail: detail}
	}
	return data, nil
}

func (c *Client) wrapRaw(op string, err error) error { return c.wrap(op, err, classify(err)) }

func (c *Client) wrap(op string, err error, retryable bool) error {
	return &Error{Op: op, Retryable: retryable, msg: scrubToken(c.token, err.Error()), cause: err}
}

var httpStatusRe = regexp.MustCompile(`^HTTP (\d{3})\b`)

// classify — чистая классификация ошибки вызова: сеть, таймаут, 429 и 5xx —
// повторяемые; прочие 4xx — постоянные.
func classify(err error) bool {
	if err == nil {
		return false
	}
	var ce *clientError
	if errors.As(err, &ce) {
		if ce.status == 0 {
			return true // сеть/таймаут
		}
		return ce.status == http.StatusTooManyRequests || ce.status >= 500
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	if m := httpStatusRe.FindStringSubmatch(err.Error()); m != nil {
		code, _ := strconv.Atoi(m[1])
		return code == http.StatusTooManyRequests || code >= 500
	}
	return false
}

// scrubToken вырезает токен из текста ошибки.
func scrubToken(token, s string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "***")
}
