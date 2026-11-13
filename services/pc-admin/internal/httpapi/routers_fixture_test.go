package httpapi

import (
	"context"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/routers"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Выдуманные значения парка роутеров. Пароли и названия не должны попадать ни в журнал, ни в метрики, ни в аудит.
const (
	rtGoodPW  = "pw-example-router-good"
	rtOtherPW = "pw-example-router-other"
	rtName    = "Объект example"
	rtUser    = "user-example"
)

// Синтетические выводы RouterOS (собраны по описанию формата, не с живого роутера).
const (
	rtIdentityOut = "  name: router-example-1\r\n"
	rtResourceOut = "uptime: 3d4h5m6s\nversion: 7.14.3 (stable)\nboard-name: hEX\nplatform: MikroTik\n"
	rtBoardOut    = "routerboard: yes\nmodel: RB750Gr3\n"
)

// routerFixture — поддельный парк роутеров: один SSH-сервер (адрес в реестре значения не имеет — подключение всегда
// идёт на него), настоящие routeros.Client и routers.Service, управляемые часы сервиса.
type routerFixture struct {
	t   *testing.T
	svc *routers.Service

	mu      sync.Mutex
	srv     *sshxtest.Server
	outputs map[string]sshxtest.Reply
	cmds    []string
	now     atomic.Int64
}

func newRouterFixture(t *testing.T, st *store.Store, reg *metrics.Registry, log *slog.Logger, writeAll bool) *routerFixture {
	t.Helper()
	rf := &routerFixture{t: t, outputs: map[string]sshxtest.Reply{
		routeros.CmdIdentity:    {Stdout: []byte(rtIdentityOut)},
		routeros.CmdResource:    {Stdout: []byte(rtResourceOut)},
		routeros.CmdRouterboard: {Stdout: []byte(rtBoardOut)},
	}}
	rf.setCollectDefaults()
	rf.now.Store(time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC).UnixNano())
	rf.srv = rf.newServer(nil)
	checker := routeros.New(routeros.Config{DialTimeout: 2 * time.Second, CmdTimeout: time.Second, SessionTimeout: 5 * time.Second,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return rf.server().Dial(ctx, network, "")
		}})
	mode := domain.WriteOff
	if writeAll {
		mode = domain.WriteAll
	}
	guard, err := domain.NewGuard(mode)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := routers.New(routers.Options{Store: st, Checker: checker, Collector: checker, Tools: checker, Writer: checker, Guard: guard,
		ConfigKeep: 3, StoreHostnames: true, MinInterval: time.Minute, Concurrency: 3, Metrics: reg, Logger: log, Now: rf.clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	rf.svc = svc
	return rf
}

func (rf *routerFixture) newServer(hostKey ssh.Signer) *sshxtest.Server {
	return sshxtest.NewServer(rf.t, sshxtest.Options{Password: rtGoodPW, HostKey: hostKey,
		Handler: func(cmd string, _ []byte) sshxtest.Reply {
			rf.mu.Lock()
			defer rf.mu.Unlock()
			rf.cmds = append(rf.cmds, cmd)
			if r, ok := rf.outputs[cmd]; ok {
				return r
			}
			return sshxtest.Reply{Stderr: []byte("bad command name"), Exit: 1}
		}})
}

func (rf *routerFixture) server() *sshxtest.Server {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return rf.srv
}

// swapHostKey заменяет роутер на такой же с новым ключом хоста.
func (rf *routerFixture) swapHostKey() {
	n := rf.newServer(sshxtest.NewSigner(rf.t))
	rf.mu.Lock()
	rf.srv = n
	rf.mu.Unlock()
}

func (rf *routerFixture) setOutput(cmd string, r sshxtest.Reply) {
	rf.mu.Lock()
	rf.outputs[cmd] = r
	rf.mu.Unlock()
}

// commands — все команды, которые получили роутеры.
func (rf *routerFixture) commands() []string {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return append([]string(nil), rf.cmds...)
}

func (rf *routerFixture) clock() time.Time { return time.Unix(0, rf.now.Load()).UTC() }

func (rf *routerFixture) advance(d time.Duration) { rf.now.Add(int64(d)) }
