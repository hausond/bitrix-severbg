package catalog

import (
	"context"
	_ "embed" // go:embed скриптов каталога
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/sshx"
)

//go:embed system_status.ps1
var systemStatusScript string

//go:embed install_service_key.ps1
var installServiceKeyScript string

//go:embed software_inventory.ps1
var softwareInventoryScript string

//go:embed ports_listening.ps1
var portsListeningScript string

//go:embed firewall_rules.ps1
var firewallRulesScript string

//go:embed port_close.ps1
var portCloseScript string

//go:embed service_start.ps1
var serviceStartScript string

//go:embed onec_bases_collect.ps1
var onecBasesCollectScript string

// Kind — тип команды.
type Kind string

// Типы команд.
const (
	// Read — команда только читает: режимом записи и read_only не ограничена.
	Read Kind = "read"
	// Write — команда меняет машину: перед ней проверяется domain.Guard.AllowWrite.
	Write Kind = "write"
)

// ParamSpec — описание параметра команды. Validate проверяет значение и возвращает
// его в нормализованном виде.
type ParamSpec struct {
	Name        string
	Description string
	Validate    func(value string) (string, error)
}

// Command — команда каталога.
type Command struct {
	Name        string
	Kind        Kind
	Description string
	Params      []ParamSpec
	// Script — текст скрипта из файла каталога.
	Script string
	// Timeout — свой срок выполнения вместо PC_ADMIN_SSH_CMD_TIMEOUT (0 — общий); не больше MaxCommandTimeout.
	Timeout time.Duration
	// MaxOutput — свой предел вывода в байтах вместо общего (0 — общий).
	MaxOutput int
}

// MaxCommandTimeout — наибольший собственный срок команды каталога.
const MaxCommandTimeout = 60 * time.Second

// Own возвращает контекст с собственными сроком и пределом вывода команды (если они заданы).
func (c Command) Own(ctx context.Context) context.Context {
	return sshx.WithLimits(ctx, min(c.Timeout, MaxCommandTimeout), c.MaxOutput)
}

// Invocation — команда с проверенными параметрами, готовая к запуску на машине.
type Invocation struct {
	Command Command
	// Params уходят скрипту как JSON (аргумент param($P)), в текст скрипта не подставляются.
	Params map[string]string
}

// Команды каталога этапов а, б (часть 1) и г.
var (
	// PortsListening — слушающие порты TCP и UDP-конечные точки с процессами и службами, только чтение (этап б).
	PortsListening = Command{
		Name: "ports_listening", Kind: Read,
		Description: "слушающие порты: протокол, адрес, порт, имя процесса и его службы (без путей, командных строк и подключений)",
		Script:      portsListeningScript, Timeout: 45 * time.Second, MaxOutput: 2 << 20,
	}
	// FirewallRules — профили и правила брандмауэра, только чтение (этап б). Свой срок: на PowerShell 5.1 команда медленная.
	FirewallRules = Command{
		Name: "firewall_rules", Kind: Read,
		Description: "профили и правила брандмауэра Windows (программа — только имя файла)",
		Script:      firewallRulesScript, Timeout: MaxCommandTimeout, MaxOutput: 6 << 20,
	}
	// PortClose — закрыть порт остановкой службы или процесса (запись, этап б).
	PortClose = Command{
		Name: "port_close", Kind: Write,
		Description: "остановить службу или процесс, который держит порт (владелец порта проверяется на машине заново)",
		Params: []ParamSpec{
			{Name: ParamProtocol, Description: "tcp или udp", Validate: validateProtocol},
			{Name: ParamPort, Description: "номер порта 1–65535", Validate: validatePort},
			{Name: ParamExpectedProcess, Description: "ожидаемое имя процесса", Validate: validateProcess},
			{Name: ParamAction, Description: "stop_service или stop_process", Validate: validateAction},
			{Name: ParamServiceName, Description: "имя службы для stop_service, иначе пусто", Validate: validateServiceOrEmpty},
		},
		Script: portCloseScript, Timeout: MaxCommandTimeout,
	}
	// ServiceStart — запустить службу (запись, откат закрытия порта).
	ServiceStart = Command{
		Name: "service_start", Kind: Write,
		Description: "запустить службу по имени (откат остановки)",
		Params:      []ParamSpec{{Name: ParamServiceName, Description: "имя службы", Validate: validateService}},
		Script:      serviceStartScript, Timeout: MaxCommandTimeout,
	}
	// OnecBasesCollect — списки баз 1С, прописанные на машине (шаг 10.17a): общий список из CommonInfoBases и личные
	// ibases.v8i профилей. Только чтение; логины и пароли отбрасываются на машине.
	OnecBasesCollect = Command{
		Name: "onec_bases_collect", Kind: Read,
		Description: "списки баз 1С на машине: общий список (CommonInfoBases) и личный ibases.v8i профилей (белый список полей, без логинов и паролей, без имён профилей)",
		Script:      onecBasesCollectScript, Timeout: 45 * time.Second, MaxOutput: domain.MaxOneCBasesOutput,
	}
	// SoftwareInventory — список установленных программ из реестра, только чтение (этап г).
	SoftwareInventory = Command{
		Name: "software_inventory", Kind: Read,
		Description: "список установленных программ из веток Uninstall реестра HKLM (название, версия, издатель, дата, разрядность)",
		Script:      softwareInventoryScript,
	}
	// SystemStatus — характеристики и состояние машины (чтение).
	SystemStatus = Command{
		Name: "system_status", Kind: Read,
		Description: "характеристики и состояние машины: ОС, оборудование, процессор, память, диски, загрузка, сеть",
		Script:      systemStatusScript,
	}
	// InstallServiceKey — добавление публичного ключа сервиса в authorized_keys (запись).
	InstallServiceKey = Command{
		Name: "install_service_key", Kind: Write,
		Description: "добавить публичный ключ сервиса в authorized_keys пользователя SSH (идемпотентно)",
		Params: []ParamSpec{{
			Name: ParamPublicKey, Description: "публичный ключ ed25519: ssh-ed25519 <base64> [комментарий]",
			Validate: validatePublicKey,
		}},
		Script: installServiceKeyScript,
	}
)

