package httpapi

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/secretbox"
	"bitrix-auto/services/pc-admin/internal/sshx"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Выдуманные значения: пароль SSH и инвентарные данные «машины». Тесты проверяют,
// что пароль и инвентарные данные не попадают в журнал, аудит и метрики.
const (
	sshPassword = "example-ssh-password-42"
	testSerial  = "SN-EXAMPLE-0001"
	testMAC     = "AA:BB:CC:DD:EE:01"
)

const statusJSON = `{"hostname":"TESTPC","os":{"name":"Microsoft Windows 11 Pro","version":"10.0.26200","build":"26200"},` +
	`"hardware":{"manufacturer":"Example","model":"Model X","bios_serial":"` + testSerial + `"},` +
	`"cpu":{"model":"Example CPU","cores":4,"threads":8,"load_percent":12},"memory":{"total_mb":16384,"free_mb":8192},` +
	`"disks":[{"letter":"C:","label":"System","size_bytes":512110190592,"free_bytes":256055095296}],` +
	`"boot_time":"2026-11-01T08:00:00Z","uptime_seconds":345600,"network":[{"ipv4":["11.100.0.10"],"mac":"` + testMAC + `"}]}`

type fixtureOpts struct {
	writeMode    domain.WriteMode // пусто — off
	noPassword   bool             // у сервиса нет пароля SSH
	noKey        bool             // служебный ключ не настроен
	concurrency  int              // по умолчанию 4
	cmdTimeout   time.Duration    // по умолчанию 3 с
	serverPasswd string           // пароль, который принимает поддельный сервер; пусто — sshPassword
	autoInstall  bool             // PC_ADMIN_AUTO_INSTALL_KEY=true
	noSecretKey  bool             // ключ шифрования паролей машин не задан
}

// sshFixture — поддельный парк машин: SSH-сервер, служебный ключ и сервис действий.
type sshFixture struct {
	mu      sync.Mutex
	cur     *sshxtest.Server
	signer  ssh.Signer
	gate    chan struct{} // не nil — system_status ждёт закрытия
	install string        // поведение install_service_key: "" — норма, "noauth" — ключ не разрешается, "drop" — обрыв
	remote  *remote.Service
	pubLine string
	// Опрос ПО: sw — ответ скрипта (nil — softwareDefault), swGate — не nil: ждёт закрытия,
	// swRuns — сколько раз скрипт запускали.
	sw     []byte
	swGate chan struct{}
	swRuns atomic.Int64
}

// softwareDefault — вывод скрипта инвентаризации по умолчанию: выдуманные программы.
const softwareDefault = `{"items":[{"name":"Example Office","version":"16.0.1","publisher":"Example Corp","install_date":"2026-03-04","arch":64},` +
	`{"name":"Пример Архиватор","version":"2.5","publisher":"ООО Пример","arch":32},` +
	`{"name":"100% Free_Tool","version":"1","publisher":"","arch":64}]}`

func (s *sshFixture) setSoftware(out string, gate chan struct{}) {
	s.mu.Lock()
	s.sw, s.swGate = nil, gate
	if out != "" {
		s.sw = []byte(out)
	}
	s.mu.Unlock()
}

func (s *sshFixture) server() *sshxtest.Server {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

// use переключает «все машины» на другой SSH-сервер (смена ключа хоста, другой пароль).
func (s *sshFixture) use(srv *sshxtest.Server) {
	s.mu.Lock()
	s.cur = srv
	s.mu.Unlock()
}

func (s *sshFixture) setGate(g chan struct{}) {
	s.mu.Lock()
	s.gate = g
	s.mu.Unlock()
}

func (s *sshFixture) setInstall(mode string) {
	s.mu.Lock()
	s.install = mode
	s.mu.Unlock()
}

// newServer поднимает поддельный сервер машин с обработчиком каталога.
func (s *sshFixture) newServer(t *testing.T, password string, hostKey ssh.Signer) *sshxtest.Server {
	var self atomic.Pointer[sshxtest.Server]
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: password, HostKey: hostKey,
		Handler: func(_ string, stdin []byte) sshxtest.Reply {
			params, script, err := sshxtest.DecodeStdin(stdin)
			if err != nil {
				return sshxtest.Reply{Exit: 2}
			}
			return s.handle(self.Load(), script, params)
		}})
	self.Store(srv)
	return srv
}

