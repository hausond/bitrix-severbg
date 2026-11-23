package routeros

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Code — код результата проверки связи с роутером. Значения совпадают с last_error_code контракта.
type Code string

// Коды ошибок проверки.
const (
	CodeTimeout         Code = "timeout"
	CodeRefused         Code = "refused"
	CodeHandshake       Code = "handshake"
	CodeAuthFailed      Code = "auth_failed"
	CodeHostKeyMismatch Code = "host_key_mismatch"
	CodeCommandFailed   Code = "command_failed"
	CodeOutputTooLarge  Code = "output_too_large"
)

// Error — отказ проверки связи. Текст — только код: тексты библиотеки ssh (адреса, имена) наружу не попадают, они
// доступны через Unwrap и в журнал не пишутся. Detail — безопасное объяснение для администратора (только для
// handshake: перечень несовпавших алгоритмов, без адресов).
type Error struct {
	Code   Code
	Detail string
	Err    error
}

func (e *Error) Error() string { return "routeros: " + string(e.Code) }

// Unwrap возвращает исходную ошибку (для errors.Is); в журнал её не писать.
func (e *Error) Unwrap() error { return e.Err }

// Target — куда и как подключаться. Пароль — открытое значение на время одного входа.
type Target struct {
	Host     string
	Port     int
	Username string
	Password string
	// HostKeySHA256 — запомненный отпечаток («SHA256:…»); пусто — ещё не запомнен (TOFU).
	HostKeySHA256 string
	// Legacy — разрешить устаревшие алгоритмы SSH (старые версии RouterOS).
	Legacy bool
	// Signer — вход по ключу (шаг 10.19c): если задан, пароль не используется. Закрытый ключ скрыт так же, как пароль.
	Signer ssh.Signer
}

// String, GoString и LogValue скрывают всё содержимое: адрес, логин и пароль не должны попасть в журнал и
// сообщения об ошибках через форматирование.
func (Target) String() string   { return "[цель SSH скрыта]" }
func (Target) GoString() string { return "[цель SSH скрыта]" }

// LogValue скрывает содержимое в slog.
func (Target) LogValue() slog.Value { return slog.StringValue("[цель SSH скрыта]") }

// Result — итог проверки связи.
type Result struct {
	Info Info
	// Authenticated — вход выполнен (даже если команды потом не удались).
	Authenticated bool
	// Fingerprint — отпечаток ключа, который предъявил роутер (пусто, если до обмена ключами не дошли).
	Fingerprint string
}

// Checker проверяет связь с роутером. Реализация — Client. Ошибка — всегда *Error (при ошибке Result может нести
// Authenticated и Fingerprint).
type Checker interface {
	Check(ctx context.Context, t Target) (Result, error)
}

