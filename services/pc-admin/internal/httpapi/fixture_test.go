package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/onec"
	"bitrix-auto/services/pc-admin/internal/onec/onectest"
	"bitrix-auto/services/pc-admin/internal/onecbases"
	"bitrix-auto/services/pc-admin/internal/onecupdate"
	"bitrix-auto/services/pc-admin/internal/poller"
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
	writeMode      domain.WriteMode // пусто — off
	noPassword     bool             // у сервиса нет пароля SSH
	noKey          bool             // служебный ключ не настроен
	concurrency    int              // по умолчанию 4
	cmdTimeout     time.Duration    // по умолчанию 3 с
	serverPasswd   string           // пароль, который принимает поддельный сервер; пусто — sshPassword
	autoInstall    bool             // PC_ADMIN_AUTO_INSTALL_KEY=true
	noSecretKey    bool             // ключ шифрования паролей машин не задан
	polling        *PollingConfig   // настройки автоопроса в /v1/info и /v1/poll (nil — выключен настройкой)
	withOneC       bool             // контроль версий 1С настроен (поддельная обменка в fixture.share)
	allowServerOS  bool             // PC_ADMIN_1C_ALLOW_SERVER_OS=true
	withBases      bool             // прописывание баз 1С подключено (нужен withOneC)
	withUpdate     bool             // обновление платформы 1С подключено (нужен withOneC); цикл задач не запускается
	noRouters      bool             // проверка роутеров не подключена (реестр работает, проверки отвечают 501)
	routerWriteAll bool             // режим записи на роутеры all (по умолчанию off)
	routerWriter   RouterWriter     // свой исполнитель записи вместо настоящего сервиса (nil — настоящий)
	routerMaint    RouterMaintainer // обслуживание роутеров (nil — не подключено, 501)
	maxBody        int64            // предел тела запроса, байт; 0 — 4 КиБ
	routerPoller   RouterPoller     // планировщик опроса роутеров (nil — не подключён)
	exportMaxRows  int              // предел строк выгрузки CSV; 0 — по умолчанию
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
	// Базы 1С (шаг 10.17a): basesOut — вывод onec_bases_collect (пусто — basesDefault), basesFail — скрипт завершается
	// ошибкой, basesGate — не nil: ждёт закрытия, basesRuns — сколько раз скрипт запускали.
	basesOut  string
	basesFail bool
	basesGate chan struct{}
	basesRuns atomic.Int64
	// Порты и брандмауэр (шаг 10.14): ports — «слушающие точки» машин (nil — portsDefault), закрытие порта убирает
	// точку; portsOut — готовый вывод скрипта вместо ports; fwOut — вывод firewall_rules (пусто — fwDefault);
	// fwFail — скрипт firewall_rules завершается ошибкой; closeReply/startReply — ответ скриптов записи;
	// closeKeep — после «stopped» порт остаётся (проверка still_open); writeDrop — обрыв при записи.
	portsMu    sync.Mutex
	ports      []fxPort
	portsSet   bool
	portsOut   string
	portsGate  chan struct{}
	portsRuns  atomic.Int64
	fwOut      string
	fwFail     bool
	fwRuns     atomic.Int64
	closeReply string
	closeKeep  bool
	closeRuns  atomic.Int64
	closeArgs  map[string]string
	startReply string
	startRuns  atomic.Int64
	startArgs  map[string]string
	writeDrop  bool
	// Обновление 1С (шаг 10.16b): onecFacts — ответ onec_preflight (пусто — onecFactsDefault), onecRuns — сколько раз запускали.
	onecFacts string
	onecRuns  atomic.Int64
	// onecKind — kind из параметров последнего onec_preflight; osName — название ОС в ответе system_status (пусто — Windows 11 Pro).
	onecKind string
	osName   string
	// Прописывание баз 1С (шаг 10.17b): состояние «ПК» и ответы скриптов apply/remove/verify.
	bpc basesPC
	// sched — планировщик автоопроса теста (nil — не запущен): отсюда берётся last_tick_at.
	sched atomic.Pointer[poller.Scheduler]
}

// onecFactsDefault — исправная машина для onec_preflight: 64-разрядная ОС, 100 ГБ свободно, всё остальное в порядке.
const onecFactsDefault = `{"os_build":19045,"os64":true,"smb_mapping":true,"free_bytes":107374182400,"client_running":false,` +
	`"server_running":false,"msi_busy":false}`