func (s *sshFixture) handle(srv *sshxtest.Server, script string, params map[string]string) sshxtest.Reply {
	s.mu.Lock()
	gate, install, sw, swGate := s.gate, s.install, s.sw, s.swGate
	s.mu.Unlock()
	switch {
	case strings.Contains(script, "# catalog:software_inventory"):
		s.swRuns.Add(1)
		if swGate != nil {
			<-swGate
		}
		if sw == nil {
			sw = []byte(softwareDefault)
		}
		return sshxtest.Reply{Stdout: append([]byte("noise before\n"), append(sw, '\n')...)}
	case strings.Contains(script, "# catalog:system_status"):
		if gate != nil {
			<-gate
		}
		return sshxtest.Reply{Stdout: []byte("noise before\n" + statusJSON + "\n")}
	case strings.Contains(script, "# catalog:install_service_key"):
		if install == "drop" {
			return sshxtest.Reply{Drop: true}
		}
		if install != "noauth" {
			if pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(params["public_key"])); err == nil {
				srv.AuthorizeKey(pub)
			}
		}
		return sshxtest.Reply{Stdout: []byte(`{"path_kind":"administrators","added":true}` + "\n")}
	}
	return sshxtest.Reply{Exit: 3}
}

func newFixtureOpts(t *testing.T, o fixtureOpts) *fixture {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "pc-admin.db")
	var storeOpts []store.Option
	if !o.noSecretKey {
		box, berr := secretbox.New(make([]byte, secretbox.KeySize))
		if berr != nil {
			t.Fatal(berr)
		}
		storeOpts = append(storeOpts, store.WithSecretBox(box))
	}
	st, err := store.Open(context.Background(), dbPath, nil, storeOpts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	auth, err := bearer.New(map[string]string{"panel": testBearer})
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	reg := metrics.New()
	log := slog.New(slog.NewJSONHandler(logs, nil))

	sf := &sshFixture{signer: sshxtest.NewSigner(t)}
	passwd := o.serverPasswd
	if passwd == "" {
		passwd = sshPassword
	}
	sf.cur = sf.newServer(t, passwd, nil)

	scfg := sshx.Config{
		User: "admin", Port: 22, DialTimeout: 2 * time.Second, CmdTimeout: orDuration(o.cmdTimeout, 3*time.Second),
		Concurrency: orInt(o.concurrency, 4),
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return sf.server().Dial(ctx, network, "")
		},
	}
	if !o.noPassword {
		scfg.Password = sshPassword
	}
	info := Info{WriteMode: "off", DeployRole: "dev", SSHUser: "admin"}
	if !o.noKey {
		scfg.Signer = sf.signer
		sf.pubLine = sshx.PublicKeyLine(sf.signer.PublicKey())
		info.PublicKey, info.KeyFingerprint = sf.pubLine, ssh.FingerprintSHA256(sf.signer.PublicKey())
	}
	client, err := sshx.New(scfg)
	if err != nil {
		t.Fatal(err)
	}
	mode := o.writeMode
	if mode == "" {
		mode = domain.WriteOff
	}
	guard, err := domain.NewGuard(mode)
	if err != nil {
		t.Fatal(err)
	}
	info.WriteMode = string(mode)
	info.AutoInstallKey = o.autoInstall
	sf.remote, err = remote.New(remote.Options{Store: st, Transport: client, Guard: guard, PublicKey: sf.pubLine,
		AutoInstall: o.autoInstall, Metrics: reg, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sf.remote.Close)

	h, err := NewHandler(Options{
		Store: st, Remote: sf.remote, Info: info, Auth: auth, MaxBodyBytes: 4 << 10, IdempotencyTTL: 24 * time.Hour,
		Metrics: reg, Logger: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &fixture{srv: srv, logs: logs, st: st, ssh: sf, dbPath: dbPath}
}

func orDuration(v, def time.Duration) time.Duration {
	if v == 0 {
		return def
	}
	return v
}

func orInt(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

// syncBuffer — буфер журнала, безопасный для записи и чтения из нескольких горутин.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// String возвращает всё, что записано в журнал.
func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// sync дожидается фоновых задач сервиса (автоустановка ключей, общий опрос).
func (f *fixture) sync(t *testing.T) {
	t.Helper()
	f.ssh.remote.Wait()
}