// Config — настройки клиента.
type Config struct {
	// DialTimeout — установка соединения, рукопожатие и вход (по умолчанию 10 с).
	DialTimeout time.Duration
	// CmdTimeout — одна команда (по умолчанию 15 с).
	CmdTimeout time.Duration
	// SessionTimeout — весь сеанс от подключения до закрытия (по умолчанию 30 с).
	SessionTimeout time.Duration
	// MaxOutput — предел вывода одной команды в байтах (по умолчанию 1 МиБ).
	MaxOutput int
	// CollectTimeout — весь сеанс сбора устройств (по умолчанию 60 с).
	CollectTimeout time.Duration
	// CollectMaxOutput — общий предел вывода всех команд одного сбора (по умолчанию 4 МиБ).
	CollectMaxOutput int
	// RefreshTimeout — весь сеанс обновления данных роутера с разделами (по умолчанию 120 с).
	RefreshTimeout time.Duration
	// RefreshMaxOutput — общий предел вывода всех команд обновления (по умолчанию 8 МиБ).
	RefreshMaxOutput int
	// ExportTimeout — срок команды экспорта конфигурации (по умолчанию 60 с); ExportMaxBytes — предел её вывода.
	ExportTimeout  time.Duration
	ExportMaxBytes int
	// ObjectComments — запрашивать comment у интерфейсов, правил firewall, очередей, адресов и маршрутов
	// (PC_ADMIN_ROUTER_COLLECT_OBJECT_COMMENTS; по умолчанию нет). Комментарии аренд, ARP, Wi-Fi и пользователей не
	// запрашиваются никогда.
	ObjectComments bool
	// LeaseComments — запрашивать comment у аренд DHCP (PC_ADMIN_ROUTER_COLLECT_LEASE_COMMENTS): название устройства из
	// Winbox. Комментарии ARP, Wi-Fi и пользователей не запрашиваются никогда.
	LeaseComments bool
	// ScpHeaderTimeout — сколько ждать заголовок файла от серверной части scp роутера (по умолчанию 15 с): нет заголовка —
	// роутер не отдаёт файл по SCP.
	ScpHeaderTimeout time.Duration
	// Dial — подмена установки соединения (тесты); nil — net.Dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// Значения по умолчанию.
const (
	DefaultDialTimeout    = 10 * time.Second
	DefaultCmdTimeout     = 15 * time.Second
	DefaultSessionTimeout = 30 * time.Second
	DefaultMaxOutput      = 1 << 20
)

// Client — SSH-исполнитель проверки связи. Безопасен для горутин; одновременность ограничивает вызывающий.
type Client struct{ cfg Config }

// New создаёт клиент; нули в Config заменяются значениями по умолчанию.
func New(cfg Config) *Client {
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = DefaultDialTimeout
	}
	if cfg.CmdTimeout <= 0 {
		cfg.CmdTimeout = DefaultCmdTimeout
	}
	if cfg.SessionTimeout <= 0 {
		cfg.SessionTimeout = DefaultSessionTimeout
	}
	if cfg.MaxOutput <= 0 {
		cfg.MaxOutput = DefaultMaxOutput
	}
	if cfg.CollectTimeout <= 0 {
		cfg.CollectTimeout = DefaultCollectTimeout
	}
	if cfg.CollectMaxOutput <= 0 {
		cfg.CollectMaxOutput = DefaultCollectMaxOutput
	}
	if cfg.RefreshTimeout <= 0 {
		cfg.RefreshTimeout = DefaultRefreshTimeout
	}
	if cfg.RefreshMaxOutput <= 0 {
		cfg.RefreshMaxOutput = DefaultRefreshMaxOutput
	}
	if cfg.ExportTimeout <= 0 {
		cfg.ExportTimeout = DefaultExportTimeout
	}
	if cfg.ScpHeaderTimeout <= 0 {
		cfg.ScpHeaderTimeout = 15 * time.Second
	}
	if cfg.ExportMaxBytes <= 0 {
		cfg.ExportMaxBytes = domain.DefaultConfigMaxBytes
	}
	return &Client{cfg: cfg}
}

var _ Checker = (*Client)(nil)

// Check: один SSH-вход (одна попытка пароля, без повторов и без pty), затем команды из Commands по очереди, каждая в
// своём канале того же соединения. Ничего, кроме этих констант, на роутер не отправляется.
func (c *Client) Check(ctx context.Context, t Target) (Result, error) {
	sctx, cancel := context.WithTimeout(ctx, c.cfg.SessionTimeout)
	defer cancel()

	var res Result
	client, err := c.connect(sctx, t, &res)
	if err != nil {
		return res, err
	}
	defer client.Close()
	res.Authenticated = true

	// Закрытие соединения по истечении срока сеанса прерывает зависшую команду.
	stop := context.AfterFunc(sctx, func() { _ = client.Close() })
	defer stop()

	if err := c.identify(sctx, client, &res); err != nil {
		return res, err
	}
	return res, nil
}

// identify выполняет три команды сведений о роутере (имя, ресурсы, плата) и записывает их в res.Info.
func (c *Client) identify(sctx context.Context, client *ssh.Client, res *Result) error {
	ident, err := c.run(sctx, client, CmdIdentity)
	if err != nil {
		return err
	}
	name, ok := ParseIdentity(CleanOutput(ident))
	if !ok {
		return &Error{Code: CodeCommandFailed}
	}
	resource, err := c.run(sctx, client, CmdResource)
	if err != nil {
		return err
	}
	info, ok := ParseResource(CleanOutput(resource))
	if !ok {
		return &Error{Code: CodeCommandFailed}
	}
	info.Identity = name

	// RouterBOARD может отсутствовать (CHR, x86): любой отказ этой команды, кроме таймаута и слишком большого
	// вывода, — не ошибка.
	rb, err := c.run(sctx, client, CmdRouterboard)
	var se *Error
	switch {
	case err == nil:
		if model, ok := ParseRouterboard(CleanOutput(rb)); ok {
			info.Model, info.Routerboard = model, true
		}
	case errors.As(err, &se) && (se.Code == CodeCommandFailed):
	default:
		return err
	}
	if info.Model == "" {
		info.Model = info.BoardName
	}
	res.Info = info
	return nil
}