// noiseLine — строка постороннего вывода перед JSON и перевод строки (скрипты на машинах шумят до ответа).
const (
	noiseLine = "noise before\n"
	nl        = byte(10)
)

// fxPort — слушающая точка поддельной машины.
type fxPort struct {
	Proto    string   `json:"proto"`
	Address  string   `json:"address"`
	Port     int      `json:"port"`
	PID      int      `json:"pid"`
	Process  string   `json:"process"`
	Services []string `json:"services"`
}

func portsDefault() []fxPort {
	return []fxPort{
		{"tcp", "0.0.0.0", 3389, 900, "svchost", []string{"TermService"}},
		{"tcp", "0.0.0.0", 445, 4, "System", []string{}},
		{"tcp", "0.0.0.0", 22, 700, "sshd", []string{"sshd"}},
		{"tcp", "127.0.0.1", 8080, 1200, "myapp", []string{}},
		{"tcp", "0.0.0.0", 135, 800, "svchost", []string{"RpcSs", "RpcEptMapper"}},
		{"udp", "0.0.0.0", 123, 810, "svchost", []string{"W32Time"}},
		{"tcp", "0.0.0.0", 9100, 1300, "spoolsv", []string{"Spooler"}},
	}
}

// fwDefault — вывод скрипта брандмауэра по умолчанию: выдуманные правила.
const fwDefault = `{"profiles":[{"profile":"Domain","enabled":true,"default_inbound":"Block","default_outbound":"Allow"},` +
	`{"profile":"Private","enabled":true,"default_inbound":"Block","default_outbound":"Allow"},` +
	`{"profile":"Public","enabled":false,"default_inbound":"Block","default_outbound":"Allow"}],` +
	`"rules":[{"name":"{A1}","display_name":"Удалённый рабочий стол","direction":"Inbound","action":"Allow","enabled":true,"profile":"Domain, Private","protocol":"TCP","local_ports":"3389","remote_ports":"Any","program":"C:\\Users\\someone\\app.exe","group":"Remote Desktop"},` +
	`{"name":"{B2}","display_name":"Block telnet","direction":"Outbound","action":"Block","enabled":false,"profile":"Any","protocol":"TCP","local_ports":"Any","remote_ports":"23","program":"Any","group":""}]}`

func (s *sshFixture) setPorts(p []fxPort) {
	s.portsMu.Lock()
	s.ports, s.portsSet, s.portsOut = p, true, ""
	s.portsMu.Unlock()
}

func (s *sshFixture) setPortsOut(out string) {
	s.portsMu.Lock()
	s.portsOut = out
	s.portsMu.Unlock()
}

func (s *sshFixture) setPortsGate(g chan struct{}) {
	s.portsMu.Lock()
	s.portsGate = g
	s.portsMu.Unlock()
}

// portsJSON — текущий вывод скрипта ports_listening.
func (s *sshFixture) portsJSON() []byte {
	s.portsMu.Lock()
	defer s.portsMu.Unlock()
	if s.portsOut != "" {
		return []byte(s.portsOut)
	}
	p := s.ports
	if !s.portsSet {
		p = portsDefault()
	}
	b, _ := json.Marshal(struct {
		Items []fxPort `json:"items"`
	}{append([]fxPort{}, p...)})
	return b
}

// dropPort убирает слушающую точку (порт закрыт остановкой).
func (s *sshFixture) dropPort(proto string, port int) {
	s.portsMu.Lock()
	defer s.portsMu.Unlock()
	if !s.portsSet {
		s.ports, s.portsSet = portsDefault(), true
	}
	kept := s.ports[:0:0]
	for _, e := range s.ports {
		if !(e.Proto == proto && e.Port == port) {
			kept = append(kept, e)
		}
	}
	s.ports = kept
}

func (s *sshFixture) setWrite(closeReply, startReply string, keep, drop bool) {
	s.mu.Lock()
	s.closeReply, s.startReply, s.closeKeep, s.writeDrop = closeReply, startReply, keep, drop
	s.mu.Unlock()
}

