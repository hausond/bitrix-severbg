package sshx_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/sshx"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

const testPassword = "example-password-0123"

func okHandler(string, []byte) sshxtest.Reply {
	return sshxtest.Reply{Stdout: []byte(`{"ok":true}` + "\n")}
}

// newClient собирает клиент, подключённый к поддельному серверу, с учётными
// данными: пароль testPassword и ключ signer (на сервере разрешён после AuthorizeKey).
func newClient(t *testing.T, srv *sshxtest.Server, mod func(*sshx.Config)) (*sshx.Client, ssh.Signer) {
	t.Helper()
	signer := sshxtest.NewSigner(t)
	cfg := sshx.Config{
		User: "admin", Password: testPassword, Signer: signer, Port: 22,
		DialTimeout: 2 * time.Second, CmdTimeout: 3 * time.Second, Concurrency: 4, Dial: srv.Dial,
	}
	if mod != nil {
		mod(&cfg)
	}
	c, err := sshx.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c, signer
}

func codeOf(t *testing.T, err error) sshx.Code {
	t.Helper()
	var se *sshx.Error
	if !errors.As(err, &se) {
		t.Fatalf("ожидалась *sshx.Error, получено %v", err)
	}
	return se.Code
}

func TestClient_PasswordSuccess(t *testing.T) {
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: testPassword, Handler: okHandler})
	c, _ := newClient(t, srv, nil)
	res, err := c.Run(context.Background(), sshx.Target{Host: "10.0.0.1", Auth: sshx.AuthPassword}, "param($P)", map[string]string{"a": "b"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Authenticated || res.HostKeySHA256 != srv.HostKeyFingerprint() || !strings.Contains(string(res.Stdout), `"ok":true`) {
		t.Errorf("результат: %+v", res)
	}
	if got := srv.AuthMethods(); len(got) != 1 || got[0] != "password" {
		t.Errorf("способы входа: %v", got)
	}
}

func TestClient_KeyAuth(t *testing.T) {
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: testPassword, Handler: okHandler})
	c, signer := newClient(t, srv, nil)
	target := sshx.Target{Host: "10.0.0.1", Auth: sshx.AuthKey}

	// Ключ не разрешён — отказ входа, молчаливого перехода на пароль нет.
	_, err := c.Run(context.Background(), target, "param($P)", nil)
	if codeOf(t, err) != sshx.CodeAuthFailed {
		t.Fatalf("ключ не разрешён: %v", err)
	}
	for _, m := range srv.AuthMethods() {
		if m == "password" {
			t.Fatalf("пароль пробовали при входе по ключу: %v", srv.AuthMethods())
		}
	}

	srv.AuthorizeKey(signer.PublicKey())
	if _, err := c.Run(context.Background(), target, "param($P)", nil); err != nil {
		t.Fatalf("вход по ключу: %v", err)
	}
}

func TestClient_WrongPassword(t *testing.T) {
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: "example-other-password", Handler: okHandler})
	c, _ := newClient(t, srv, nil)
	res, err := c.Run(context.Background(), sshx.Target{Host: "10.0.0.1", Auth: sshx.AuthPassword}, "param($P)", nil)
	if codeOf(t, err) != sshx.CodeAuthFailed {
		t.Fatalf("ожидался ssh_auth_failed: %v", err)
	}
	if res.Authenticated || res.HostKeySHA256 == "" {
		t.Errorf("отпечаток хоста известен, вход не выполнен: %+v", res)
	}
	if strings.Contains(err.Error(), testPassword) {
		t.Error("пароль в тексте ошибки")
	}
}

