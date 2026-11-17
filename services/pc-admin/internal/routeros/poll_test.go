package routeros

import (
	"context"
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

func pollOutputs(withSections bool, exportReply *sshxtest.Reply) map[string]sshxtest.Reply {
	out := collectOutputs(dhcpV7, arpV7, bridgeV7, neighborV7)
	if withSections {
		for cmd, r := range sectionOutputs(false, sectionFixtures()) {
			if _, ok := out[cmd]; !ok {
				out[cmd] = r
			}
		}
	}
	if exportReply != nil {
		out["/export hide-sensitive"] = *exportReply
	}
	return out
}

func pollOnce(t *testing.T, out map[string]sshxtest.Reply, req PollRequest) (PollResult, error, *recorder, *sshxtest.Server) {
	t.Helper()
	rec := &recorder{}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec, out)})
	res, err := newClient(srv, nil).Poll(context.Background(), target(srv), req)
	return res, err, rec, srv
}

// Лёгкий профиль — те же команды, что у ручного сбора: три сведения и четыре источника, без экспорта и разделов.
func TestPollLightIsCollect(t *testing.T) {
	res, err, rec, srv := pollOnce(t, pollOutputs(false, nil), PollRequest{})
	if err != nil {
		t.Fatal(err)
	}
	want := append(append([]string(nil), Commands...), cmdDHCP, cmdARP, cmdBridge, cmdNeighbor)
	if got := rec.commands(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("команды: %q", got)
	}
	if srv.Connections() != 1 || len(res.Raw.Leases) != 4 || len(res.Sections) != 0 || res.Config != nil || !res.Authenticated {
		t.Fatalf("итог: соединений %d, %+v", srv.Connections(), res)
	}
}

// Тяжёлый профиль и конфигурация — в том же сеансе: одно соединение, одна парольная попытка.
func TestPollAllProfilesOneSession(t *testing.T) {
	ex := sshxtest.Reply{Stdout: []byte(sampleExport)}
	res, err, rec, srv := pollOnce(t, pollOutputs(true, &ex), PollRequest{Sections: true, Config: true})
	if err != nil {
		t.Fatal(err)
	}
	if srv.Connections() != 1 {
		t.Fatalf("соединений %d: все профили в одном сеансе", srv.Connections())
	}
	if m := srv.AuthMethods(); len(m) != 1 || m[0] != "password" {
		t.Fatalf("попытки входа: %v", m)
	}
	if len(res.Sections) == 0 || res.Config == nil || res.Config.ErrorCode != "" || res.Config.Text != sampleExport {
		t.Fatalf("итог: разделов %d, конфигурация %+v", len(res.Sections), res.Config)
	}
	exports := 0
	for _, c := range rec.commands() {
		if c == "/export hide-sensitive" {
			exports++
		}
		// Только чтение: ни одной команды записи, ни простого /export.
		for _, bad := range []string{" add ", " set ", " remove ", " enable ", " disable ", "/export compact"} {
			if strings.Contains(" "+c+" ", bad) {
				t.Fatalf("команда записи в опросе: %q", c)
			}
		}
		if c == "/export" {
			t.Fatal("простой /export без hide-sensitive не должен отправляться при успешном hide-sensitive")
		}
	}
	if exports != 1 {
		t.Fatalf("экспортов %d", exports)
	}
}

// Отказ экспорта — не ошибка опроса: вход и сбор состоялись, код отказа в Config.
func TestPollExportFailureKeepsCollect(t *testing.T) {
	ex := sshxtest.Reply{Stderr: []byte("not enough permissions"), Exit: 1}
	res, err, _, _ := pollOnce(t, pollOutputs(false, &ex), PollRequest{Config: true})
	if err != nil {
		t.Fatalf("сбор удался, ошибки быть не должно: %v", err)
	}
	if res.Config == nil || res.Config.ErrorCode == "" || res.Config.Text != "" || len(res.Raw.Leases) != 4 {
		t.Fatalf("итог: %+v", res)
	}
}

func TestPollAuthFailedStopsBeforeCommands(t *testing.T) {
	rec := &recorder{}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: "other-password-example", Handler: routerOS(rec, pollOutputs(false, nil))})
	_, err := newClient(srv, nil).Poll(context.Background(), target(srv), PollRequest{Sections: true, Config: true})
	wantCode(t, err, CodeAuthFailed)
	if len(rec.commands()) != 0 {
		t.Fatalf("после отказа входа команды не отправляются: %q", rec.commands())
	}
}
