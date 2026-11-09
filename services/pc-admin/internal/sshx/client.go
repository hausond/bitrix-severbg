package sshx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

// Code — причина отказа SSH-запуска. Значения совпадают с кодами ответов API и
// полем error_code снимка состояния.
type Code string

// Коды причин.
const (
	// CodeUnreachable — нет соединения: хост не отвечает, порт закрыт, рукопожатие не состоялось.
	CodeUnreachable Code = "ssh_unreachable"
	// CodeAuthFailed — ключ хоста получен, но пароль или ключ не приняты.
	CodeAuthFailed Code = "ssh_auth_failed"
	// CodeHostKeyMismatch — отпечаток ключа хоста не совпал с запомненным.
	CodeHostKeyMismatch Code = "host_key_mismatch"
	// CodeTimeout — команда не уложилась в срок.
	CodeTimeout Code = "command_timeout"
	// CodeScriptFailed — скрипт завершился с ненулевым кодом.
	CodeScriptFailed Code = "script_failed"
	// CodeOutputTooLarge — вывод больше предела.
	CodeOutputTooLarge Code = "output_too_large"
	// CodeNotConfigured — у сервиса нет способа войти (нет пароля или ключа).
	CodeNotConfigured Code = "ssh_not_configured"
	// CodeCanceled — запрос отменён вызывающим.
	CodeCanceled Code = "canceled"
)

// Error — отказ SSH-запуска. В тексте — только код причины: тексты ошибок
// библиотеки ssh (адреса, имена) наружу не попадают, а доступны через Unwrap.
type Error struct {
	Code Code
	// Sent — команда уже отправлена на машину (сессия запущена): исход записи
	// неизвестен, вслепую повторять нельзя.
	Sent bool
	Err  error
}

func (e *Error) Error() string { return "ssh: " + string(e.Code) }

// Unwrap возвращает исходную ошибку (для errors.Is с контекстом); в журнал её не писать.
func (e *Error) Unwrap() error { return e.Err }

// Auth — способ входа на машину.
type Auth int

// Способы входа.
const (
	// AuthPassword — пароль сервиса из окружения.
	AuthPassword Auth = iota + 1
	// AuthKey — служебный ключ сервиса.
	AuthKey
)

// Target — куда и как подключаться.
type Target struct {
	// Host — адрес машины (IPv4).
	Host string
	// Auth — способ входа; решает вызывающий (у машины установлен ключ — AuthKey).
	Auth Auth
	// Password — свой пароль машины для AuthPassword; важнее пароля из Config
	// (эталонного). Пусто — эталонный пароль. Для AuthKey не используется.
	Password string
	// HostKeySHA256 — запомненный отпечаток ключа хоста («SHA256:…»); пусто — ещё не
	// запомнен, подключение запомнит его (TOFU).
	HostKeySHA256 string
}

// Result — итог запуска. Stdout и Stderr — сырой вывод скрипта: журнал и аудит их
// не содержат, наружу отдаётся только разобранное.
type Result struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	// Authenticated — вход выполнен (даже если скрипт потом завершился ошибкой).
	Authenticated bool
	// HostKeySHA256 — отпечаток ключа, который предъявил хост (пусто, если до обмена ключами не дошли).
	HostKeySHA256 string
}

type limitsKey struct{}

type limits struct {
	timeout   time.Duration
	maxOutput int
}

// WithLimits задаёт запуску собственные срок команды и предел вывода (ноль — общие из Config). Нужно
// медленным командам каталога (брандмауэр) и командам с большим выводом.
func WithLimits(ctx context.Context, timeout time.Duration, maxOutput int) context.Context {
	if timeout <= 0 && maxOutput <= 0 {
		return ctx
	}
	return context.WithValue(ctx, limitsKey{}, limits{timeout: timeout, maxOutput: maxOutput})
}

type backgroundKey struct{}

// WithBackground помечает запуски фоновыми (автоопрос по расписанию): они не занимают последний свободный слот
// общего лимита сеансов, чтобы ручные действия администратора не ждали автоопрос. Если слотов всего один, резерва нет.
func WithBackground(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, true)
}

func isBackground(ctx context.Context) bool {
	v, _ := ctx.Value(backgroundKey{}).(bool)
	return v
}

