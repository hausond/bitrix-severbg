package remote_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/catalog"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/sshx"
)

const secret = "example-smb-secret-77"

// fakeStore — только то, что нужно входу на машину; остальные методы интерфейса не вызываются (nil-встраивание).
type fakeStore struct{ remote.Store }

func (fakeStore) RevealPassword(domain.Secret) (string, error) { return "machine-pass", nil }
func (fakeStore) PinHostKey(context.Context, string, string) (bool, error) {
	return true, nil
}

// fakeTransport — SSH-клиент без сети: запоминает вызовы и параметры, отвечает заданным.
type fakeTransport struct {
	mu      sync.Mutex
	calls   int
	script  string
	params  any
	res     sshx.Result
	err     error
	canAuth bool
}

func (f *fakeTransport) Run(_ context.Context, _ sshx.Target, script string, params any) (sshx.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.script, f.params = script, params
	return f.res, f.err
}

func (f *fakeTransport) CanAuth(sshx.Auth, string) bool { return f.canAuth }

func newService(t *testing.T, tr *fakeTransport, mode domain.WriteMode) *remote.Service {
	t.Helper()
	guard, err := domain.NewGuard(mode)
	if err != nil {
		t.Fatal(err)
	}
	s, err := remote.New(remote.Options{Store: fakeStore{}, Transport: tr, Guard: guard, Metrics: metrics.New(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return time.Date(2026, 11, 9, 8, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func machine(readOnly bool) domain.Machine {
	return domain.Machine{ID: "0190a000-0000-7000-8000-000000000001", Name: "pc-1", IP: "11.100.22.1", ReadOnly: readOnly,
		SSHHostKeySHA256: "SHA256:known"}
}

func stageParams(t *testing.T) map[string]any {
	t.Helper()
	p, err := catalog.StageParams(catalog.ShareAccess{Host: "files.example.test", Share: "share", Path: "v/8.3.27.2342", User: "u", Domain: ".",
		Password: secret}, "8.3.27.2342", `C:\ProgramData\bitrix-auto\onec`,
		[]domain.ManifestFile{{RelPath: "a.msi", Size: 1, SHA256: strings.Repeat("a", 64)}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestOnecWrite_GuardBlocksBeforeAnyConnection(t *testing.T) {
	var ge *domain.GuardError
	for _, c := range []struct {
		name string
		mode domain.WriteMode
		ro   bool
	}{{"режим off", domain.WriteOff, false}, {"машина read_only", domain.WriteAll, true}} {
		tr := &fakeTransport{canAuth: true}
		s := newService(t, tr, c.mode)
		ctx := context.Background()
		if _, err := s.OnecStage(ctx, machine(c.ro), stageParams(t), time.Minute); !errors.As(err, &ge) {
			t.Errorf("%s, stage: %v", c.name, err)
		}
		if _, err := s.OnecInstallStart(ctx, machine(c.ro), map[string]any{}); !errors.As(err, &ge) {
			t.Errorf("%s, install_start: %v", c.name, err)
		}
		if _, err := s.OnecCleanup(ctx, machine(c.ro), map[string]any{}); !errors.As(err, &ge) {
			t.Errorf("%s, cleanup: %v", c.name, err)
		}
		if tr.calls != 0 {
			t.Errorf("%s: к машине не должно быть обращений, было %d", c.name, tr.calls)
		}
	}
}

func TestOnecWrite_NotConfigured(t *testing.T) {
	s := newService(t, &fakeTransport{canAuth: false}, domain.WriteAll)
	if _, err := s.OnecStage(context.Background(), machine(false), stageParams(t), time.Minute); !errors.Is(err, remote.ErrNotConfigured) {
		t.Errorf("%v", err)
	}
	if _, err := s.OnecPreflight(context.Background(), machine(false), domain.KindUpdate); !errors.Is(err, remote.ErrNotConfigured) {
		t.Errorf("%v", err)
	}
}

func TestOnecStage_ParamsAndResult(t *testing.T) {
	out := "noise\n" + `{"status":"staged","detail":"","copied":3,"skipped":0}` + "\n"
	tr := &fakeTransport{canAuth: true, res: sshx.Result{Stdout: []byte(out), Authenticated: true}}
	s := newService(t, tr, domain.WriteAll)
	p := stageParams(t)
	res, err := s.OnecStage(context.Background(), machine(false), p, time.Minute)
	if err != nil || res.Status != domain.CmdStaged {
		t.Fatalf("%+v %v", res, err)
	}
	if tr.script != catalog.OnecStage.Script {
		t.Error("выполняется скрипт каталога, а не произвольный текст")
	}
	if got, _ := tr.params.(map[string]any); got["password"] != secret || got["version"] != "8.3.27.2342" {
		t.Error("параметры уходят скрипту как данные")
	}
	if strings.Contains(tr.script, secret) {
		t.Error("пароль не подставляется в текст скрипта")
	}
}

// Исход записи по тому, что известно: отправлено и нет ответа — неизвестен; не дошло или скрипт отказал — известен.
func TestOnecWrite_FailureClassification(t *testing.T) {
	cases := []struct {
		name    string
		res     sshx.Result
		err     error
		unknown bool
		code    string
	}{
		{"обрыв после отправки", sshx.Result{}, &sshx.Error{Code: sshx.CodeTimeout, Sent: true}, true, ""},
		{"вывод слишком большой", sshx.Result{}, &sshx.Error{Code: sshx.CodeOutputTooLarge, Sent: true}, true, ""},
		{"не дошло до машины", sshx.Result{}, &sshx.Error{Code: sshx.CodeUnreachable}, false, string(sshx.CodeUnreachable)},
		{"вход не принят", sshx.Result{}, &sshx.Error{Code: sshx.CodeAuthFailed}, false, string(sshx.CodeAuthFailed)},
		{"скрипт отказал", sshx.Result{Stderr: []byte("script_error: bad version " + secret + "\n")},
			&sshx.Error{Code: sshx.CodeScriptFailed, Sent: true}, false, string(sshx.CodeScriptFailed)},
		{"код 0, ответа нет", sshx.Result{Stdout: []byte("мусор без JSON")}, nil, true, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tr := &fakeTransport{canAuth: true, res: c.res, err: c.err}
			s := newService(t, tr, domain.WriteAll)
			_, err := s.OnecStage(context.Background(), machine(false), stageParams(t), time.Minute)
			var unknown *remote.OutcomeUnknownError
			var run *remote.RunError
			switch {
			case c.unknown && !errors.As(err, &unknown):
				t.Fatalf("ожидался OutcomeUnknownError: %v", err)
			case !c.unknown && !errors.As(err, &run):
				t.Fatalf("ожидался RunError: %v", err)
			case !c.unknown && run.Code != c.code:
				t.Errorf("код %q, ожидался %q", run.Code, c.code)
			}
			if run != nil && strings.Contains(run.ScriptMsg, secret) {
				t.Error("пароль обменки остался в сообщении скрипта")
			}
		})
	}
}

func TestOnecWrite_CancelIsNotAFailureOfTheMachine(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tr := &fakeTransport{canAuth: true, err: &sshx.Error{Code: sshx.CodeCanceled, Sent: true, Err: ctx.Err()}}
	s := newService(t, tr, domain.WriteAll)
	_, err := s.OnecStage(ctx, machine(false), stageParams(t), time.Minute)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("отмена запроса — это отмена, а не неизвестный исход: %v", err)
	}
}

func TestOnecPreflightAndStatus_Read(t *testing.T) {
	// Чтение выполняется и при выключенной записи.
	facts := `{"os_build":19045,"os64":true,"smb_mapping":true,"free_bytes":1000,"client_running":true,"server_running":false,` +
		`"msi_busy":false}` + "\n"
	tr := &fakeTransport{canAuth: true, res: sshx.Result{Stdout: []byte(facts)}}
	s := newService(t, tr, domain.WriteOff)
	f, err := s.OnecPreflight(context.Background(), machine(true), domain.KindUpdate)
	if err != nil || !f.ClientRunning || f.FreeBytes != 1000 || !f.OS64 {
		t.Fatalf("%+v %v", f, err)
	}
	tr.res = sshx.Result{Stdout: []byte(`{"status":"ok","state":"done","exit_code":3010}` + "\n")}
	job := strings.Repeat("ab", 16)
	st, err := s.OnecJobStatus(context.Background(), machine(true), job, `C:\ProgramData\bitrix-auto\onec`)
	if err != nil || !st.Found || st.State != domain.RemoteJobDone || st.ExitCode == nil || *st.ExitCode != 3010 {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := s.OnecJobStatus(context.Background(), machine(true), "bad", `C:\x`); err == nil {
		t.Error("недопустимый идентификатор задачи отклоняется до запуска")
	}
	tr.res = sshx.Result{Stdout: []byte("не JSON")}
	var run *remote.RunError
	if _, err := s.OnecPreflight(context.Background(), machine(true), domain.KindUpdate); !errors.As(err, &run) || run.Code != domain.StatusErrBadOutput {
		t.Errorf("мусор вместо JSON: %v", err)
	}
	tr.err = &sshx.Error{Code: sshx.CodeUnreachable}
	if _, err := s.OnecPreflight(context.Background(), machine(true), domain.KindUpdate); !errors.As(err, &run) || run.Code != string(sshx.CodeUnreachable) {
		t.Errorf("машина недоступна: %v", err)
	}
}

// Для установки с нуля скрипт получает kind=install (поиск платформы на самом ПК), для обновления — без параметров.
func TestOnecPreflight_KindInstallParam(t *testing.T) {
	facts := `{"os_build":22631,"os64":true,"smb_mapping":true,"free_bytes":1000,"onec_present":true}` + "\n"
	tr := &fakeTransport{canAuth: true, res: sshx.Result{Stdout: []byte(facts)}}
	s := newService(t, tr, domain.WriteOff)
	f, err := s.OnecPreflight(context.Background(), machine(true), domain.KindInstall)
	if err != nil || !f.OnecPresent {
		t.Fatalf("%+v %v", f, err)
	}
	if got, _ := tr.params.(map[string]any); got["kind"] != "install" {
		t.Errorf("параметры: %#v", tr.params)
	}
	if _, err := s.OnecPreflight(context.Background(), machine(true), domain.KindUpdate); err != nil {
		t.Fatal(err)
	}
	if tr.params != nil {
		t.Errorf("для обновления параметров нет: %#v", tr.params)
	}
}
