package routeros

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

// secretValue — выдуманный пароль для тестов; в результатах и ошибках его быть не должно.
const secretValue = "pw-example-7391"

type recorder struct {
	mu   sync.Mutex
	cmds []string
}

func (r *recorder) commands() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.cmds...)
}

// routerOS — обработчик команд поддельного роутера; rec запоминает присланные команды.
func routerOS(rec *recorder, outputs map[string]sshxtest.Reply) sshxtest.Handler {
	return func(cmd string, _ []byte) sshxtest.Reply {
		rec.mu.Lock()
		rec.cmds = append(rec.cmds, cmd)
		rec.mu.Unlock()
		if r, ok := outputs[cmd]; ok {
			return r
		}
		return sshxtest.Reply{Stderr: []byte("bad command name"), Exit: 1}
	}
}

func okOutputs() map[string]sshxtest.Reply {
	return map[string]sshxtest.Reply{
		CmdIdentity:    {Stdout: []byte(identityV7)},
		CmdResource:    {Stdout: []byte(resourceV7)},
		CmdRouterboard: {Stdout: []byte(routerboardV7)},
	}
}

func newClient(srv *sshxtest.Server, mod func(*Config)) *Client {
	cfg := Config{DialTimeout: 2 * time.Second, CmdTimeout: 2 * time.Second, SessionTimeout: 5 * time.Second, Dial: srv.Dial}
	if mod != nil {
		mod(&cfg)
	}
	return New(cfg)
}

func target(srv *sshxtest.Server) Target {
	host, port, _ := net.SplitHostPort(srv.Addr())
	p, _ := strconv.Atoi(port)
	return Target{Host: host, Port: p, Username: "admin", Password: secretValue}
}

func wantCode(t *testing.T, err error, code Code) *Error {
	t.Helper()
	var re *Error
	if !errors.As(err, &re) || re.Code != code {
		t.Fatalf("ошибка = %v; ожидался код %s", err, code)
	}
	return re
}

func TestCheckOK(t *testing.T) {
	rec := &recorder{}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec, okOutputs())})
	res, err := newClient(srv, nil).Check(context.Background(), target(srv))
	if err != nil {
		t.Fatal(err)
	}
	i := res.Info
	if i.Identity != "router-example-1" || i.Version != "7.14.3 (stable)" || i.BoardName != "hEX" || i.Model != "RB750Gr3" ||
		!i.HasUptime || i.Uptime != 3*86400+4*3600+5*60+6 {
		t.Fatalf("сведения: %+v", i)
	}
	if !res.Authenticated || res.Fingerprint != srv.HostKeyFingerprint() {
		t.Fatalf("authenticated=%v fingerprint=%q", res.Authenticated, res.Fingerprint)
	}
	// На роутер ушли ровно три команды из списка и по порядку, одним соединением и одной парольной попыткой.
	if got := rec.commands(); strings.Join(got, "|") != strings.Join(Commands, "|") {
		t.Fatalf("команды: %q", got)
	}
	if srv.Connections() != 1 {
		t.Fatalf("соединений %d", srv.Connections())
	}
	if m := srv.AuthMethods(); len(m) != 1 || m[0] != "password" {
		t.Fatalf("попытки входа: %v", m)
	}
}

func TestCheckPinnedFingerprintMatches(t *testing.T) {
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(&recorder{}, okOutputs())})
	tg := target(srv)
	tg.HostKeySHA256 = srv.HostKeyFingerprint()
	if _, err := newClient(srv, nil).Check(context.Background(), tg); err != nil {
		t.Fatal(err)
	}
}

func TestCheckCHRWithoutRouterboard(t *testing.T) {
	out := map[string]sshxtest.Reply{
		CmdIdentity:    {Stdout: []byte("name: chr-example\n")},
		CmdResource:    {Stdout: []byte(resourceCHR)},
		CmdRouterboard: {Stdout: []byte(routerboardCHR)},
	}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(&recorder{}, out)})
	res, err := newClient(srv, nil).Check(context.Background(), target(srv))
	if err != nil {
		t.Fatal(err)
	}
	if res.Info.Model != "CHR" || res.Info.Routerboard || res.Info.Version != "7.15 (stable)" {
		t.Fatalf("CHR: %+v", res.Info)
	}
	// Команда routerboard может и вовсе завершиться ошибкой — это не отказ проверки.
	delete(out, CmdRouterboard)
	res, err = newClient(srv, nil).Check(context.Background(), target(srv))
	if err != nil || res.Info.Model != "CHR" {
		t.Fatalf("без routerboard: %+v %v", res.Info, err)
	}
}