// backgroundPoll — как часто фоновый запуск проверяет, освободился ли слот сверх резерва.
const backgroundPoll = 100 * time.Millisecond

// Runner запускает скрипт каталога на машине. Реализация — Client.
type Runner interface {
	Run(ctx context.Context, t Target, script string, params any) (Result, error)
}

// Config — настройки клиента.
type Config struct {
	User string
	// Password — пароль для AuthPassword; пусто — вход по паролю невозможен.
	Password string
	// Signer — служебный ключ для AuthKey; nil — вход по ключу невозможен.
	Signer      ssh.Signer
	Port        int
	DialTimeout time.Duration
	CmdTimeout  time.Duration
	// Concurrency — сколько сессий одновременно (на все машины вместе).
	Concurrency int
	// MaxOutput — предел вывода в байтах (stdout); 0 — 256 КБ.
	MaxOutput int
	// Dial — подмена установки соединения (тесты); nil — net.Dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// DefaultMaxOutput — предел вывода скрипта по умолчанию (256 КБ).
const DefaultMaxOutput = 256 << 10

const maxStderr = 16 << 10

// Client — SSH-клиент. Безопасен для горутин.
type Client struct {
	cfg Config
	sem chan struct{}
	// reserve — сколько слотов остаётся ручным действиям: фоновые запуски (WithBackground) их не занимают.
	reserve int
	// bgMu сериализует проверку резерва фоновыми запусками: иначе два сразу займут «последний» слот.
	bgMu sync.Mutex
}

// New создаёт клиент; конфигурацию проверяет.
func New(cfg Config) (*Client, error) {
	switch {
	case cfg.User == "":
		return nil, errors.New("sshx: не задан пользователь")
	case cfg.Port < 1 || cfg.Port > 65535:
		return nil, errors.New("sshx: порт вне 1–65535")
	case cfg.DialTimeout <= 0 || cfg.CmdTimeout <= 0:
		return nil, errors.New("sshx: таймауты должны быть больше 0")
	case cfg.Concurrency < 1:
		return nil, errors.New("sshx: предел одновременных сессий должен быть не меньше 1")
	}
	if cfg.MaxOutput <= 0 {
		cfg.MaxOutput = DefaultMaxOutput
	}
	c := &Client{cfg: cfg, sem: make(chan struct{}, cfg.Concurrency)}
	if cfg.Concurrency > 1 {
		c.reserve = 1
	}
	return c, nil
}

// CanAuth сообщает, есть ли у клиента всё нужное для входа способом a на машине
// с собственным паролем machinePassword (для AuthPassword: пусто — нужен пароль
// из конфигурации клиента).
func (c *Client) CanAuth(a Auth, machinePassword string) bool {
	switch a {
	case AuthPassword:
		return machinePassword != "" || c.cfg.Password != ""
	case AuthKey:
		return c.cfg.Signer != nil
	}
	return false
}

// Run запускает script с params на машине t: соединение, вход, выполнение, закрытие.
// Одновременно выполняется не больше Concurrency запусков. Ошибка — всегда *Error.
func (c *Client) Run(ctx context.Context, t Target, script string, params any) (Result, error) {
	if !c.CanAuth(t.Auth, t.Password) {
		return Result{}, &Error{Code: CodeNotConfigured}
	}
	cmdline, stdin, err := Bootstrap(script, params)
	if err != nil {
		return Result{}, &Error{Code: CodeScriptFailed, Err: err}
	}
	if err := c.acquire(ctx); err != nil {
		return Result{}, err
	}
	defer c.release()

	var res Result
	client, err := c.connect(ctx, t, &res)
	if err != nil {
		return res, err
	}
	defer client.Close()
	res.Authenticated = true
	return c.exec(ctx, client, cmdline, stdin, res)
}

func (c *Client) acquire(ctx context.Context) error {
	if isBackground(ctx) {
		return c.acquireBackground(ctx)
	}
	select {
	case c.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctxError(ctx, false)
	}
}

// acquireBackground занимает слот, только если после этого свободным остаётся не меньше reserve слотов.
func (c *Client) acquireBackground(ctx context.Context) error {
	timer := time.NewTimer(backgroundPoll)
	defer timer.Stop()
	for {
		c.bgMu.Lock()
		if len(c.sem) < cap(c.sem)-c.reserve {
			select {
			case c.sem <- struct{}{}:
				c.bgMu.Unlock()
				return nil
			default:
			}
		}
		c.bgMu.Unlock()
		timer.Reset(backgroundPoll)
		select {
		case <-ctx.Done():
			return ctxError(ctx, false)
		case <-timer.C:
		}
	}
}

func (c *Client) release() { <-c.sem }

// connect устанавливает соединение и выполняет вход. В res записывается отпечаток
// ключа хоста, как только хост его предъявил.
func (c *Client) connect(ctx context.Context, t Target, res *Result) (*ssh.Client, error) {
	// Проверка ключа хоста выполняется в горутине рукопожатия библиотеки, поэтому
	// состояние — под мьютексом.
	var (
		mu             sync.Mutex
		seen, mismatch bool
		fingerprint    string
	)
	hostKey := func(_ string, _ net.Addr, key ssh.PublicKey) error {
		mu.Lock()
		defer mu.Unlock()
		seen, fingerprint = true, ssh.FingerprintSHA256(key)
		if t.HostKeySHA256 != "" && t.HostKeySHA256 != fingerprint {
			mismatch = true
			return errors.New("отпечаток ключа хоста не совпал")
		}
		return nil
	}
	defer func() {
		mu.Lock()
		res.HostKeySHA256 = fingerprint
		mu.Unlock()
	}()
	cfg := &ssh.ClientConfig{
		User:            c.cfg.User,
		HostKeyCallback: hostKey,
		// Порядок алгоритмов фиксирован, чтобы отпечаток не «плавал» от версии библиотеки.
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
			ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256},
		ClientVersion: "SSH-2.0-pc-admin",
		Timeout:       c.cfg.DialTimeout,
	}
	switch t.Auth {
	case AuthPassword:
		// Свой пароль машины важнее эталонного пароля конфигурации.
		pass := t.Password
		if pass == "" {
			pass = c.cfg.Password
		}
		cfg.Auth = []ssh.AuthMethod{ssh.Password(pass)}
	case AuthKey:
		cfg.Auth = []ssh.AuthMethod{ssh.PublicKeys(c.cfg.Signer)}
	}

	addr := net.JoinHostPort(t.Host, strconv.Itoa(c.cfg.Port))
	dctx, cancel := context.WithTimeout(ctx, c.cfg.DialTimeout)
	defer cancel()
	conn, err := c.dial(dctx, addr)
	if err != nil {
		return nil, &Error{Code: CodeUnreachable, Err: ctxCause(ctx, err)}
	}
	// Рукопожатие и вход — в пределах DialTimeout; отмена контекста закрывает соединение.
	stop := context.AfterFunc(dctx, func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(c.cfg.DialTimeout))
	sc, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if !stop() && err == nil {
		// Контекст успел закрыть соединение уже после рукопожатия.
		err = dctx.Err()
	}
	if err != nil {
		_ = conn.Close()
		mu.Lock()
		defer mu.Unlock()
		return nil, handshakeError(ctx, dctx, err, seen, mismatch)
	}
	_ = conn.SetDeadline(time.Time{})
	return ssh.NewClient(sc, chans, reqs), nil
}

