package catalog

import (
	_ "embed" // go:embed скриптов каталога
	"fmt"
	"sort"
	"strings"

	"golang.org/x/crypto/ssh"
)

//go:embed system_status.ps1
var systemStatusScript string

//go:embed install_service_key.ps1
var installServiceKeyScript string

//go:embed software_inventory.ps1
var softwareInventoryScript string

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
}

// Invocation — команда с проверенными параметрами, готовая к запуску на машине.
type Invocation struct {
	Command Command
	// Params уходят скрипту как JSON (аргумент param($P)), в текст скрипта не подставляются.
	Params map[string]string
}

// Команды каталога этапов а и г.
var (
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

// All возвращает команды каталога, упорядоченные по имени.
func All() []Command {
	cmds := []Command{SystemStatus, InstallServiceKey, SoftwareInventory}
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
