package ipeyegw

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	igw "bitrix-auto/clients/go/ipeye-gateway"

	"bitrix-auto/services/video-access/internal/domain/actions"
	"bitrix-auto/services/video-access/internal/domain/ipeye"
)

// Caller — имя вызывающего в ключах идемпотентности (как токен IPEYE_GW_TOKEN_VIDEO_ACCESS).
const Caller = "video-access"

// Options — настройки клиента шлюза.
type Options struct {
	BaseURL string // VIDEO_ACCESS_IPEYE_GW_URL, например http://127.0.0.1:8084
	Token   string // VIDEO_ACCESS_IPEYE_GW_TOKEN — секрет, не логировать
	// Timeout — срок одного запроса к шлюзу: создание через веб-ЛК — около десяти
	// действий по 3 с плюс очередь; срок больше срока изменения в шлюзе (5 мин),
	// чтобы ответ не терялся. По умолчанию 6 мин.
	Timeout time.Duration
	// MaxAttempts — попыток чтения при 429, 502, 5xx и сетевых ошибках; по умолчанию 4.
	MaxAttempts int
	// RetryBaseDelay — первая пауза перед повтором чтения, если шлюз не прислал Retry-After.
	RetryBaseDelay time.Duration
	HTTPClient     *http.Client // для тестов; nil — новый клиент без общего таймаута
	Logger         *slog.Logger
}

// Client — ЛК IPEYE через ipeye-gateway. Безопасен для горутин.
type Client struct {
	api  *igw.Client
	opts Options
	log  *slog.Logger
}

// New создаёт клиента. Токен в ошибки не попадает.
func New(o Options) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(o.BaseURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("адрес ipeye-gateway: ожидается http(s)://хост:порт (VIDEO_ACCESS_IPEYE_GW_URL)")
	}
	token := strings.TrimSpace(o.Token)
	if token == "" {
		return nil, errors.New("не задан токен ipeye-gateway (VIDEO_ACCESS_IPEYE_GW_TOKEN)")
	}
	if o.Timeout <= 0 {
		o.Timeout = 6 * time.Minute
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
	api, err := igw.NewClient(strings.TrimSuffix(u.String(), "/"), igw.WithHTTPClient(o.HTTPClient),
		igw.WithRequestEditorFn(func(_ context.Context, req *http.Request) error {
			req.Header.Set("Authorization", "Bearer "+token)
			return nil
		}))
	if err != nil {
		return nil, fmt.Errorf("клиент ipeye-gateway: %w", err)
	}
	return &Client{api: api, opts: o, log: o.Logger}, nil
}

// Snapshot читает снимок ЛК (кэш шлюза; его срок — IPEYE_GW_SNAPSHOT_TTL).
func (c *Client) Snapshot(ctx context.Context) (*ipeye.Snapshot, error) {
	var s igw.Snapshot
	err := c.read(ctx, "GET /v1/snapshot", func(ctx context.Context) (*http.Response, error) {
		return c.api.GetSnapshot(ctx, &igw.GetSnapshotParams{})
	}, &s)
	if err != nil {
		return nil, err
	}
	return fromSnapshot(s), nil
}

// ChangePassword меняет пароль через шлюз (там — API IPEYE). Пароль не логируется.
func (c *Client) ChangePassword(ctx context.Context, login, password string) error {
	const op = "PUT /v1/pseudo-users/{login}/password"
	params := &igw.SetPseudoUserPasswordParams{IdempotencyKey: idempotencyKey(ctx, "set-password")}
	return c.write(ctx, op, func(ctx context.Context) (*http.Response, error) {
		return c.api.SetPseudoUserPassword(ctx, login, params, igw.PasswordSet{Password: &password})
	}, nil)
}

// DeletePseudoUser удаляет псевдопользователя через шлюз (там — API IPEYE).
func (c *Client) DeletePseudoUser(ctx context.Context, login string) error {
	const op = "DELETE /v1/pseudo-users/{login}"
	params := &igw.DeletePseudoUserParams{IdempotencyKey: idempotencyKey(ctx, "delete-pseudo-user")}
	return c.write(ctx, op, func(ctx context.Context) (*http.Response, error) {
		return c.api.DeletePseudoUser(ctx, login, params)
	}, nil)
}

// CreateUser создаёт псевдопользователя через шлюз (там — веб-ЛК): группа — из
// конфига шлюза (IPEYE_GW_LK_USER_GROUP). Логин уже есть — его id без изменений.
func (c *Client) CreateUser(ctx context.Context, u ipeye.NewUser) (int64, error) {
	const op = "POST /v1/pseudo-users"
	body := igw.PseudoUserCreate{Login: u.Login, Password: &u.Password, Devcodes: u.Devcodes}
	if u.Comment != "" {
		comment := u.Comment
		body.Comment = &comment
	}
	params := &igw.CreatePseudoUserParams{IdempotencyKey: idempotencyKey(ctx, "create-pseudo-user")}
	var out igw.PseudoUserCreated
	err := c.write(ctx, op, func(ctx context.Context) (*http.Response, error) {
		return c.api.CreatePseudoUser(ctx, params, body)
	}, &out)
	if err != nil {
		return 0, err
	}
	if !out.Created {
		c.log.Warn("ipeye-gateway: псевдопользователь уже есть в ЛК — не создавался", "login", ipeye.MaskLogin(out.Login),
			"id", out.PseudoUserId)
	}
	return out.PseudoUserId, nil
}