func TestClient_MachinePasswordPriority(t *testing.T) {
	ownPW := "example-machine-own-pass"
	// Сервер принимает только пароль машины; эталонный пароль клиента не годится.
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: ownPW, Handler: okHandler})
	c, _ := newClient(t, srv, nil)

	// Своего пароля у цели нет — идёт эталонный: отказ входа.
	_, err := c.Run(context.Background(), sshx.Target{Host: "10.0.0.1", Auth: sshx.AuthPassword}, "param($P)", nil)
	if codeOf(t, err) != sshx.CodeAuthFailed {
		t.Fatalf("эталонный пароль должен быть отвергнут: %v", err)
	}
	// Пароль машины важнее эталонного: вход выполняется.
	res, err := c.Run(context.Background(), sshx.Target{Host: "10.0.0.1", Auth: sshx.AuthPassword, Password: ownPW},
		"param($P)", nil)
	if err != nil || !res.Authenticated {
		t.Fatalf("вход со своим паролем машины: %v (%+v)", err, res)
	}

	// Своего пароля нет, эталонного нет — CanAuth запрещает и соединения не открывает.
	noPw, _ := newClient(t, srv, func(cfg *sshx.Config) { cfg.Password = "" })
	if noPw.CanAuth(sshx.AuthPassword, ownPW) != true {
		t.Error("CanAuth: пароль машины без эталонного должен проходить")
	}
	if noPw.CanAuth(sshx.AuthPassword, "") != false {
		t.Error("CanAuth: без пароля машины и эталонного не должен проходить")
	}
	_, err = noPw.Run(context.Background(), sshx.Target{Host: "10.0.0.1", Auth: sshx.AuthPassword}, "param($P)", nil)
	if codeOf(t, err) != sshx.CodeNotConfigured {
		t.Fatalf("без паролей ожидался ssh_not_configured: %v", err)
	}
}

func TestClient_NotConfigured(t *testing.T) {
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: testPassword, Handler: okHandler})
	c, _ := newClient(t, srv, func(cfg *sshx.Config) { cfg.Password, cfg.Signer = "", nil })
	for _, a := range []sshx.Auth{sshx.AuthPassword, sshx.AuthKey} {
		_, err := c.Run(context.Background(), sshx.Target{Host: "10.0.0.1", Auth: a}, "param($P)", nil)
		if codeOf(t, err) != sshx.CodeNotConfigured {
			t.Errorf("способ %d: %v", a, err)
		}
	}
	if srv.Connections() != 0 {
		t.Error("без учётных данных соединения быть не должно")
	}
}

func TestClient_HostKeyTOFU(t *testing.T) {
	srvA := sshxtest.NewServer(t, sshxtest.Options{Password: testPassword, Handler: okHandler})
	srvB := sshxtest.NewServer(t, sshxtest.Options{Password: testPassword, Handler: okHandler})
	cA, _ := newClient(t, srvA, nil)
	cB, _ := newClient(t, srvB, nil)

	// Первое подключение: отпечаток не известен, клиент его сообщает.
	first, err := cA.Run(context.Background(), sshx.Target{Host: "h", Auth: sshx.AuthPassword}, "param($P)", nil)
	if err != nil || first.HostKeySHA256 != srvA.HostKeyFingerprint() {
		t.Fatalf("первое подключение: %v %+v", err, first)
	}
	// Тот же отпечаток — проходит.
	if _, err := cA.Run(context.Background(), sshx.Target{Host: "h", Auth: sshx.AuthPassword, HostKeySHA256: first.HostKeySHA256},
		"param($P)", nil); err != nil {
		t.Fatalf("тот же отпечаток: %v", err)
	}
	// На том же адресе другой ключ хоста — отказ до любой попытки входа.
	res, err := cB.Run(context.Background(), sshx.Target{Host: "h", Auth: sshx.AuthPassword, HostKeySHA256: first.HostKeySHA256},
		"param($P)", nil)
	if codeOf(t, err) != sshx.CodeHostKeyMismatch {
		t.Fatalf("смена ключа хоста: %v", err)
	}
	if res.Authenticated || len(srvB.AuthMethods()) != 0 {
		t.Errorf("при несовпадении пароль отправлять нельзя: %+v %v", res, srvB.AuthMethods())
	}
}

func TestClient_CommandTimeout(t *testing.T) {
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: testPassword,
		Handler: func(string, []byte) sshxtest.Reply { return sshxtest.Reply{Hang: true} }})
	c, _ := newClient(t, srv, func(cfg *sshx.Config) { cfg.CmdTimeout = 300 * time.Millisecond })
	start := time.Now()
	_, err := c.Run(context.Background(), sshx.Target{Host: "h", Auth: sshx.AuthPassword}, "param($P)", nil)
	var se *sshx.Error
	if !errors.As(err, &se) || se.Code != sshx.CodeTimeout || !se.Sent {
		t.Fatalf("ожидался command_timeout после отправки: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("таймаут не сработал вовремя: %v", time.Since(start))
	}
}

