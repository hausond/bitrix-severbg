package routeros

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

func leaseOutputs(extra map[string]sshxtest.Reply) map[string]sshxtest.Reply {
	o := okOutputs()
	o[leaseByMACCmd(leaseMAC)] = sshxtest.Reply{Stdout: []byte(lease1Dyn)}
	o["/export hide-sensitive"] = sshxtest.Reply{Stdout: []byte("# jan/01/1970 by RouterOS 7.14.3\n/ip address\nadd address=192.0.2.1/24\n")}
	for k, v := range extra {
		o[k] = v
	}
	return o
}

func TestDHCPLeaseOverSSH(t *testing.T) {
	rec := &recorder{}
	read := leaseByMACCmd(leaseMAC)
	writeCmd := leaseVerbCmd("make-static", leaseAddr, leaseMAC)
	// Аренда читается дважды (до и после записи): сначала динамическая, после записи — статическая.
	outs := leaseOutputs(map[string]sshxtest.Reply{
		writeCmd: {},
		read:     {Stdout: []byte(lease1Dyn)},
	})
	inner := routerOS(rec, outs)
	h := func(cmd string, stdin []byte) sshxtest.Reply {
		resp := inner(cmd, stdin)
		if cmd == read {
			outs[read] = sshxtest.Reply{Stdout: []byte(lease1Static)}
		}
		return resp
	}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: h})
	var got string
	hooks := WriteHooks{Snapshot: func(_ context.Context, text string, info Info) error {
		got = text
		if info.Version == "" {
			t.Error("в снимок не переданы сведения о роутере")
		}
		return nil
	}}
	res, err := newClient(srv, nil).DHCPLease(context.Background(), target(srv),
		domain.DHCPLeaseRequest{Action: domain.LeaseMakeStatic, Address: leaseAddr, MAC: leaseMAC}, hooks)
	if err != nil || res.Status != domain.WriteApplied {
		t.Fatalf("итог %+v, ошибка %v", res, err)
	}
	if !strings.Contains(got, "/ip address") {
		t.Fatalf("снимок: %q", got)
	}
	want := []string{CmdIdentity, CmdResource, CmdRouterboard, read, "/export hide-sensitive", writeCmd, read}
	if strings.Join(rec.commands(), "\n") != strings.Join(want, "\n") {
		t.Fatalf("команды:\n%s", strings.Join(rec.commands(), "\n"))
	}
}

func TestOwnedNATOverSSH(t *testing.T) {
	rec := &recorder{}
	own := `0 chain=dstnat action=dst-nat protocol=tcp dst-port=8080 to-addresses=192.168.1.10 to-ports=80 in-interface=ether1 disabled=no comment=pcadmin:1a2b3c4d` + "\n"
	foreign := `1 chain=dstnat action=dst-nat protocol=tcp dst-port=8081 to-addresses=192.168.1.11 comment=чужое правило` + "\n"
	outs := okOutputs()
	outs[NatOwnedListCmd] = sshxtest.Reply{Stdout: []byte(own + foreign)}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec, outs)})
	res, err := newClient(srv, nil).OwnedNAT(context.Background(), target(srv))
	if err != nil {
		t.Fatalf("ошибка: %v", err)
	}
	if len(res.Rules) != 1 {
		t.Fatalf("правила: %+v", res.Rules)
	}
	r := res.Rules[0]
	if r.Label != "pcadmin:1a2b3c4d" || r.Chain != "dstnat" || r.Action != "dst-nat" || r.Protocol != "tcp" ||
		r.DstPort != "8080" || r.ToAddresses != "192.168.1.10" || r.ToPorts != "80" || r.InInterface != "ether1" || r.Disabled {
		t.Fatalf("разбор правила: %+v", r)
	}
	// Чужой комментарий не вернулся: читаются только свои правила.
	for _, cmd := range rec.commands() {
		if strings.Contains(cmd, `comment~`) && !strings.Contains(cmd, `^pcadmin:`) {
			t.Fatalf("чтение без фильтра по метке: %s", cmd)
		}
	}
}