// connect устанавливает соединение и выполняет вход: одна попытка пароля. В res пишется отпечаток ключа хоста, как
// только роутер его предъявил.
func (c *Client) connect(ctx context.Context, t Target, res *Result) (*ssh.Client, error) {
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
		res.Fingerprint = fingerprint
		mu.Unlock()
	}()
	cfg := sshConfig(t)
	cfg.HostKeyCallback = hostKey
	cfg.Timeout = c.cfg.DialTimeout

	addr := net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
	dctx, cancel := context.WithTimeout(ctx, c.cfg.DialTimeout)
	defer cancel()
	conn, err := c.dial(dctx, addr)
	if err != nil {
		return nil, dialError(ctx, dctx, err)
	}
	stop := context.AfterFunc(dctx, func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(c.cfg.DialTimeout))
	sc, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if !stop() && err == nil {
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

// sshConfig собирает настройки клиента. Одна парольная попытка: ssh.Password не повторяется (в отличие от
// PasswordCallback). Порядок алгоритмов фиксирован, чтобы отпечаток и поведение не «плавали» от версии библиотеки.
func sshConfig(t Target) *ssh.ClientConfig {
	cfg := &ssh.ClientConfig{
		User:          t.Username,
		Auth:          authMethods(t),
		ClientVersion: "SSH-2.0-pc-admin",
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
			ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256},
	}
	if t.Legacy {
		applyLegacy(cfg)
	}
	return cfg
}

// authMethods — способ входа: по ключу, если он задан, иначе одна попытка пароля.
func authMethods(t Target) []ssh.AuthMethod {
	if t.Signer != nil {
		return []ssh.AuthMethod{ssh.PublicKeys(t.Signer)}
	}
	return []ssh.AuthMethod{ssh.Password(t.Password)}
}

// Устаревшие алгоритмы для старых RouterOS (флаг legacy_ssh): SHA-1 в обмене ключами и подписи ключа хоста,
// CBC-шифры. Эти значения поддерживает закреплённая golang.org/x/crypto (v0.33.0) без повышения go в go.mod.
func applyLegacy(cfg *ssh.ClientConfig) {
	cfg.KeyExchanges = []string{
		"curve25519-sha256", "curve25519-sha256" + "@libssh.org", "ecdh-sha2-nistp256", "ecdh-sha2-nistp384", "ecdh-sha2-nistp521",
		"diffie-hellman-group14-sha256", "diffie-hellman-group14-sha1", "diffie-hellman-group1-sha1",
	}
	cfg.Ciphers = []string{
		"aes128-gcm" + "@openssh.com", "aes256-gcm" + "@openssh.com", "chacha20-poly1305" + "@openssh.com",
		"aes128-ctr", "aes192-ctr", "aes256-ctr", "aes128-cbc", "3des-cbc",
	}
	cfg.HostKeyAlgorithms = append(cfg.HostKeyAlgorithms, ssh.KeyAlgoRSA)
}

// dialError переводит ошибку установки TCP-соединения: срок — timeout, остальное (порт закрыт, нет маршрута) — refused.
func dialError(ctx, dctx context.Context, err error) *Error {
	if timedOut(ctx, dctx, err) {
		return &Error{Code: CodeTimeout, Err: err}
	}
	return &Error{Code: CodeRefused, Err: err}
}

func timedOut(ctx, dctx context.Context, err error) bool {
	var ne net.Error
	return errors.Is(dctx.Err(), context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) ||
		errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}

