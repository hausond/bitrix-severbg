package config

import (
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Переменные окружения контроля версий 1С (шаг 10.16a). Всё только на чтение: сервис читает каталог обменки
// по SMB и ничего на ней не меняет.
const (
	EnvSMBUser     = Prefix + "_SMB_USER"
	EnvSMBPassword = Prefix + "_SMB_PASSWORD"
	EnvSMBDomain   = Prefix + "_SMB_DOMAIN"
	EnvSMBTimeout  = Prefix + "_SMB_TIMEOUT"

	EnvOneCShareHost     = Prefix + "_1C_SHARE_HOST"
	EnvOneCShareName     = Prefix + "_1C_SHARE_NAME"
	EnvOneCSharePath     = Prefix + "_1C_SHARE_PATH"
	EnvOneCCheckInterval = Prefix + "_1C_CHECK_INTERVAL"
)

// Значения по умолчанию и границы.
const (
	DefaultOneCCheckInterval = time.Hour
	MinOneCCheckInterval     = 5 * time.Minute
	DefaultSMBTimeout        = 20 * time.Second
)

var (
	smbHostRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,253}$`)
	smbUserRe = regexp.MustCompile(`^[^\x00-\x1f\\/]{1,104}$`)
)

// OneC — настройки эталона версий 1С на SMB-обменке. Пустая настройка (ни одного значения) — функция выключена.
type OneC struct {
	// User, Password, Domain — учётная запись для чтения обменки; права нужны только на чтение. User и Password —
	// Secret: в журнал, ошибки, аудит, метрики и JSON не попадают.
	User     domain.Secret
	Password domain.Secret
	Domain   string
	// ShareHost — сервер (имя или адрес, можно с портом host:port); ShareName — имя общего ресурса; SharePath — папка
	// с версиями внутри ресурса (кириллица и пробелы допустимы).
	ShareHost string
	ShareName string
	SharePath string
	// CheckInterval — как часто проверять обменку; 0 — автопроверка выключена (остаётся ручная).
	CheckInterval time.Duration
	// Timeout — срок установки соединения и чтения каталога.
	Timeout time.Duration
	// Update — обновление платформы на машинах (шаг 10.16b).
	Update OneCUpdate
}

// Configured — заданы все настройки обменки (проверенные Validate).
func (o OneC) Configured() bool {
	return o.User != "" && o.Password != "" && o.ShareHost != "" && o.ShareName != "" && o.SharePath != ""
}

// touched — задано хоть что-то из настроек обменки (кроме интервалов, у которых есть значения по умолчанию).
func (o OneC) touched() bool {
	return o.User != "" || o.Password != "" || o.Domain != "" || o.ShareHost != "" || o.ShareName != "" || o.SharePath != ""
}

// LoadOneC читает настройки обменки; значения проверяет только по форме. Полноту (Validate) проверяет Load: команда
// `pc-admin smb-ls` обходится без пути.
func LoadOneC(getenv func(string) string) (OneC, error) {
	o := OneC{
		User:      domain.Secret(strings.TrimSpace(getenv(EnvSMBUser))),
		Password:  domain.Secret(strings.TrimSpace(getenv(EnvSMBPassword))),
		Domain:    strings.TrimSpace(getenv(EnvSMBDomain)),
		ShareHost: strings.TrimSpace(getenv(EnvOneCShareHost)),
		ShareName: strings.TrimSpace(getenv(EnvOneCShareName)),
		SharePath: cleanSharePath(getenv(EnvOneCSharePath)),
	}
	var err error
	if o.CheckInterval, err = durationEnv(getenv, EnvOneCCheckInterval, DefaultOneCCheckInterval); err != nil {
		return OneC{}, err
	}
	if o.Timeout, err = durationEnv(getenv, EnvSMBTimeout, DefaultSMBTimeout); err != nil {
		return OneC{}, err
	}
	if o.Update, err = loadOneCUpdate(getenv); err != nil {
		return OneC{}, err
	}
	return o, o.validateShape()
}

// cleanSharePath приводит путь к виду «a/b» (разделители — «/», без краевых).
func cleanSharePath(v string) string {
	v = strings.TrimSpace(v)
	v = strings.ReplaceAll(v, `\`, "/")
	return strings.Trim(v, "/ ")
}

// validateShape проверяет значения, которые заданы.
func (o OneC) validateShape() error {
	switch {
	case o.User != "" && !smbUserRe.MatchString(o.User.Reveal()):
		return fmt.Errorf("%s: недопустимое имя пользователя", EnvSMBUser)
	case o.Domain != "" && !smbUserRe.MatchString(o.Domain):
		return fmt.Errorf("%s: недопустимое имя домена", EnvSMBDomain)
	case o.ShareHost != "" && !validShareHost(o.ShareHost):
		return fmt.Errorf("%s: ожидается имя или адрес сервера (можно с портом), без «\\» и «/»", EnvOneCShareHost)
	case o.ShareName != "" && strings.ContainsAny(o.ShareName, `\/`):
		return fmt.Errorf("%s: ожидается имя общего ресурса без «\\» и «/»", EnvOneCShareName)
	case o.CheckInterval != 0 && o.CheckInterval < MinOneCCheckInterval:
		return fmt.Errorf("%s: 0 (выключена) или не меньше %s", EnvOneCCheckInterval, MinOneCCheckInterval)
	case o.Timeout <= 0:
		return fmt.Errorf("%s: ожидается длительность больше 0", EnvSMBTimeout)
	}
	for _, part := range strings.Split(o.SharePath, "/") {
		if part == ".." || part == "." {
			return fmt.Errorf("%s: «.» и «..» в пути не допускаются", EnvOneCSharePath)
		}
	}
	if strings.ContainsAny(o.SharePath, "\x00*?<>|\"") {
		return fmt.Errorf("%s: недопустимые символы в пути", EnvOneCSharePath)
	}
	return nil
}

func validShareHost(h string) bool {
	if host, port, err := net.SplitHostPort(h); err == nil {
		return port != "" && smbHostRe.MatchString(host)
	}
	return smbHostRe.MatchString(h)
}

// Validate — если задано хоть что-то из настроек обменки, должно быть задано всё нужное (иначе — ошибка старта
// с названием первого недостающего параметра).
func (o OneC) Validate() error {
	if !o.touched() {
		return nil
	}
	for _, r := range []struct {
		name string
		ok   bool
	}{
		{EnvOneCShareHost, o.ShareHost != ""}, {EnvOneCShareName, o.ShareName != ""}, {EnvOneCSharePath, o.SharePath != ""},
		{EnvSMBUser, o.User != ""}, {EnvSMBPassword, o.Password != ""},
	} {
		if !r.ok {
			return fmt.Errorf("%s: не задан (контроль версий 1С настроен не полностью)", r.name)
		}
	}
	return nil
}