func TestClient_OutputLimit(t *testing.T) {
	big := bytes.Repeat([]byte("x"), 10<<10)
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: testPassword,
		Handler: func(string, []byte) sshxtest.Reply { return sshxtest.Reply{Stdout: big} }})
	c, _ := newClient(t, srv, func(cfg *sshx.Config) { cfg.MaxOutput = 1024 })
	res, err := c.Run(context.Background(), sshx.Target{Host: "h", Auth: sshx.AuthPassword}, "param($P)", nil)
	if codeOf(t, err) != sshx.CodeOutputTooLarge {
		t.Fatalf("ожидался output_too_large: %v", err)
	}
	if len(res.Stdout) > 1024 {
		t.Errorf("вывод не ограничен: %d байт", len(res.Stdout))
	}
}

func TestClient_ExitCodeAndDrop(t *testing.T) {
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: testPassword,
		Handler: func(string, []byte) sshxtest.Reply { return sshxtest.Reply{Exit: 3, Stderr: []byte("boom")} }})
	c, _ := newClient(t, srv, nil)
	res, err := c.Run(context.Background(), sshx.Target{Host: "h", Auth: sshx.AuthPassword}, "param($P)", nil)
	if codeOf(t, err) != sshx.CodeScriptFailed || res.ExitCode != 3 {
		t.Fatalf("код выхода: %v %+v", err, res)
	}

	drop := sshxtest.NewServer(t, sshxtest.Options{Password: testPassword,
		Handler: func(string, []byte) sshxtest.Reply { return sshxtest.Reply{Drop: true} }})
	c2, _ := newClient(t, drop, nil)
	_, err = c2.Run(context.Background(), sshx.Target{Host: "h", Auth: sshx.AuthPassword}, "param($P)", nil)
	var se *sshx.Error
	if !errors.As(err, &se) || se.Code != sshx.CodeUnreachable || !se.Sent {
		t.Fatalf("обрыв после отправки: %v", err)
	}
}

func TestClient_Unreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // порт закрыт
	c, err := sshx.New(sshx.Config{User: "admin", Password: testPassword, Port: 22, DialTimeout: time.Second,
		CmdTimeout: time.Second, Concurrency: 1,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Run(context.Background(), sshx.Target{Host: "h", Auth: sshx.AuthPassword}, "param($P)", nil)
	var se *sshx.Error
	if !errors.As(err, &se) || se.Code != sshx.CodeUnreachable || se.Sent {
		t.Fatalf("ожидался ssh_unreachable до отправки: %v", err)
	}
}

func TestClient_ContextCanceled(t *testing.T) {
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: testPassword,
		Handler: func(string, []byte) sshxtest.Reply { return sshxtest.Reply{Hang: true} }})
	c, _ := newClient(t, srv, nil)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	_, err := c.Run(ctx, sshx.Target{Host: "h", Auth: sshx.AuthPassword}, "param($P)", nil)
	if codeOf(t, err) != sshx.CodeCanceled || !errors.Is(err, context.Canceled) {
		t.Fatalf("ожидалась отмена: %v", err)
	}
}

func TestClient_ConcurrencyLimit(t *testing.T) {
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: testPassword,
		Handler: func(string, []byte) sshxtest.Reply {
			time.Sleep(100 * time.Millisecond) // имитация работы скрипта
			return sshxtest.Reply{Stdout: []byte("{}\n")}
		}})
	c, _ := newClient(t, srv, func(cfg *sshx.Config) { cfg.Concurrency = 2 })
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Run(context.Background(), sshx.Target{Host: "h", Auth: sshx.AuthPassword}, "param($P)", nil); err != nil {
				t.Errorf("запуск: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := srv.MaxConcurrent(); got < 1 || got > 2 {
		t.Errorf("одновременных команд: %d, предел 2", got)
	}
	if srv.Connections() != 8 {
		t.Errorf("соединений: %d, ожидалось 8", srv.Connections())
	}
}