// handshakeError переводит ошибку рукопожатия в код: отпечаток не совпал; срок вышел; роутер предъявил ключ, но
// пароль не принят; иначе — handshake с безопасным объяснением.
func handshakeError(ctx, dctx context.Context, err error, seen, mismatch bool) *Error {
	switch {
	case mismatch:
		return &Error{Code: CodeHostKeyMismatch, Err: err}
	case timedOut(ctx, dctx, err):
		return &Error{Code: CodeTimeout, Err: err}
	case seen && strings.Contains(err.Error(), "unable to authenticate"):
		return &Error{Code: CodeAuthFailed, Err: err}
	}
	return &Error{Code: CodeHandshake, Detail: HandshakeDetail(err), Err: err}
}

var (
	ipPortRe   = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b`)
	hostPortRe = regexp.MustCompile(`\[[0-9a-fA-F:.]+\](?::\d+)?`)
)

// maxDetailRunes — предел длины объяснения причины рукопожатия.
const maxDetailRunes = 300

// HandshakeDetail — текст причины ошибки рукопожатия из библиотеки для администратора: перечень алгоритмов,
// предложенных сторонами. Адреса (IPv4 и IPv6 с портом) вырезаются, управляющие символы убираются, длина
// ограничена. Библиотека не включает в сообщение ни пароль, ни логин, ни ключи.
func HandshakeDetail(err error) string {
	s := strings.ToValidUTF8(err.Error(), "")
	s = ipPortRe.ReplaceAllString(s, "<адрес>")
	s = hostPortRe.ReplaceAllString(s, "<адрес>")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxDetailRunes {
		s = string([]rune(s)[:maxDetailRunes])
	}
	return s
}

// run выполняет константную команду в новом канале без pty. Срок — CmdTimeout и остаток срока сеанса; вывод — до
// MaxOutput байт. Ненулевой код выхода — command_failed.
func (c *Client) run(ctx context.Context, client *ssh.Client, cmd string) ([]byte, error) {
	out, _, err := c.exec(ctx, client, cmd, c.cfg.MaxOutput)
	return out, err
}

// exec — выполнение константной команды с заданным пределом вывода. Помимо вывода возвращает и вывод ошибок (stderr):
// по нему сбор отличает «роутер не знает такой команды» от настоящего отказа.
func (c *Client) exec(ctx context.Context, client *ssh.Client, cmd string, maxOut int) (outBytes, errBytes []byte, _ error) {
	return c.execWith(ctx, client, cmd, maxOut, c.cfg.CmdTimeout)
}

// execWith — exec со своим сроком команды (экспорт конфигурации идёт дольше обычной команды чтения).
func (c *Client) execWith(ctx context.Context, client *ssh.Client, cmd string, maxOut int, cmdTimeout time.Duration) (outBytes, errBytes []byte, _ error) {
	sess, err := client.NewSession()
	if err != nil {
		return nil, nil, c.sessionError(ctx, err)
	}
	defer sess.Close()

	cctx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()
	var tooLarge atomic.Bool
	out := &capBuffer{max: maxOut, onFull: func() { tooLarge.Store(true); cancel() }}
	errBuf := &capBuffer{max: 16 << 10, onFull: func() {}}
	sess.Stdout, sess.Stderr = out, errBuf

	if err := sess.Start(cmd); err != nil {
		return nil, nil, c.sessionError(ctx, err)
	}
	done := make(chan error, 1)
	go func() { done <- sess.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-cctx.Done():
		_ = sess.Close()
		<-done
		waitErr = cctx.Err()
	}
	o, e := out.Bytes(), errBuf.Bytes()
	switch {
	case tooLarge.Load():
		return nil, nil, &Error{Code: CodeOutputTooLarge, Err: waitErr}
	case waitErr == nil:
		return o, e, nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(cctx.Err(), context.DeadlineExceeded):
		return nil, nil, &Error{Code: CodeTimeout, Err: waitErr}
	}
	return o, e, &Error{Code: CodeCommandFailed, Err: waitErr}
}

func (c *Client) sessionError(ctx context.Context, err error) *Error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &Error{Code: CodeTimeout, Err: err}
	}
	return &Error{Code: CodeCommandFailed, Err: err}
}

// capBuffer копит вывод до max байт и дальше отбрасывает; когда пришло больше max байт, один раз вызывает onFull.
type capBuffer struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	total  int
	max    int
	full   bool
	onFull func()
}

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

// String скрывает содержимое.
func (b *capBuffer) String() string { return "[вывод скрыт]" }