// ParamPublicKey — параметр install_service_key.
const ParamPublicKey = "public_key"

// Параметры port_close и service_start.
const (
	ParamProtocol        = "protocol"
	ParamPort            = "port"
	ParamExpectedProcess = "expected_process"
	ParamAction          = "action"
	ParamServiceName     = "service_name"
)

func validateProtocol(v string) (string, error) {
	if !domain.ValidProtocol(v) {
		return "", fmt.Errorf("ожидается tcp или udp")
	}
	return v, nil
}

func validatePort(v string) (string, error) {
	n, err := strconv.Atoi(v)
	if err != nil || !domain.ValidPort(n) || strconv.Itoa(n) != v {
		return "", fmt.Errorf("ожидается число от 1 до 65535")
	}
	return v, nil
}

func validateProcess(v string) (string, error) {
	if !domain.ProcessNameOK(v) {
		return "", fmt.Errorf("недопустимое имя процесса")
	}
	return v, nil
}

func validateAction(v string) (string, error) {
	if v != domain.ActionStopService && v != domain.ActionStopProcess {
		return "", fmt.Errorf("ожидается stop_service или stop_process")
	}
	return v, nil
}

func validateService(v string) (string, error) {
	if !domain.ServiceNameOK(v) {
		return "", fmt.Errorf("недопустимое имя службы")
	}
	return v, nil
}

func validateServiceOrEmpty(v string) (string, error) {
	if v == "" {
		return v, nil
	}
	return validateService(v)
}

// All возвращает команды каталога, упорядоченные по имени.
func All() []Command {
	cmds := []Command{SystemStatus, InstallServiceKey, SoftwareInventory, PortsListening, FirewallRules, PortClose, ServiceStart,
		OnecPreflight, OnecStage, OnecInstallStart, OnecJobStatus, OnecCleanup, OnecBasesCollect, OnecBasesVerify, OnecBasesApply, OnecBasesRemove}
	sort.Slice(cmds, func(i, j int) bool { return cmds[i].Name < cmds[j].Name })
	return cmds
}

// Lookup возвращает команду по имени.
func Lookup(name string) (Command, bool) {
	for _, c := range All() {
		if c.Name == name {
			return c, true
		}
	}
	return Command{}, false
}

// Invoke проверяет параметры команды: неизвестный или отсутствующий параметр и
// значение, не прошедшее проверку, — ошибка (без значения параметра в тексте).
func (c Command) Invoke(values map[string]string) (Invocation, error) {
	known := make(map[string]ParamSpec, len(c.Params))
	for _, p := range c.Params {
		known[p.Name] = p
	}
	for name := range values {
		if _, ok := known[name]; !ok {
			return Invocation{}, fmt.Errorf("команда %s: неизвестный параметр %s", c.Name, name)
		}
	}
	out := make(map[string]string, len(c.Params))
	for _, p := range c.Params {
		v, ok := values[p.Name]
		if !ok {
			return Invocation{}, fmt.Errorf("команда %s: нет параметра %s", c.Name, p.Name)
		}
		norm, err := p.Validate(v)
		if err != nil {
			return Invocation{}, fmt.Errorf("команда %s: параметр %s: %w", c.Name, p.Name, err)
		}
		out[p.Name] = norm
	}
	return Invocation{Command: c, Params: out}, nil
}

// maxPublicKeyLine — предел строки публичного ключа (ed25519 — около 80 символов).
const maxPublicKeyLine = 200

// validatePublicKey принимает ровно одну строку «ssh-ed25519 <base64> [комментарий]»
// без опций и приводит её к виду «ssh-ed25519 <base64> pc-admin».
func validatePublicKey(v string) (string, error) {
	line := strings.TrimSpace(v)
	switch {
	case line == "" || len(line) > maxPublicKeyLine:
		return "", fmt.Errorf("ожидается одна строка до %d символов", maxPublicKeyLine)
	case strings.ContainsAny(line, "\r\n\x00"):
		return "", fmt.Errorf("ожидается одна строка")
	case !strings.HasPrefix(line, ssh.KeyAlgoED25519+" "):
		return "", fmt.Errorf("ожидается ключ %s", ssh.KeyAlgoED25519)
	}
	pub, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	switch {
	case err != nil:
		return "", fmt.Errorf("ключ не разобран")
	case len(options) > 0 || len(rest) > 0:
		return "", fmt.Errorf("ожидается одна строка без опций")
	case pub.Type() != ssh.KeyAlgoED25519:
		return "", fmt.Errorf("ожидается ключ %s", ssh.KeyAlgoED25519)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) + " pc-admin", nil
}