func TestSnapshotHookFailureStopsBeforeWrite(t *testing.T) {
	rec := &recorder{}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec, leaseOutputs(nil))})
	hooks := WriteHooks{Snapshot: func(context.Context, string, Info) error { return errors.New("база недоступна") }}
	_, err := newClient(srv, nil).DHCPLease(context.Background(), target(srv), domain.DHCPLeaseRequest{Action: domain.LeaseMakeStatic, Address: leaseAddr, MAC: leaseMAC}, hooks)
	var se *SnapshotError
	if !errors.As(err, &se) {
		t.Fatalf("ошибка = %v", err)
	}
	for _, c := range rec.commands() {
		if strings.Contains(c, "make-static") {
			t.Fatalf("запись после неудачного снимка: %v", rec.commands())
		}
	}
	// Без сохранителя снимков запись тоже не выполняется.
	rec2 := &recorder{}
	srv2 := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec2, leaseOutputs(nil))})
	_, err = newClient(srv2, nil).DHCPLease(context.Background(), target(srv2), domain.DHCPLeaseRequest{Action: domain.LeaseMakeStatic, Address: leaseAddr, MAC: leaseMAC}, WriteHooks{})
	if !errors.As(err, &se) {
		t.Fatalf("без сохранителя: %v", err)
	}
}

func TestWriteClassification(t *testing.T) {
	cmd := leaseVerbCmd("make-static", leaseAddr, leaseMAC)
	snap := WriteHooks{Snapshot: func(context.Context, string, Info) error { return nil }}
	req := domain.DHCPLeaseRequest{Action: domain.LeaseMakeStatic, Address: leaseAddr, MAC: leaseMAC}
	cases := []struct {
		name    string
		reply   sshxtest.Reply
		wantErr string // failed | unknown
	}{
		{"код выхода", sshxtest.Reply{Exit: 1}, "failed"},
		{"текст ошибки при нулевом коде", sshxtest.Reply{Stdout: []byte("failure: already have such entry\n")}, "failed"},
		{"посторонний вывод", sshxtest.Reply{Stdout: []byte("ok\n")}, "failed"},
		{"обрыв", sshxtest.Reply{Drop: true}, "unknown"},
		{"молчание", sshxtest.Reply{Hang: true}, "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec, leaseOutputs(map[string]sshxtest.Reply{cmd: tc.reply}))})
			c := newClient(srv, func(c *Config) { c.CmdTimeout = 400 * time.Millisecond })
			_, err := c.DHCPLease(context.Background(), target(srv), req, snap)
			var u *UnknownOutcomeError
			var re *Error
			switch tc.wantErr {
			case "unknown":
				if !errors.As(err, &u) {
					t.Fatalf("ошибка = %v; ожидался неизвестный исход", err)
				}
			default:
				if errors.As(err, &u) || !errors.As(err, &re) || re.Code != CodeCommandFailed {
					t.Fatalf("ошибка = %v; ожидался отказ команды", err)
				}
			}
			// После записи проверка результата не выполняется.
			cmds := rec.commands()
			if cmds[len(cmds)-1] != cmd {
				t.Fatalf("после записи были команды: %v", cmds)
			}
		})
	}
}

func TestKeyLoginUsesNoPassword(t *testing.T) {
	signer := sshxtest.NewSigner(t)
	rec := &recorder{}
	srv := sshxtest.NewServer(t, sshxtest.Options{Handler: routerOS(rec, okOutputs())})
	srv.AuthorizeKey(signer.PublicKey())
	tg := target(srv)
	tg.Username, tg.Password, tg.Signer = domain.AccessUser, "", signer
	res, err := newClient(srv, nil).Check(context.Background(), tg)
	if err != nil || !res.Authenticated {
		t.Fatalf("вход по ключу: %+v %v", res, err)
	}
	if m := srv.AuthMethods(); len(m) != 1 || m[0] != "publickey" {
		t.Fatalf("методы входа: %v", m)
	}
	// Ключ не из списка — вход отклонён как неверные учётные данные.
	other := sshxtest.NewSigner(t)
	tg.Signer = other
	_, err = newClient(srv, nil).Check(context.Background(), tg)
	wantCode(t, err, CodeAuthFailed)
}
