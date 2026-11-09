package domain

import (
	"fmt"
	"strings"
)

// Защитный список закрытия портов (этап б, часть 1). Закрыть порт — остановить службу или процесс,
// который его держит; список запрещает то, что ломает систему или управление машиной. Он
// дублируется проверкой в скрипте catalog/port_close.ps1 (тест catalog сверяет оба списка);
// менять — только коммитом, обоснование — в README сервиса и ADR 0002.

// Действия закрытия порта.
const (
	ActionStopService = "stop_service"
	ActionStopProcess = "stop_process"
)

// SSHPort — порт, по которому сервис управляет машиной: его закрывать нельзя никогда.
const SSHPort = 22

// ProtectedServices — службы, остановка которых ломает систему или управление; запрещены и остановка,
// и запуск через сервис. Сравнение без учёта регистра.
var ProtectedServices = []string{
	"sshd", "RpcSs", "RpcEptMapper", "DcomLaunch", "LSM", "SamSs", "EventLog", "Winmgmt", "BFE", "mpssvc",
	"CryptSvc", "Dnscache", "nsi", "Dhcp", "Netman", "NlaSvc", "lmhosts", "Power", "ProfSvc", "UserManager",
	"PlugPlay", "gpsvc", "BrokerInfrastructure", "SystemEventsBroker", "CoreMessagingRegistrar", "KeyIso",
}

// ProtectedProcesses — процессы, которые нельзя останавливать как процесс. svchost — исключение:
// его служба останавливается по имени службы, но не процессом. System — владелец портов ядра
// (SMB, HTTP.sys): закрывается только службой из KernelPortServices.
var ProtectedProcesses = []string{
	"System", "Idle", "smss", "csrss", "wininit", "winlogon", "services", "lsass", "svchost", "explorer", "sshd",
}

// ProtectedPIDs — PID, которые нельзя останавливать никогда. PID в API не принимается; список
// проверяет скрипт на машине.
var ProtectedPIDs = []int{0, 4}

// KernelPortServices — порты, которые держит ядро (процесс System, PID 4), и служба, остановка которой их
// освобождает. Ключ — «протокол/порт».
var KernelPortServices = map[string]string{
	"tcp/445":  "LanmanServer",
	"tcp/5985": "WinRM",
	"tcp/5986": "WinRM",
}

const kernelProcess = "System"

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

func normProcess(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 4 && strings.EqualFold(s[len(s)-4:], ".exe") {
		s = s[:len(s)-4]
	}
	return s
}

// IsProtectedService — служба из защитного списка.
func IsProtectedService(name string) bool { return containsFold(ProtectedServices, name) }

// IsProtectedProcess — процесс из защитного списка.
func IsProtectedProcess(name string) bool { return containsFold(ProtectedProcesses, normProcess(name)) }

func portKey(proto string, port int) string { return fmt.Sprintf("%s/%d", proto, port) }

// KernelService возвращает службу, которая освобождает порт ядра; ok = false — порт не из списка.
func KernelService(proto string, port int) (string, bool) {
	s, ok := KernelPortServices[portKey(proto, port)]
	return s, ok
}

// PortCloseOption — допустимый способ закрыть порт.
type PortCloseOption struct {
	Action string
	// ServiceName — для stop_service; для stop_process пусто.
	ServiceName string
}

// CloseOptions возвращает способы закрыть порт записи снимка или, если их нет, причину отказа
// защитного списка (blocked). Причина — без имён процессов и служб.
func CloseOptions(proto string, port int, process string, services []string) (opts []PortCloseOption, blocked string) {
	proc := normProcess(process)
	switch {
	case proto == ProtoTCP && port == SSHPort:
		return nil, "порт tcp/22 — SSH: по нему сервис управляет машиной, закрывать его нельзя"
	case !ProcessNameOK(proc):
		return nil, "имя процесса не годится для команды"
	case strings.EqualFold(proc, kernelProcess):
		if svc, ok := KernelService(proto, port); ok && !IsProtectedService(svc) {
			return []PortCloseOption{{Action: ActionStopService, ServiceName: svc}}, ""
		}
		return nil, "порт держит ядро Windows (процесс System): остановкой службы его не закрыть"
	case len(services) > 0:
		for _, s := range services {
			if ServiceNameOK(s) && !IsProtectedService(s) {
				opts = append(opts, PortCloseOption{Action: ActionStopService, ServiceName: s})
			}
		}
		if len(opts) == 0 {
			return nil, "все службы процесса в защитном списке: их остановка ломает систему или управление"
		}
		return opts, ""
	case IsProtectedProcess(proc):
		return nil, "процесс в защитном списке: его остановка ломает систему или управление"
	}
	return []PortCloseOption{{Action: ActionStopProcess}}, ""
}