// softwareDefault — вывод скрипта инвентаризации по умолчанию: выдуманные программы.
const softwareDefault = `{"items":[{"name":"Example Office","version":"16.0.1","publisher":"Example Corp","install_date":"2026-03-04","arch":64},` +
	`{"name":"Пример Архиватор","version":"2.5","publisher":"ООО Пример","arch":32},` +
	`{"name":"100% Free_Tool","version":"1","publisher":"","arch":64}]}`

// basesDefault — вывод onec_bases_collect по умолчанию: выдуманные базы (две клиент-серверные, файловая).
const basesDefault = `{"bases":[` +
	`{"source":"common","name":"Бухгалтерия","srvr":"srv-1c:1541","ref":"buh_main","file":"","ws":"","folder":"/Бух","guid":"4b9e2c7a-1111-2222-3333-444455556666","order_in_list":2,"app":"","version":""},` +
	`{"source":"user","name":"Бух","srvr":"SRV-1C:1541","ref":"BUH_MAIN","file":"","ws":"","folder":"","guid":"","order_in_list":2,"app":"","version":""},` +
	`{"source":"user","name":"ЗУП","srvr":"srv-1c:1541","ref":"zup","file":"","ws":"","folder":"","guid":"","order_in_list":5,"app":"","version":""},` +
	`{"source":"user","name":"Локальная","srvr":"","ref":"","file":"D:\\Bases\\Demo","ws":"","folder":"","guid":"","order_in_list":0,"app":"","version":""}` +
	`],"user_profiles_with_list":2,"common_lists_found":1,"unsupported_common_paths":0,"dropped_sensitive_keys":2}`