func TestCheckAuthFailedSingleAttempt(t *testing.T) {
	rec := &recorder{}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: "другой-example", Handler: routerOS(rec, okOutputs())})
	res, err := newClient(srv, nil).Check(context.Background(), target(srv))
	re := wantCode(t, err, CodeAuthFailed)
	if res.Authenticated {
		t.Fatal("вход не должен считаться выполненным")
	}
	if res.Fingerprint != srv.HostKeyFingerprint() {
		t.Fatalf("отпечаток: %q", res.Fingerprint)
	}
	// Ровно одна попытка пароля: больше на роутер не отправляется ничего (иначе адрес попадёт в чёрный список).
	if m := srv.AuthMethods(); len(m) != 1 || m[0] != "password" {
		t.Fatalf("попытки входа: %v", m)
	}
	if len(rec.commands()) != 0 || srv.Connections() != 1 {
		t.Fatalf("команд %d, соединений %d", len(rec.commands()), srv.Connections())
	}
	if strings.Contains(re.Error()+fmt.Sprint(re.Detail), secretValue) {
		t.Fatal("пароль попал в текст ошибки")
	}
}

func TestCheckHostKeyMismatchSendsNoPassword(t *testing.T) {
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(&recorder{}, okOutputs())})
	tg := target(srv)
	tg.HostKeySHA256 = ssh.FingerprintSHA256(sshxtest.NewSigner(t).PublicKey())
	res, err := newClient(srv, nil).Check(context.Background(), tg)
	wantCode(t, err, CodeHostKeyMismatch)
	if res.Authenticated || res.Fingerprint != srv.HostKeyFingerprint() {
		t.Fatalf("authenticated=%v fingerprint=%q", res.Authenticated, res.Fingerprint)
	}
	if m := srv.AuthMethods(); len(m) != 0 {
		t.Fatalf("пароль отправлен на хост с другим ключом: %v", m)
	}
}

func TestCheckRefused(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	_ = ln.Close()
	p, _ := strconv.Atoi(port)
	c := New(Config{DialTimeout: time.Second})
	_, err = c.Check(context.Background(), Target{Host: host, Port: p, Username: "admin", Password: secretValue})
	wantCode(t, err, CodeRefused)
}

func TestCheckDialTimeout(t *testing.T) {
	block := func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	c := New(Config{DialTimeout: 100 * time.Millisecond, SessionTimeout: time.Second, Dial: block})
	start := time.Now()
	_, err := c.Check(context.Background(), Target{Host: "192.0.2.1", Port: 22, Username: "admin", Password: secretValue})
	wantCode(t, err, CodeTimeout)
	if time.Since(start) > 2*time.Second {
		t.Fatal("таймаут сработал поздно")
	}
}

func TestCheckSilentServerTimesOutInHandshake(t *testing.T) {
	// Сервер принял TCP и молчит: рукопожатие обрывается по сроку соединения.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			defer c.Close()
			time.Sleep(2 * time.Second)
		}
	}()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	p, _ := strconv.Atoi(port)
	c := New(Config{DialTimeout: 200 * time.Millisecond, SessionTimeout: 3 * time.Second})
	_, err = c.Check(context.Background(), Target{Host: host, Port: p, Username: "admin", Password: secretValue})
	wantCode(t, err, CodeTimeout)
}

func TestCheckCommandTimeout(t *testing.T) {
	out := okOutputs()
	out[CmdResource] = sshxtest.Reply{Hang: true}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(&recorder{}, out)})
	c := newClient(srv, func(c *Config) { c.CmdTimeout = 300 * time.Millisecond })
	res, err := c.Check(context.Background(), target(srv))
	wantCode(t, err, CodeTimeout)
	if !res.Authenticated {
		t.Fatal("вход был выполнен до зависшей команды")
	}
}

