// Package ipeye — клиент REST API личного кабинета IPEYE: псевдопользователи ЛК,
// группы устройств, права псевдопользователей на камеры, смена пароля и удаление
// псевдопользователя. Документация API конфиденциальна и в
// репозиторий не копируется.
//
// Что добавляет клиент:
//   - авторизация логином и паролем ЛК (из окружения), токен обновляется сам;
//   - ограничение частоты и повторы читающих запросов (лимиты API не описаны);
//   - защита изменяющих вызовов: вне боевого режима они разрешены только для
//     логинов из Options.TestLogins. Проверка дважды — в методе (до запроса) и в
//     HTTP-транспорте: PATCH/DELETE уходит, только если метод пометил контекст
//     разрешённым id псевдопользователя и тело запроса несёт ровно этот id;
//     прочие изменяющие запросы (кроме входа) не уходят вовсе;
//   - типизированные ошибки (*Error) без логина/пароля ЛК и токенов в тексте.
//
// Персональные данные: логины псевдопользователей жильцов могут содержать ФИО
// или email — в логи и ошибки они попадают только через MaskLogin. ФИО, email и
// комментарий псевдопользователя клиент не читает.
package ipeye

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// DefaultBaseURL — адрес API.
const DefaultBaseURL = "https://ipeye.ru/api/rest"

// Options — настройки клиента. Нулевые значения заменяются значениями по умолчанию.
type Options struct {
	BaseURL string
	// Login, Password — учётная запись ЛК (секрет: только из окружения).
	Login, Password string
	RateLimitRPS    float64       // запросов в секунду; по умолчанию 2
	RateLimitBurst  int           // по умолчанию 1
	MaxAttempts     int           // попыток читающего запроса, включая первую; по умолчанию 4
	RetryBaseDelay  time.Duration // по умолчанию 1с
	RetryMaxDelay   time.Duration // по умолчанию 30с
	RequestTimeout  time.Duration // по умолчанию 60с
	// Live — боевой режим: изменяющие вызовы разрешены для любых логинов.
	Live bool
	// TestLogins — логины, которым изменяющие вызовы разрешены и вне боевого режима.
	TestLogins []string
	Logger     *slog.Logger
	Transport  http.RoundTripper // для тестов; nil — http.DefaultTransport
	Now        func() time.Time
}