func (s *sshFixture) setBases(out string, fail bool, gate chan struct{}) {
	s.mu.Lock()
	s.basesOut, s.basesFail, s.basesGate = out, fail, gate
	s.mu.Unlock()
}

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
	case strings.Contains(script, "# catalog:onec_bases_collect"):
		s.basesRuns.Add(1)
		s.mu.Lock()
		bout, bfail, bgate := s.basesOut, s.basesFail, s.basesGate
		s.mu.Unlock()
		if bgate != nil {
			<-bgate
		}
		if bfail {
			return sshxtest.Reply{Exit: 5, Stderr: []byte("Access is denied" + string(nl))}
		}
		if bout == "" {
			bout = basesDefault
		}
		return sshxtest.Reply{Stdout: []byte(noiseLine + bout + string(nl))}
	case strings.Contains(script, "# catalog:ports_listening"):
		s.portsRuns.Add(1)
		s.portsMu.Lock()
		pg := s.portsGate
		s.portsMu.Unlock()
		if pg != nil {
			<-pg
		}
		return sshxtest.Reply{Stdout: append([]byte(noiseLine), append(s.portsJSON(), nl)...)}
	case strings.Contains(script, "# catalog:firewall_rules"):
		s.fwRuns.Add(1)
		s.mu.Lock()
		out, fail := s.fwOut, s.fwFail
		s.mu.Unlock()
		if fail {
			return sshxtest.Reply{Exit: 5, Stderr: []byte("Access is denied" + string(nl))}
		}
		if out == "" {
			out = fwDefault
		}
		return sshxtest.Reply{Stdout: []byte(noiseLine + out + string(nl))}
	case strings.Contains(script, "# catalog:port_close"):
		s.closeRuns.Add(1)
		s.mu.Lock()
		reply, keep, drop := s.closeReply, s.closeKeep, s.writeDrop
		s.closeArgs = params
		s.mu.Unlock()
		if drop {
			return sshxtest.Reply{Drop: true}
		}
		if reply == "" {
			reply = `{"status":"stopped"}`
		}
		if !keep && strings.Contains(reply, `"stopped"`) {
			port, _ := strconv.Atoi(params["port"])
			s.dropPort(params["protocol"], port)
		}
		return sshxtest.Reply{Stdout: []byte(noiseLine + reply + string(nl))}
	case strings.Contains(script, "# catalog:service_start"):
		s.startRuns.Add(1)
		s.mu.Lock()
		reply, drop := s.startReply, s.writeDrop
		s.startArgs = params
		s.mu.Unlock()
		if drop {
			return sshxtest.Reply{Drop: true}
		}
		if reply == "" {
			reply = `{"status":"started"}`
		}
		return sshxtest.Reply{Stdout: []byte(noiseLine + reply + string(nl))}
	case strings.Contains(script, "# catalog:onec_bases_apply"), strings.Contains(script, "# catalog:onec_bases_remove"),
		strings.Contains(script, "# catalog:onec_bases_verify"):
		return s.bpc.handle(script, params)
	case strings.Contains(script, "# catalog:onec_preflight"):
		s.onecRuns.Add(1)
		s.mu.Lock()
		facts := s.onecFacts
		s.onecKind = params["kind"]
		s.mu.Unlock()
		if facts == "" {
			facts = onecFactsDefault
		}
		return sshxtest.Reply{Stdout: []byte(noiseLine + facts + string(nl))}
	case strings.Contains(script, "# catalog:system_status"):
		if gate != nil {
			<-gate
		}
		s.mu.Lock()
		out := statusJSON
		if s.osName != "" {
			out = strings.Replace(out, "Microsoft Windows 11 Pro", s.osName, 1)
		}
		s.mu.Unlock()
		return sshxtest.Reply{Stdout: []byte("noise before\n" + out + "\n")}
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
	if o.polling != nil {
		info.Polling = *o.polling
	}
	sf.remote, err = remote.New(remote.Options{Store: st, Transport: client, Guard: guard, PublicKey: sf.pubLine,
		AutoInstall: o.autoInstall, Metrics: reg, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sf.remote.Close)

	var oc OneC
	share := &onectest.Share{}
	if o.withOneC {
		svc, oerr := onec.New(onec.Options{Config: config.OneC{User: domain.Secret(onecUser), Password: domain.Secret(onecPass), Domain: ".",
			ShareHost: "files.example.test", ShareName: "share", SharePath: "Версии 1с", CheckInterval: time.Hour, Timeout: time.Second},
			Dial: share.Dial, Store: st, Metrics: reg, Logger: log})
		if oerr != nil {
			t.Fatal(oerr)
		}
		oc = svc
	}
	var upd OneCUpdater
	if o.withOneC && o.withUpdate {
		us, uerr := onecupdate.New(onecupdate.Options{Store: st, Remote: sf.remote, Share: oc.(*onec.Service), Guard: guard,
			Update: config.OneCUpdate{Concurrency: 2, StageTimeout: time.Minute, InstallTimeout: time.Minute,
				StagingDir: `C:\ProgramData\bitrix-auto\onec`, ManifestMaxFiles: 50, ManifestMaxBytes: 1 << 20, StaleDays: 7,
				AllowServerOS: o.allowServerOS},
			Metrics: reg, Logger: log})
		if uerr != nil {
			t.Fatal(uerr)
		}
		upd = us
	}
	var bs Bases
	var bsvc *onecbases.Service
	if o.withBases {
		var berr error
		bsvc, berr = onecbases.New(onecbases.Options{Store: st, Remote: sf.remote, Guard: guard, AllowServerOS: o.allowServerOS,
			Concurrency: 2, Logger: log})
		if berr != nil {
			t.Fatal(berr)
		}
		t.Cleanup(bsvc.Close)
		bs = bsvc
	}
	var rsvc Routers
	var rt *routerFixture
	if !o.noRouters {
		rt = newRouterFixture(t, st, reg, log, o.routerWriteAll)
		rsvc = rt.svc
	}
	var rwr RouterWriter
	if rt != nil {
		rwr = rt.svc
	}
	if o.routerWriter != nil {
		rwr = o.routerWriter
	}
	maxBody := o.maxBody
	if maxBody == 0 {
		maxBody = 4 << 10
	}
	h, err := NewHandler(Options{
		Routers: rsvc, RouterWrite: rwr, RouterMaint: o.routerMaint, RouterDefaultUser: "admin", RouterPoller: o.routerPoller, RouterExportMaxRows: o.exportMaxRows,
		Store: st, Remote: sf.remote, OneC: oc, OneCUpdate: upd, Bases: bs, Info: info, Auth: auth, MaxBodyBytes: maxBody, IdempotencyTTL: 24 * time.Hour,
		Metrics: reg, Logger: log,
		LastTick: func() (time.Time, bool) {
			if sch := sf.sched.Load(); sch != nil {
				return sch.LastTick()
			}
			return time.Time{}, false
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &fixture{srv: srv, logs: logs, st: st, ssh: sf, dbPath: dbPath, share: share, reg: reg, bases: bsvc, rt: rt}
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