func TestCheckOutputTooLarge(t *testing.T) {
	out := okOutputs()
	out[CmdResource] = sshxtest.Reply{Stdout: []byte(strings.Repeat("x", 5000))}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(&recorder{}, out)})
	c := newClient(srv, func(c *Config) { c.MaxOutput = 1024 })
	_, err := c.Check(context.Background(), target(srv))
	wantCode(t, err, CodeOutputTooLarge)
}

func TestCheckCommandFailed(t *testing.T) {
	for name, mod := range map[string]func(map[string]sshxtest.Reply){
		"identity с кодом 1": func(o map[string]sshxtest.Reply) { o[CmdIdentity] = sshxtest.Reply{Exit: 1} },
		"resource — мусор":   func(o map[string]sshxtest.Reply) { o[CmdResource] = sshxtest.Reply{Stdout: []byte("<html>")} },
		"identity пустой":    func(o map[string]sshxtest.Reply) { o[CmdIdentity] = sshxtest.Reply{} },
	} {
		t.Run(name, func(t *testing.T) {
			out := okOutputs()
			mod(out)
			srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(&recorder{}, out)})
			_, err := newClient(srv, nil).Check(context.Background(), target(srv))
			wantCode(t, err, CodeCommandFailed)
		})
	}
}

func TestCheckConnectionDropped(t *testing.T) {
	out := okOutputs()
	out[CmdIdentity] = sshxtest.Reply{Drop: true}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(&recorder{}, out)})
	_, err := newClient(srv, nil).Check(context.Background(), target(srv))
	wantCode(t, err, CodeCommandFailed)
}

func TestCheckHandshakeAlgorithmMismatchAndLegacy(t *testing.T) {
	// «Старый» роутер: только шифр aes128-cbc и обмен ключами group14-sha1.
	old := func(c *ssh.ServerConfig) {
		c.Ciphers = []string{"aes128-cbc"}
		c.KeyExchanges = []string{"diffie-hellman-group14-sha1"}
	}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(&recorder{}, okOutputs()), Configure: old})
	_, err := newClient(srv, nil).Check(context.Background(), target(srv))
	re := wantCode(t, err, CodeHandshake)
	if re.Detail == "" || strings.Contains(re.Detail, secretValue) || ipPortRe.MatchString(re.Detail) || len([]rune(re.Detail)) > maxDetailRunes {
		t.Fatalf("detail небезопасен или пуст: %q", re.Detail)
	}
	// С флагом legacy_ssh тот же роутер отвечает.
	tg := target(srv)
	tg.Legacy = true
	res, err := newClient(srv, nil).Check(context.Background(), tg)
	if err != nil || res.Info.Identity != "router-example-1" {
		t.Fatalf("legacy: %+v %v", res.Info, err)
	}
}

func TestHandshakeDetailStripsAddresses(t *testing.T) {
	err := errors.New("ssh: handshake failed: dial 203.0.113.5:22 [2001:db8::1]:22 no common algorithm\x00\x1b[31m")
	got := HandshakeDetail(err)
	if strings.Contains(got, "203.0.113.5") || strings.Contains(got, "2001:db8") || strings.ContainsAny(got, "\x00\x1b") {
		t.Fatalf("detail: %q", got)
	}
	if !strings.Contains(got, "no common algorithm") {
		t.Fatalf("потеряна причина: %q", got)
	}
	long := errors.New(strings.Repeat("ы", 1000))
	if n := len([]rune(HandshakeDetail(long))); n != maxDetailRunes {
		t.Fatalf("длина %d", n)
	}
}

func TestSecretsNeverFormatted(t *testing.T) {
	tg := Target{Host: "192.0.2.10", Port: 22, Username: "admin-example", Password: secretValue}
	for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
		got := fmt.Sprintf(f, tg)
		if strings.Contains(got, secretValue) || strings.Contains(got, "192.0.2.10") || strings.Contains(got, "admin-example") {
			t.Errorf("Target %s раскрывает данные: %s", f, got)
		}
		got = fmt.Sprintf(f, &tg)
		if strings.Contains(got, secretValue) {
			t.Errorf("*Target %s раскрывает пароль: %s", f, got)
		}
	}
	e := &Error{Code: CodeAuthFailed, Detail: "x", Err: errors.New("ssh: unable to authenticate")}
	if strings.Contains(e.Error(), secretValue) {
		t.Fatal("ошибка раскрывает пароль")
	}
}