// GrantWatch выдаёт права «эфир и архив» через шлюз (там — веб-ЛК). Отказ
// защиты шлюза из-за специальных прав пользователя — ipeye.ErrSpecialAccess (как
// у прямого клиента: такого пользователя ведёт сотрудник).
func (c *Client) GrantWatch(ctx context.Context, login string, devcodes []string) error {
	const op = "POST /v1/pseudo-users/{login}/grants"
	params := &igw.GrantPseudoUserWatchParams{IdempotencyKey: idempotencyKey(ctx, "grant-watch")}
	err := c.write(ctx, op, func(ctx context.Context) (*http.Response, error) {
		return c.api.GrantPseudoUserWatch(ctx, login, params, igw.GrantCreate{Devcodes: devcodes})
	}, nil)
	if !errors.Is(err, ipeye.ErrMutationNotAllowed) {
		return err
	}
	// 403 бывает и от режима записи, и от специальных прав: различаем по самому пользователю.
	var a igw.PseudoUserAccess
	rerr := c.read(ctx, "GET /v1/pseudo-users/{login}", func(ctx context.Context) (*http.Response, error) {
		return c.api.GetPseudoUser(ctx, login, &igw.GetPseudoUserParams{})
	}, &a)
	if rerr == nil && fromSpecial(a.Special).Any() {
		return &ipeye.Error{Op: op, Kind: ipeye.KindSpecialAccess, NotApplied: true,
			Err: fmt.Errorf("%w: %s (%s)", ipeye.ErrSpecialAccess, ipeye.MaskLogin(login), fromSpecial(a.Special))}
	}
	return err
}

// read выполняет читающий запрос с повторами при 429 (после Retry-After), 502,
// 5xx и сетевых ошибках; out — куда разобрать JSON ответа 200.
func (c *Client) read(ctx context.Context, op string, call func(ctx context.Context) (*http.Response, error), out any) error {
	delay := c.opts.RetryBaseDelay
	for attempt := 1; ; attempt++ {
		rctx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
		resp, err := call(rctx)
		var callErr error
		wait := delay
		if err != nil {
			callErr = transportError(op, err)
		} else {
			if ra := retryAfter(resp); ra > 0 {
				wait = ra
			}
			callErr = decode(op, false, resp, out)
		}
		cancel()
		if callErr == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var e *ipeye.Error
		if !errors.As(callErr, &e) || !retryableRead(e) || attempt >= c.opts.MaxAttempts {
			return callErr
		}
		c.log.Warn("ipeye-gateway: повтор чтения", "op", op, "attempt", attempt, "http", e.HTTPStatus,
			"delay_ms", wait.Milliseconds())
		if err := sleep(ctx, wait); err != nil {
			return err
		}
		delay *= 2
	}
}

func retryableRead(e *ipeye.Error) bool {
	switch e.Kind {
	case ipeye.KindRateLimited, ipeye.KindServer, ipeye.KindTransport:
		return true
	}
	return false
}

// write выполняет изменение один раз: сетевая ошибка после отправки — исход
// неизвестен (ошибка без NotApplied).
func (c *Client) write(ctx context.Context, op string, call func(ctx context.Context) (*http.Response, error), out any) error {
	wctx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()
	resp, err := call(wctx)
	if err != nil {
		return transportError(op, err)
	}
	return decode(op, true, resp, out)
}

func decode(op string, write bool, resp *http.Response, out any) error {
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return problemError(op, write, resp)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(out); err != nil {
		return &ipeye.Error{Op: "ipeye-gateway " + op, Kind: ipeye.KindUnexpectedResponse, HTTPStatus: resp.StatusCode,
			Err: fmt.Errorf("ответ шлюза: %v", err)}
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

// idempotencyKey — video-access:deal:<id>:<action>:<шаг.попытка> (метки автомата,
// actions.WithDeal и actions.WithOperation): тот же шаг той же попытки — тот же
// ключ. Без меток (ручной вызов) — ключ со случайным суффиксом: повтор не
// защищён ключом, но и не путается с чужим изменением. Логин в ключ не входит (ПДн).
func idempotencyKey(ctx context.Context, action string) string {
	deal, okDeal := actions.DealFrom(ctx)
	op, okOp := actions.OperationFrom(ctx)
	if okDeal && okOp {
		return Caller + ":deal:" + strconv.FormatInt(deal, 10) + ":" + action + ":" + op
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	return Caller + ":pseudo-user:" + action + ":r" + hex.EncodeToString(b[:])
}
