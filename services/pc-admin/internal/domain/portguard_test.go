package domain

import (
	"errors"
	"strings"
	"testing"
)

func guardReason(err error) (string, bool) {
	var ge *GuardError
	if errors.As(err, &ge) {
		return ge.Reason, true
	}
	return "", false
}

func TestCheckProtected_Denied(t *testing.T) {
	for name, r := range map[string]PortCloseRequest{
		"tcp/22":              {Protocol: "tcp", Port: 22, ExpectedProcess: "sshd", Action: ActionStopService, ServiceName: "TermService"},
		"tcp/22 чужой":        {Protocol: "tcp", Port: 22, ExpectedProcess: "other", Action: ActionStopProcess},
		"sshd процесс":        {Protocol: "tcp", Port: 2222, ExpectedProcess: "sshd.exe", Action: ActionStopProcess},
		"служба sshd":         {Protocol: "tcp", Port: 2222, ExpectedProcess: "svchost", Action: ActionStopService, ServiceName: "SSHD"},
		"служба RpcSs":        {Protocol: "tcp", Port: 135, ExpectedProcess: "svchost", Action: ActionStopService, ServiceName: "RpcSs"},
		"служба EventLog":     {Protocol: "tcp", Port: 1, ExpectedProcess: "svchost", Action: ActionStopService, ServiceName: "eventlog"},
		"lsass как процесс":   {Protocol: "tcp", Port: 49664, ExpectedProcess: "lsass", Action: ActionStopProcess},
		"svchost как процесс": {Protocol: "tcp", Port: 135, ExpectedProcess: "svchost", Action: ActionStopProcess},
		"System как процесс":  {Protocol: "tcp", Port: 445, ExpectedProcess: "System", Action: ActionStopProcess},
		"explorer":            {Protocol: "tcp", Port: 9000, ExpectedProcess: "explorer", Action: ActionStopProcess},
		"службой lsass":       {Protocol: "tcp", Port: 49664, ExpectedProcess: "lsass", Action: ActionStopService, ServiceName: "Foo"},
		"System чужой порт":   {Protocol: "tcp", Port: 80, ExpectedProcess: "System", Action: ActionStopService, ServiceName: "W3SVC"},
		"System чужая служба": {Protocol: "tcp", Port: 445, ExpectedProcess: "System", Action: ActionStopService, ServiceName: "WinRM"},
	} {
		if err := r.CheckProtected(); err == nil {
			t.Errorf("%s: ожидался отказ защитного списка", name)
		} else if reason, ok := guardReason(err); !ok || reason == "" {
			t.Errorf("%s: ошибка не *GuardError с причиной: %v", name, err)
		}
	}
}