func (o *Options) setDefaults() {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.RateLimitRPS <= 0 {
		o.RateLimitRPS = 2
	}
	if o.RateLimitBurst <= 0 {
		o.RateLimitBurst = 1
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 4
	}
	if o.RetryBaseDelay <= 0 {
		o.RetryBaseDelay = time.Second
	}
	if o.RetryMaxDelay < o.RetryBaseDelay {
		o.RetryMaxDelay = max(30*time.Second, o.RetryBaseDelay)
	}
	if o.RequestTimeout <= 0 {
		o.RequestTimeout = 60 * time.Second
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Transport == nil {
		o.Transport = http.DefaultTransport
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

// Client — клиент API IPEYE. Безопасен для использования из нескольких горутин.
type Client struct {
	base    string // без завершающего «/»
	http    *http.Client
	limiter *rate.Limiter
	opts    Options
	log     *slog.Logger
	test    map[string]bool

	mu      sync.Mutex // токены; вход под мьютексом — параллельные запросы ждут один вход
	access  string
	refresh string
	expire  time.Time
}

// New создаёт клиента. Логин и пароль ЛК обязательны.
func New(opts Options) (*Client, error) {
	opts.setDefaults()
	if strings.TrimSpace(opts.Login) == "" || opts.Password == "" {
		return nil, errors.New("IPEYE_LOGIN и IPEYE_PASSWORD не заданы: укажите их в окружении или в файле .env")
	}
	u, err := url.Parse(strings.TrimSpace(opts.BaseURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("ipeye.base_url %q: ожидается https://<хост>/<путь>", opts.BaseURL)
	}
	test := map[string]bool{}
	for _, l := range opts.TestLogins {
		if l = strings.TrimSpace(l); l != "" {
			test[l] = true
		}
	}
	return &Client{
		base:    strings.TrimSuffix(u.String(), "/"),
		http:    &http.Client{Timeout: opts.RequestTimeout, Transport: &guardTransport{next: opts.Transport}},
		limiter: rate.NewLimiter(rate.Limit(opts.RateLimitRPS), opts.RateLimitBurst),
		opts:    opts,
		log:     opts.Logger,
		test:    test,
	}, nil
}

// redact вычищает из текста логин/пароль ЛК и токены.
func (c *Client) redact(s string) string {
	c.mu.Lock()
	secrets := []string{c.opts.Password, c.opts.Login, c.access, c.refresh}
	c.mu.Unlock()
	for _, sec := range secrets {
		if len(sec) >= 4 {
			s = strings.ReplaceAll(s, sec, "***")
		}
	}
	return s
}

// ---------- авторизация ----------

type tokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Expire  int64  `json:"expire"` // unix, когда истекает access_token
}

// token возвращает действующий токен доступа: текущий, обновлённый по refresh
// или полученный входом. stale — токен, который сервер только что отверг.
func (c *Client) token(ctx context.Context, stale string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.opts.Now()
	if c.access != "" && c.access != stale && now.Before(c.expire.Add(-time.Minute)) {
		return c.access, nil
	}
	if c.refresh != "" {
		var t tokens
		err := c.authCall(ctx, "/users/refresh", map[string]string{"refresh_token": c.refresh}, &t)
		if err == nil && t.Access != "" {
			c.setTokens(t, now)
			return c.access, nil
		}
		c.log.Debug("ipeye: refresh не удался — вход заново", "err", c.redactLocked(errText(err)))
	}
	var t tokens
	if err := c.authCall(ctx, "/users/login", map[string]string{"login": c.opts.Login, "password": c.opts.Password}, &t); err != nil {
		return "", err
	}
	if t.Access == "" {
		return "", &Error{Op: "POST /users/login", Kind: KindUnexpectedResponse, Err: errors.New("в ответе нет access_token")}
	}
	c.setTokens(t, now)
	c.log.Debug("ipeye: вход выполнен", "expires_in", c.expire.Sub(now).Round(time.Second).String())
	return c.access, nil
}

func (c *Client) setTokens(t tokens, now time.Time) {
	c.access, c.refresh = t.Access, t.Refresh
	if t.Expire > 0 {
		c.expire = time.Unix(t.Expire, 0)
	} else {
		c.expire = now.Add(30 * time.Minute)
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// redactLocked — redact под уже взятым мьютексом.
func (c *Client) redactLocked(s string) string {
	for _, sec := range []string{c.opts.Password, c.opts.Login, c.access, c.refresh} {
		if len(sec) >= 4 {
			s = strings.ReplaceAll(s, sec, "***")
		}
	}
	return s
}

// authCall — вход или обновление токена (под c.mu, с повторами сетевых сбоев).
func (c *Client) authCall(ctx context.Context, path string, body any, out *tokens) error {
	op := "POST " + path
	delay := c.opts.RetryBaseDelay
	for attempt := 1; ; attempt++ {
		msg, err := c.send(ctx, http.MethodPost, path, body, "", 0, c.redactLocked)
		if err == nil {
			if err := json.Unmarshal(msg, out); err != nil {
				return &Error{Op: op, Kind: KindUnexpectedResponse, Err: errors.New("токены: " + err.Error())}
			}
			return nil
		}
		var e *Error
		if !errors.As(err, &e) || !e.retryable() || attempt >= c.opts.MaxAttempts {
			return err
		}
		if err := sleep(ctx, delay); err != nil {
			return err
		}
		delay = min(delay*2, c.opts.RetryMaxDelay)
	}
}

// ---------- запросы ----------

// request — один вызов API.
type request struct {
	method, path string
	body         any
	// mutationID — для PATCH/DELETE /users/members: id псевдопользователя,
	// которому изменение разрешено (проверяет транспорт).
	mutationID int64
	// retry — повторять после неоднозначных ошибок (сеть, 5xx): для чтения и
	// идемпотентных изменений.
	retry bool
}

// do выполняет запрос с авторизацией, лимитом и повторами; message ответа
// разбирается в out (nil — не нужен).
func (c *Client) do(ctx context.Context, rq request, out any) error {
	op := rq.method + " " + rq.path
	delay := c.opts.RetryBaseDelay
	stale := ""
	reauth := false
	for attempt := 1; ; attempt++ {
		tok, err := c.token(ctx, stale)
		if err != nil {
			return err
		}
		started := time.Now()
		msg, err := c.send(ctx, rq.method, rq.path, rq.body, tok, rq.mutationID, c.redact)
		if err == nil {
			c.log.Debug("ipeye: вызов", "op", op, "attempt", attempt, "duration", time.Since(started).Round(time.Millisecond))
			if out == nil || len(msg) == 0 {
				return nil
			}
			if err := json.Unmarshal(msg, out); err != nil {
				return &Error{Op: op, Kind: KindUnexpectedResponse, Err: errors.New(c.redact(err.Error()))}
			}
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		var e *Error
		if !errors.As(err, &e) {
			return err
		}
		// Токен отвергнут (истёк раньше срока, отозван) — один раз входим заново.
		// Запрос с 401 не выполнен, поэтому повтор безопасен и для изменений.
		if e.Kind == KindUnauthorized && !reauth {
			reauth, stale = true, tok
			attempt--
			continue
		}
		retry := rq.retry || e.Kind == KindRateLimited // 429 — запрос точно не выполнен
		if !e.retryable() || !retry || attempt >= c.opts.MaxAttempts {
			return e
		}
		c.log.Warn("ipeye: повтор запроса", "op", op, "attempt", attempt, "http", e.HTTPStatus, "delay", delay.String())
		if err := sleep(ctx, delay); err != nil {
			return err
		}
		delay = min(delay*2, c.opts.RetryMaxDelay)
	}
}

// envelope — общий вид ответа API.
type envelope struct {
	Status     *bool           `json:"status"`
	Message    json.RawMessage `json:"message"`
	StatusCode int             `json:"statusCode"`
}

// maxBody — предел ответа (список камер с правами — ~1 МБ на 200 камер).
const maxBody = 64 << 20

// send отправляет один HTTP-запрос и возвращает message ответа.
func (c *Client) send(ctx context.Context, method, path string, body any, token string, mutationID int64,
	redact func(string) string) (json.RawMessage, error) {
	op := method + " " + path
	if err := c.limiter.Wait(ctx); err != nil {
		return nil, err
	}
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, &Error{Op: op, Kind: KindBadRequest, Err: err}
		}
		rdr = bytes.NewReader(b)
	}
	if mutationID != 0 {
		ctx = context.WithValue(ctx, mutationKey{}, mutationID)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rdr)
	if err != nil {
		return nil, &Error{Op: op, Kind: KindBadRequest, Err: errors.New(redact(err.Error()))}
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, ErrMutationNotAllowed) {
			return nil, &Error{Op: op, Kind: KindMutationNotAllowed, Err: ErrMutationNotAllowed}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &Error{Op: op, Kind: KindTransport, Err: errors.New(redact(err.Error()))}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, &Error{Op: op, Kind: KindTransport, HTTPStatus: resp.StatusCode, Err: errors.New(redact(err.Error()))}
	}
	if resp.StatusCode == http.StatusNoContent || (len(bytes.TrimSpace(raw)) == 0 && resp.StatusCode < 300) {
		return nil, nil
	}
	var env envelope
	jsonErr := json.Unmarshal(raw, &env)
	status := resp.StatusCode
	if status < 300 && jsonErr == nil && env.Status != nil && !*env.Status && env.StatusCode >= 400 {
		status = env.StatusCode // ошибка в теле при HTTP 200
	}
	if status >= 300 {
		msg := ""
		if jsonErr == nil {
			var s string
			if json.Unmarshal(env.Message, &s) == nil {
				msg = s
			}
		}
		if msg == "" {
			msg = http.StatusText(status) // тело без JSON (прокси) целиком не показываем
		}
		return nil, &Error{Op: op, Kind: classifyStatus(status), HTTPStatus: status, Message: redact(truncate(msg, 300))}
	}
	if jsonErr != nil {
		return nil, &Error{Op: op, Kind: KindUnexpectedResponse, HTTPStatus: status, Err: errors.New("ответ не JSON")}
	}
	return env.Message, nil
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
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

// ---------- защита изменяющих вызовов ----------

// mutationKey помечает контекст изменяющего запроса: значение — id
// псевдопользователя, которому изменение разрешено.
type mutationKey struct{}

// membersPath — путь псевдопользователей; PATCH — правка (пароль), DELETE — удаление.
const membersPath = "/users/members"

// guardTransport — второй рубеж защиты: пропускает чтение (GET), вход и
// обновление токена (POST), а PATCH/DELETE псевдопользователя — только из
// метода клиента, разрешившего изменение именно этого id. Всё прочее не уходит.
type guardTransport struct {
	next http.RoundTripper
}

func (t *guardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	path := strings.TrimSuffix(req.URL.Path, "/")
	switch req.Method {
	case http.MethodGet:
		return t.next.RoundTrip(req)
	case http.MethodPost:
		if strings.HasSuffix(path, "/users/login") || strings.HasSuffix(path, "/users/refresh") {
			return t.next.RoundTrip(req)
		}
	case http.MethodPatch, http.MethodDelete:
		if !strings.HasSuffix(path, membersPath) {
			break
		}
		allowed, ok := req.Context().Value(mutationKey{}).(int64)
		if !ok || allowed == 0 || req.GetBody == nil {
			break
		}
		body, err := req.GetBody()
		if err != nil {
			break
		}
		var b struct {
			ID int64 `json:"id"`
		}
		err = json.NewDecoder(io.LimitReader(body, 1<<16)).Decode(&b)
		body.Close()
		if err == nil && b.ID == allowed {
			return t.next.RoundTrip(req)
		}
	}
	return nil, fmt.Errorf("%w: %s %s", ErrMutationNotAllowed, req.Method, path)
}

// allowMutation — первый рубеж: изменение псевдопользователя с фактическим
// логином login (из ЛК) разрешено в боевом режиме или для тестовых логинов.
func (c *Client) allowMutation(op, login string) error {
	if c.opts.Live || c.test[login] {
		return nil
	}
	return &Error{Op: op, Kind: KindMutationNotAllowed,
		Err: fmt.Errorf("%w (логин %s)", ErrMutationNotAllowed, MaskLogin(login))}
}