func (c *Client) dial(ctx context.Context, addr string) (net.Conn, error) {
	if c.cfg.Dial != nil {
		return c.cfg.Dial(ctx, "tcp", addr)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

// handshakeError переводит ошибку рукопожатия в код: отпечаток не совпал; хост
// предъявил ключ, но вход не удался (пароль или ключ не приняты); иначе — нет соединения.
func handshakeError(ctx, dctx context.Context, err error, seen, mismatch bool) *Error {
	switch {
	case mismatch:
		return &Error{Code: CodeHostKeyMismatch, Err: err}
	case errors.Is(ctx.Err(), context.Canceled):
		return &Error{Code: CodeCanceled, Err: ctx.Err()}
	case seen && dctx.Err() == nil:
		return &Error{Code: CodeAuthFailed, Err: err}
	}
	return &Error{Code: CodeUnreachable, Err: err}
}

func ctxCause(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// ctxError — отказ из-за контекста: срок команды истёк или запрос отменён.
func ctxError(ctx context.Context, sent bool) *Error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &Error{Code: CodeTimeout, Sent: sent, Err: ctx.Err()}
	}
	return &Error{Code: CodeCanceled, Sent: sent, Err: ctx.Err()}
}

// exec выполняет команду в сессии. Срок команды — CmdTimeout; по истечении сессия
// закрывается.
func (c *Client) exec(ctx context.Context, client *ssh.Client, cmdline string, stdin []byte, res Result) (Result, error) {
	sess, err := client.NewSession()
	if err != nil {
		return res, &Error{Code: CodeUnreachable, Err: err}
	}
	defer sess.Close()

	timeout, maxOutput := c.cfg.CmdTimeout, c.cfg.MaxOutput
	if l, ok := ctx.Value(limitsKey{}).(limits); ok {
		if l.timeout > 0 {
			timeout = l.timeout
		}
		if l.maxOutput > 0 {
			maxOutput = l.maxOutput
		}
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var tooLarge atomic.Bool
	out := &capBuffer{max: maxOutput, onFull: func() { tooLarge.Store(true); cancel() }}
	errBuf := &capBuffer{max: maxStderr, onFull: func() {}}
	sess.Stdin, sess.Stdout, sess.Stderr = bytes.NewReader(stdin), out, errBuf

	if err := sess.Start(cmdline); err != nil {
		return res, &Error{Code: CodeUnreachable, Err: err}
	}
	done := make(chan error, 1)
	go func() { done <- sess.Wait() }()

	var waitErr error
	select {
	case waitErr = <-done:
	case <-cctx.Done():
		_ = sess.Close()
		_ = client.Close()
		<-done
		waitErr = cctx.Err()
	}
	res.Stdout, res.Stderr = out.Bytes(), errBuf.Bytes()
	return res, c.finish(ctx, cctx, waitErr, tooLarge.Load(), &res)
}

// finish переводит итог сессии в ошибку (nil — скрипт завершился с кодом 0).
func (c *Client) finish(ctx, cctx context.Context, waitErr error, tooLarge bool, res *Result) error {
	var exit *ssh.ExitError
	switch {
	case tooLarge:
		return &Error{Code: CodeOutputTooLarge, Sent: true, Err: waitErr}
	case waitErr == nil:
		return nil
	case ctx.Err() != nil:
		return ctxError(ctx, true)
	case errors.Is(cctx.Err(), context.DeadlineExceeded):
		return &Error{Code: CodeTimeout, Sent: true, Err: waitErr}
	case errors.As(waitErr, &exit):
		res.ExitCode = exit.ExitStatus()
		return &Error{Code: CodeScriptFailed, Sent: true, Err: waitErr}
	}
	// Соединение оборвалось или статус выхода не пришёл.
	return &Error{Code: CodeUnreachable, Sent: true, Err: waitErr}
}

// capBuffer копит вывод до max байт и дальше отбрасывает; когда пришло больше max
// байт, один раз вызывает onFull. Запись всегда «успешна», чтобы сессия дочитала
// поток до конца.
type capBuffer struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	total  int
	max    int
	full   bool
	onFull func()
}

var _ io.Writer = (*capBuffer)(nil)

func (b *capBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.total += len(p)
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	if b.total > b.max && !b.full {
		b.full = true
		b.onFull()
	}
	return len(p), nil
}

// Bytes возвращает накопленный вывод.
func (b *capBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

// String скрывает содержимое: вывод скриптов в журнал не попадает.
func (b *capBuffer) String() string { return "[вывод скрыт]" }

// scriptMessageMax — предел длины сообщения скрипта в символах.
const scriptMessageMax = 200

// ScriptMessage возвращает причину падения скрипта каталога: первая строка stderr после
// метки «script_error: » (её печатает обёртка bootstrap). Текст — сообщение исключения
// PowerShell на машине, без вывода самого скрипта; управляющие символы убраны, длина
// ограничена. Нет метки — пустая строка: чужой вывод в журнал не попадает.
func ScriptMessage(stderr []byte) string {
	const label = "script_error:"
	s := string(stderr)
	i := strings.Index(s, label)
	if i < 0 {
		return ""
	}
	s = strings.TrimSpace(s[i+len(label):])
	if j := strings.IndexAny(s, "\r\n"); j >= 0 {
		s = s[:j]
	}
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > scriptMessageMax {
		s = string(r[:scriptMessageMax])
	}
	return strings.TrimSpace(s)
}