func TestCheckProtected_Allowed(t *testing.T) {
	for name, r := range map[string]PortCloseRequest{
		"RDP":              {Protocol: "tcp", Port: 3389, ExpectedProcess: "svchost", Action: ActionStopService, ServiceName: "TermService"},
		"SMB через ядро":   {Protocol: "tcp", Port: 445, ExpectedProcess: "System", Action: ActionStopService, ServiceName: "LanmanServer"},
		"WinRM через ядро": {Protocol: "tcp", Port: 5985, ExpectedProcess: "System", Action: ActionStopService, ServiceName: "winrm"},
		"Spooler":          {Protocol: "tcp", Port: 49670, ExpectedProcess: "spoolsv", Action: ActionStopService, ServiceName: "Spooler"},
		"пользовательское": {Protocol: "tcp", Port: 8080, ExpectedProcess: "myapp", Action: ActionStopProcess},
		"udp 22 чужой":     {Protocol: "udp", Port: 22, ExpectedProcess: "myapp", Action: ActionStopProcess},
	} {
		if err := r.CheckProtected(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCloseOptions(t *testing.T) {
	type c struct {
		proto, process string
		port           int
		services       []string
		wantBlocked    bool
		wantOpts       string
	}
	for name, tc := range map[string]c{
		"tcp/22":                  {"tcp", "sshd", 22, []string{"sshd"}, true, ""},
		"RDP":                     {"tcp", "svchost", 3389, []string{"TermService"}, false, "stop_service:TermService"},
		"svchost: часть защищена": {"tcp", "svchost", 135, []string{"RpcSs", "RpcEptMapper", "Foo"}, false, "stop_service:Foo"},
		"svchost: всё защищено":   {"tcp", "svchost", 135, []string{"RpcSs", "RpcEptMapper"}, true, ""},
		"SMB":                     {"tcp", "System", 445, nil, false, "stop_service:LanmanServer"},
		"ядро: прочее":            {"tcp", "System", 80, nil, true, ""},
		"lsass":                   {"tcp", "lsass", 49664, nil, true, ""},
		"explorer":                {"tcp", "explorer", 9000, nil, true, ""},
		"приложение":              {"tcp", "myapp", 8080, nil, false, "stop_process:"},
		"приложение со службой": {"tcp", "myapp", 8080, []string{"MyApp"}, false, "stop_service:MyApp"},
		"странное имя":          {"tcp", "a;b", 8080, nil, true, ""},
	} {
		opts, blocked := CloseOptions(tc.proto, tc.port, tc.process, tc.services)
		var got []string
		for _, o := range opts {
			got = append(got, o.Action+":"+o.ServiceName)
		}
		if (blocked != "") != tc.wantBlocked || strings.Join(got, ",") != tc.wantOpts {
			t.Errorf("%s: варианты %q, причина %q", name, got, blocked)
		}
		if blocked != "" {
			for _, secret := range []string{tc.process, "RpcSs"} {
				if secret != "System" && strings.Contains(blocked, secret) && len(secret) > 3 {
					t.Errorf("%s: в причине имя %q", name, secret)
				}
			}
		}
		if len(opts) > 0 && blocked != "" {
			t.Errorf("%s: варианты и причина одновременно", name)
		}
	}
}

// Всё, что CloseOptions предлагает, защитный список должен пропускать (и наоборот для запретов).
func TestCloseOptions_ConsistentWithCheckProtected(t *testing.T) {
	cases := []struct {
		proto, process string
		port           int
		services       []string
	}{
		{"tcp", "svchost", 3389, []string{"TermService"}}, {"tcp", "System", 445, nil}, {"tcp", "System", 5985, nil},
		{"tcp", "myapp", 8080, nil}, {"tcp", "spoolsv", 9100, []string{"Spooler"}}, {"tcp", "svchost", 135, []string{"RpcSs", "Foo"}},
	}
	for _, c := range cases {
		opts, _ := CloseOptions(c.proto, c.port, c.process, c.services)
		for _, o := range opts {
			r := PortCloseRequest{Protocol: c.proto, Port: c.port, ExpectedProcess: c.process, Action: o.Action, ServiceName: o.ServiceName}
			if err := r.Check(); err != nil {
				t.Errorf("%+v: форма: %v", r, err)
			}
			if err := r.CheckProtected(); err != nil {
				t.Errorf("%+v: предложено, но запрещено: %v", r, err)
			}
		}
	}
}

func TestPortCloseRequest_Check(t *testing.T) {
	ok := PortCloseRequest{Protocol: "tcp", Port: 3389, ExpectedProcess: "svchost", Action: ActionStopService, ServiceName: "TermService"}
	if err := ok.Check(); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*PortCloseRequest){
		"протокол":               func(r *PortCloseRequest) { r.Protocol = "icmp" },
		"порт 0":                 func(r *PortCloseRequest) { r.Port = 0 },
		"порт 65536":             func(r *PortCloseRequest) { r.Port = 65536 },
		"процесс пуст":           func(r *PortCloseRequest) { r.ExpectedProcess = "" },
		"процесс с кавычкой":     func(r *PortCloseRequest) { r.ExpectedProcess = "a'; calc" },
		"действие":               func(r *PortCloseRequest) { r.Action = "restart" },
		"stop_service без имени": func(r *PortCloseRequest) { r.ServiceName = "" },
		"имя службы с маской":    func(r *PortCloseRequest) { r.ServiceName = "Term*" },
		"stop_process с именем":  func(r *PortCloseRequest) { r.Action = ActionStopProcess },
	} {
		r := ok
		mut(&r)
		var fe *FieldError
		if err := r.Check(); !errors.As(err, &fe) {
			t.Errorf("%s: ожидалась *FieldError, получено %v", name, err)
		}
	}
}

func TestCheckServiceStart(t *testing.T) {
	if err := CheckServiceStart("Spooler"); err != nil {
		t.Error(err)
	}
	var fe *FieldError
	if err := CheckServiceStart("a b"); !errors.As(err, &fe) {
		t.Errorf("форма: %v", err)
	}
	if _, ok := guardReason(CheckServiceStart("sshd")); !ok {
		t.Error("запуск sshd через сервис запрещён")
	}
}

func TestProtectedLists_Contents(t *testing.T) {
	for _, s := range []string{"sshd", "RpcSs", "RpcEptMapper", "DcomLaunch", "LSM", "SamSs", "EventLog", "Winmgmt", "BFE", "mpssvc",
		"CryptSvc", "Dnscache", "nsi", "Dhcp", "Netman", "NlaSvc", "lmhosts", "Power", "ProfSvc", "UserManager"} {
		if !IsProtectedService(s) {
			t.Errorf("служба %s должна быть в защитном списке", s)
		}
	}
	for _, s := range []string{"TermService", "LanmanServer", "WinRM", "Spooler"} {
		if IsProtectedService(s) {
			t.Errorf("служба %s не должна быть в защитном списке", s)
		}
	}
	for _, p := range []string{"System", "Idle", "smss", "csrss", "wininit", "winlogon", "services", "lsass", "svchost", "explorer"} {
		if !IsProtectedProcess(p) {
			t.Errorf("процесс %s должен быть в защитном списке", p)
		}
	}
	if len(ProtectedPIDs) != 2 || ProtectedPIDs[0] != 0 || ProtectedPIDs[1] != 4 {
		t.Errorf("PID: %v", ProtectedPIDs)
	}
}

func TestParseCommandResult(t *testing.T) {
	r, err := ParseCommandResult([]byte("noise\n{\"status\":\"owner_changed\",\"detail\":\"process\"}\n"))
	if err != nil || r.Status != CmdOwnerChanged || r.Detail != "process" {
		t.Errorf("%+v %v", r, err)
	}
	r, _ = ParseCommandResult([]byte(`{"status":"failed","detail":"Любой текст; rm -rf"}`))
	if r.Status != CmdFailed || r.Detail != "" {
		t.Errorf("чужой текст не должен попадать в detail: %+v", r)
	}
	for _, bad := range []string{"", `{"status":""}`, `{"status":"Hello World"}`, `not json`, `{"status":5}`} {
		if _, err := ParseCommandResult([]byte(bad)); err == nil {
			t.Errorf("%q: ожидалась ошибка", bad)
		}
	}
}