func TestClient_BackgroundLeavesSlotForManual(t *testing.T) {
	gate := make(chan struct{})
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: testPassword,
		Handler: func(string, []byte) sshxtest.Reply {
			<-gate
			return sshxtest.Reply{Stdout: []byte("{}\n")}
		}})
	c, _ := newClient(t, srv, func(cfg *sshx.Config) { cfg.Concurrency = 2 })
	target := sshx.Target{Host: "h", Auth: sshx.AuthPassword}
	run := func(ctx context.Context, wg *sync.WaitGroup) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = c.Run(ctx, target, "param($P)", nil)
		}()
	}
	var wg sync.WaitGroup
	bg := sshx.WithBackground(context.Background())
	run(bg, &wg) // фоновый запуск занимает один слот из двух
	waitConns(t, srv, 1)
	run(bg, &wg) // второй фоновый — не должен занять последний слот
	time.Sleep(400 * time.Millisecond)
	if n := srv.Connections(); n != 1 {
		t.Fatalf("фоновый запуск занял последний слот: %d соединений", n)
	}
	run(context.Background(), &wg) // ручное действие занимает оставшийся слот сразу
	waitConns(t, srv, 2)
	close(gate)
	wg.Wait()
	if n := srv.Connections(); n != 3 {
		t.Errorf("после освобождения слотов второй фоновый запуск должен выполниться: %d соединений", n)
	}
}

func TestClient_BackgroundSingleSlotHasNoReserve(t *testing.T) {
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: testPassword, Handler: okHandler})
	c, _ := newClient(t, srv, func(cfg *sshx.Config) { cfg.Concurrency = 1 })
	ctx, cancel := context.WithTimeout(sshx.WithBackground(context.Background()), 3*time.Second)
	defer cancel()
	if _, err := c.Run(ctx, sshx.Target{Host: "h", Auth: sshx.AuthPassword}, "param($P)", nil); err != nil {
		t.Fatalf("при единственном слоте фоновый запуск должен работать: %v", err)
	}
}

func TestClient_BackgroundWaitIsCancelable(t *testing.T) {
	gate := make(chan struct{})
	defer close(gate)
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: testPassword,
		Handler: func(string, []byte) sshxtest.Reply { <-gate; return sshxtest.Reply{Stdout: []byte("{}\n")} }})
	c, _ := newClient(t, srv, func(cfg *sshx.Config) { cfg.Concurrency = 2 })
	target := sshx.Target{Host: "h", Auth: sshx.AuthPassword}
	go func() { _, _ = c.Run(sshx.WithBackground(context.Background()), target, "param($P)", nil) }()
	waitConns(t, srv, 1)
	ctx, cancel := context.WithCancel(sshx.WithBackground(context.Background()))
	time.AfterFunc(300*time.Millisecond, cancel)
	_, err := c.Run(ctx, target, "param($P)", nil)
	if err == nil || codeOf(t, err) != sshx.CodeCanceled {
		t.Fatalf("ожидание резерва должно прерываться отменой: %v", err)
	}
	if srv.Connections() != 1 {
		t.Errorf("ожидавший запуск не должен был соединяться: %d", srv.Connections())
	}
}

func waitConns(t *testing.T, srv *sshxtest.Server, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for srv.Connections() < n {
		if time.Now().After(deadline) {
			t.Fatalf("не дождались %d соединений, есть %d", n, srv.Connections())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestNew_Validation(t *testing.T) {
	base := sshx.Config{User: "admin", Port: 22, DialTimeout: time.Second, CmdTimeout: time.Second, Concurrency: 1}
	for name, mod := range map[string]func(*sshx.Config){
		"no_user":        func(c *sshx.Config) { c.User = "" },
		"bad_port":       func(c *sshx.Config) { c.Port = 0 },
		"no_dial":        func(c *sshx.Config) { c.DialTimeout = 0 },
		"no_cmd":         func(c *sshx.Config) { c.CmdTimeout = 0 },
		"no_concurrency": func(c *sshx.Config) { c.Concurrency = 0 },
	} {
		cfg := base
		mod(&cfg)
		if _, err := sshx.New(cfg); err == nil {
			t.Errorf("%s: ожидалась ошибка", name)
		}
	}
}