// PortCloseRequest — запрос закрытия порта. PID не передаётся: скрипт находит владельца сам.
type PortCloseRequest struct {
	Protocol        string
	Port            int
	ExpectedProcess string
	Action          string
	// ServiceName — для stop_service; для stop_process пусто.
	ServiceName string
}

// Check проверяет форму запроса (400 validation_failed).
func (r PortCloseRequest) Check() error {
	switch {
	case !ValidProtocol(r.Protocol):
		return &FieldError{Field: "protocol", Reason: "ожидается tcp или udp"}
	case !ValidPort(r.Port):
		return &FieldError{Field: "port", Reason: "ожидается число от 1 до 65535"}
	case !ProcessNameOK(r.ExpectedProcess):
		return &FieldError{Field: "expected_process", Reason: "ожидается имя процесса из снимка (до 100 символов)"}
	}
	switch r.Action {
	case ActionStopService:
		if !ServiceNameOK(r.ServiceName) {
			return &FieldError{Field: "service_name", Reason: "для stop_service нужно имя службы (буквы, цифры, _ . $ -, до 80 символов)"}
		}
	case ActionStopProcess:
		if r.ServiceName != "" {
			return &FieldError{Field: "service_name", Reason: "для stop_process имя службы не передаётся"}
		}
	default:
		return &FieldError{Field: "action", Reason: "ожидается stop_service или stop_process"}
	}
	return nil
}

// CheckProtected применяет защитный список к запросу; отказ — *GuardError (403 forbidden_by_guard).
func (r PortCloseRequest) CheckProtected() error {
	proc := normProcess(r.ExpectedProcess)
	switch {
	case r.Protocol == ProtoTCP && r.Port == SSHPort:
		return &GuardError{Reason: "порт tcp/22 — SSH: по нему сервис управляет машиной, закрывать его нельзя"}
	case strings.EqualFold(proc, "sshd"):
		return &GuardError{Reason: "действия над sshd запрещены"}
	}
	switch r.Action {
	case ActionStopService:
		if IsProtectedService(r.ServiceName) {
			return &GuardError{Reason: "служба в защитном списке: её остановка ломает систему или управление"}
		}
		if strings.EqualFold(proc, kernelProcess) {
			if svc, ok := KernelService(r.Protocol, r.Port); !ok || !strings.EqualFold(svc, r.ServiceName) {
				return &GuardError{Reason: "порт держит ядро Windows (процесс System): остановкой этой службы его не закрыть"}
			}
		} else if IsProtectedProcess(proc) && !strings.EqualFold(proc, "svchost") {
			return &GuardError{Reason: "процесс в защитном списке: его остановка ломает систему или управление"}
		}
	case ActionStopProcess:
		if IsProtectedProcess(proc) {
			return &GuardError{Reason: "процесс в защитном списке: его остановка ломает систему или управление"}
		}
	}
	return nil
}

// CheckServiceStart проверяет запрос запуска службы (откат закрытия порта): форма имени — *FieldError,
// служба из защитного списка — *GuardError.
func CheckServiceStart(name string) error {
	if !ServiceNameOK(name) {
		return &FieldError{Field: "service_name", Reason: "ожидается имя службы (буквы, цифры, _ . $ -, до 80 символов)"}
	}
	if IsProtectedService(name) {
		return &GuardError{Reason: "служба в защитном списке: действия над ней через сервис запрещены"}
	}
	return nil
}

// Итог закрытия порта.
const (
	OutcomeClosed    = "closed"
	OutcomeStillOpen = "still_open"
	OutcomeUnknown   = "unknown"
)

// PortCloseOutcome — итог закрытия порта: closed, still_open или unknown (и код причины, если итог неизвестен).
type PortCloseOutcome struct {
	Outcome string
	Reason  string
}

// ListensPort — в снимке есть слушающая точка протокола и порта.
func (inv PortInventory) ListensPort(proto string, port int) bool {
	for _, e := range inv.Items {
		if e.Protocol == proto && e.Port == port {
			return true
		}
	}
	return false
}
