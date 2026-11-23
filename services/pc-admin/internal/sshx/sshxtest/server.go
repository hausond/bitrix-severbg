// Package sshxtest — поддельный SSH-сервер для тестов: настоящий протокол SSH на
// x/crypto/ssh внутри процесса теста, без сети. Умеет вход по паролю и по ключу,
// выполнение «команды» через Handler, зависание, большой вывод и обрыв.
package sshxtest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// Reply — ответ Handler на команду.
type Reply struct {
	Stdout []byte
	Stderr []byte
	Exit   int
	// Hang — не отвечать, пока сервер не закрыт (или клиент не оборвёт сессию).
	Hang bool
	// Drop — оборвать соединение без статуса выхода.
	Drop bool
}

// Handler обрабатывает команду: cmd — командная строка из запроса exec, stdin —
// всё, что клиент передал на вход (см. DecodeStdin).
type Handler func(cmd string, stdin []byte) Reply

// Options — настройки сервера.
type Options struct {
	// Password — пароль, который принимает сервер; пусто — вход по паролю выключен.
	Password string
	// HostKey — ключ хоста; nil — создаётся новый ed25519.
	HostKey ssh.Signer
	Handler Handler
	// Configure — правка настроек сервера до запуска (например, ограничить набор шифров или обмена ключами).
	Configure func(*ssh.ServerConfig)
	// Interactive — обработчик «диалога» по каналу (например, scp): получает команду и канал; handled=true — сервер больше
	// ничего не делает, кроме кода выхода exit.
	Interactive func(cmd string, ch ssh.Channel) (handled bool, exit int)
}

// Server — поддельный SSH-сервер.
type Server struct {
	opts Options
	ln   net.Listener
	cfg  *ssh.ServerConfig
	done chan struct{}
	wg   sync.WaitGroup

	mu         sync.Mutex
	authorized map[string]bool
	conns      int
	current    int
	maxCurrent int
	methods    []string
}

// NewServer запускает сервер на 127.0.0.1 и останавливает его по окончании теста.
func NewServer(t testing.TB, opts Options) *Server {
	t.Helper()
	if opts.HostKey == nil {
		opts.HostKey = NewSigner(t)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{opts: opts, ln: ln, done: make(chan struct{}), authorized: map[string]bool{}}
	s.cfg = &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			s.record("password")
			if s.opts.Password != "" && string(pw) == s.opts.Password {
				return nil, nil
			}
			return nil, errors.New("неверный пароль")
		},
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			s.record("publickey")
			s.mu.Lock()
			ok := s.authorized[string(key.Marshal())]
			s.mu.Unlock()
			if ok {
				return nil, nil
			}
			return nil, errors.New("ключ не разрешён")
		},
	}
	if opts.Configure != nil {
		opts.Configure(s.cfg)
	}
	s.cfg.AddHostKey(opts.HostKey)
	s.wg.Add(1)
	go s.acceptLoop()
	t.Cleanup(s.Close)
	return s
}

// NewSigner создаёт ключ ed25519.
func NewSigner(t testing.TB) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

// Addr — адрес сервера (host:port).
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Dial подключает к серверу при любом адресе: подходит для Config.Dial клиента.
func (s *Server) Dial(ctx context.Context, network, _ string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, s.Addr())
}

// HostKey — ключ хоста сервера (чтобы поднять другой сервер с тем же ключом).
func (s *Server) HostKey() ssh.Signer { return s.opts.HostKey }

// HostKeyFingerprint — отпечаток ключа хоста («SHA256:…»).
func (s *Server) HostKeyFingerprint() string {
	return ssh.FingerprintSHA256(s.opts.HostKey.PublicKey())
}

// AuthorizeKey разрешает вход по ключу.
func (s *Server) AuthorizeKey(key ssh.PublicKey) {
	s.mu.Lock()
	s.authorized[string(key.Marshal())] = true
	s.mu.Unlock()
}

// Connections — сколько соединений принято.
func (s *Server) Connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns
}

// MaxConcurrent — наибольшее число одновременно выполнявшихся команд.
func (s *Server) MaxConcurrent() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxCurrent
}

// AuthMethods — способы входа, которые пробовали клиенты, по порядку.
func (s *Server) AuthMethods() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.methods...)
}

// Close останавливает сервер и обрывает соединения.
func (s *Server) Close() {
	select {
	case <-s.done:
		return
	default:
		close(s.done)
	}
	_ = s.ln.Close()
	s.wg.Wait()
}

func (s *Server) record(method string) {
	s.mu.Lock()
	s.methods = append(s.methods, method)
	s.mu.Unlock()
}

func (s *Server) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns++
		s.mu.Unlock()
		s.wg.Add(1)
		go s.serve(conn)
	}
}

func (s *Server) serve(conn net.Conn) {
	defer s.wg.Done()
	defer conn.Close()
	go func() {
		<-s.done
		_ = conn.Close()
	}()
	sc, chans, reqs, err := ssh.NewServerConn(conn, s.cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "только session")
			continue
		}
		ch, requests, err := nc.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go s.session(conn, ch, requests)
	}
}

func (s *Server) session(conn net.Conn, ch ssh.Channel, requests <-chan *ssh.Request) {
	defer s.wg.Done()
	defer ch.Close()
	for req := range requests {
		if req.Type != "exec" {
			_ = req.Reply(false, nil)
			continue
		}
		var payload struct{ Command string }
		if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
			_ = req.Reply(false, nil)
			return
		}
		_ = req.Reply(true, nil)
		s.exec(conn, ch, payload.Command)
		return
	}
}

func (s *Server) exec(conn net.Conn, ch ssh.Channel, cmd string) {
	s.mu.Lock()
	s.current++
	s.maxCurrent = max(s.maxCurrent, s.current)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.current--
		s.mu.Unlock()
	}()

	if s.opts.Interactive != nil {
		if handled, exit := s.opts.Interactive(cmd, ch); handled {
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(exit)}))
			return
		}
	}
	stdin, _ := io.ReadAll(ch)
	var reply Reply
	if s.opts.Handler != nil {
		reply = s.opts.Handler(cmd, stdin)
	}
	switch {
	case reply.Drop:
		_ = conn.Close()
		return
	case reply.Hang:
		<-s.done
		return
	}
	_, _ = ch.Write(reply.Stdout)
	_, _ = ch.Stderr().Write(reply.Stderr)
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(reply.Exit)}))
}

// DecodeStdin разбирает stdin, который собирает sshx.Bootstrap: параметры (JSON из
// первой строки в base64) и текст скрипта (вторая строка в base64).
func DecodeStdin(stdin []byte) (params map[string]string, script string, err error) {
	lines := strings.Split(string(stdin), "\n")
	if len(lines) < 2 {
		return nil, "", errors.New("ожидалось две строки")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[0]))
	if err != nil {
		return nil, "", err
	}
	// Значения-строки остаются строками; числа, булевы и списки (параметры составных команд) — их JSON-текстом.
	var generic map[string]json.RawMessage
	if err := json.Unmarshal(raw, &generic); err != nil {
		return nil, "", err
	}
	params = make(map[string]string, len(generic))
	for k, v := range generic {
		var str string
		if json.Unmarshal(v, &str) == nil {
			params[k] = str
		} else {
			params[k] = string(v)
		}
	}
	body, err := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[1]))
	if err != nil {
		return nil, "", err
	}
	return params, string(body), nil
}
