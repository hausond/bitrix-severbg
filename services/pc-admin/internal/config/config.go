package config

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/libs/go/deployrole"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/secretbox"
)

// Prefix — префикс переменных окружения сервиса.
const Prefix = "PC_ADMIN"

// Переменные окружения. Токены вызывающих (PC_ADMIN_TOKEN_<CALLER>) читает bearer.FromEnv.
const (
	EnvAddr           = Prefix + "_ADDR"
	EnvDBPath         = Prefix + "_DB_PATH"
	EnvWriteMode      = Prefix + "_WRITE_MODE"
	EnvMaxBodyKB      = Prefix + "_MAX_BODY_KB"
	EnvIdempotencyTTL = Prefix + "_IDEMPOTENCY_TTL"
	EnvLogLevel       = Prefix + "_LOG_LEVEL"

	EnvSSHUser        = Prefix + "_SSH_USER"
	EnvSSHPassword    = Prefix + "_SSH_PASSWORD"
	EnvSSHKeyFile     = Prefix + "_SSH_KEY_FILE"
	EnvSSHPort        = Prefix + "_SSH_PORT"
	EnvSSHDialTimeout = Prefix + "_SSH_DIAL_TIMEOUT"
	EnvSSHCmdTimeout  = Prefix + "_SSH_CMD_TIMEOUT"
	EnvSSHConcurrency = Prefix + "_SSH_CONCURRENCY"

	// EnvSecretKey и EnvSecretKeyFile — ключ шифрования паролей машин в базе (32 байта в base64): значением
	// или файлом. Задают одно из двух; нет ни того ни другого — пароль машине задать нельзя.
	EnvSecretKey     = Prefix + "_SECRET_KEY"
	EnvSecretKeyFile = Prefix + "_SECRET_KEY_FILE"

	// Автоопрос машин (шаг 10.15). Выключен по умолчанию: само ничего не опрашивается.
	EnvPollEnabled          = Prefix + "_POLL_ENABLED"
	EnvPollStatusInterval   = Prefix + "_POLL_STATUS_INTERVAL"
	EnvPollPortsInterval    = Prefix + "_POLL_PORTS_INTERVAL"
	EnvPollSoftwareInterval = Prefix + "_POLL_SOFTWARE_INTERVAL"
	EnvPollFirewallInterval = Prefix + "_POLL_FIREWALL_INTERVAL"
	EnvPollConcurrency      = Prefix + "_POLL_CONCURRENCY"
	EnvPollBackoffMax       = Prefix + "_POLL_BACKOFF_MAX"

	// EnvAutoInstallKey — при добавлении машины (вручную или импортом CSV) сервис сам кладёт на неё служебный ключ.
	EnvAutoInstallKey = Prefix + "_AUTO_INSTALL_KEY"
)

// DefaultAddr — адрес HTTP API по умолчанию: только локальный запуск. В образе
// Docker — PC_ADMIN_ADDR=0.0.0.0:8080 (ENV в Dockerfile).
const DefaultAddr = "127.0.0.1:8087"

// SSH — настройки подключения к машинам по SSH.
type SSH struct {
	// User — пользователь на машинах (по умолчанию admin).
	User string
	// Password — эталонный пароль для машин без своего пароля и без служебного ключа;
	// пусто — вход по эталонному паролю невозможен. Тип Secret в журнал не попадает.
	Password domain.Secret
	// KeyFile — приватный ключ ed25519 вне репозитория (создаётся `pc-admin ssh-keygen`);
	// пусто — служебный ключ не настроен.
	KeyFile string
	// Port — порт SSH на машинах.
	Port int
	// DialTimeout — срок установки соединения и рукопожатия.
	DialTimeout time.Duration
	// CmdTimeout — срок выполнения команды каталога.
	CmdTimeout time.Duration
	// Concurrency — сколько SSH-сессий одновременно (на все машины вместе).
	Concurrency int
}

// MaxSSHConcurrency — верхняя граница PC_ADMIN_SSH_CONCURRENCY.
const MaxSSHConcurrency = 50

var sshUserRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// Границы и значения по умолчанию интервалов автоопроса. Минимумы защищают машины и сеть: состояние читается лёгким
// скриптом (минимум 1 минута), порты и список ПО — тяжелее (WMI, реестр), брандмауэр — самый тяжёлый (до минуты на машине).
const (
	DefaultPollStatusInterval   = 10 * time.Minute
	MinPollStatusInterval       = time.Minute
	DefaultPollPortsInterval    = 6 * time.Hour
	MinPollPortsInterval        = 10 * time.Minute
	DefaultPollSoftwareInterval = 24 * time.Hour
	MinPollSoftwareInterval     = time.Hour
	MinPollFirewallInterval     = time.Hour
	DefaultPollConcurrency      = 3
	DefaultPollBackoffMax       = time.Hour
	MinPollBackoffMax           = time.Minute
)

// Poll — настройки автоопроса машин по расписанию.
type Poll struct {
	// Enabled — автоопрос включён настройкой сервиса; рабочий выключатель (PUT /v1/poll) действует только при true.
	Enabled bool
	// StatusInterval, PortsInterval, SoftwareInterval, FirewallInterval — как часто опрашивается вид; у брандмауэра 0 — не опрашивается.
	StatusInterval   time.Duration
	PortsInterval    time.Duration
	SoftwareInterval time.Duration
	FirewallInterval time.Duration
	// Concurrency — сколько SSH-сеансов автоопрос занимает одновременно (не больше PC_ADMIN_SSH_CONCURRENCY).
	Concurrency int
	// BackoffMax — предел паузы между опросами недоступной машины.
	BackoffMax time.Duration
}

// Config — настройки сервиса. Токены вызывающих читает bearer.FromEnv; пароль SSH
// лежит в Config под типом Secret и в журнал не попадает.
type Config struct {
	Addr   string
	DBPath string
	// Guard — режим записи: действия на машинах (правки реестра им не ограничиваются).
	Guard          domain.Guard
	MaxBodyBytes   int64
	IdempotencyTTL time.Duration
	LogLevel       string
	// DeployRole — роль машины (файл вне репозитория): в роли dev режим записи all запрещён.
	DeployRole deployrole.Result
	SSH        SSH
	// AutoInstallKey — автоматическая установка служебного ключа на добавленные машины. Требует
	// PC_ADMIN_WRITE_MODE=all и PC_ADMIN_SSH_KEY_FILE (проверяется при старте).
	AutoInstallKey bool
	// Poll — автоопрос машин по расписанию (шаг 10.15).
	Poll Poll
	// Secrets — шифрование паролей машин в базе; nil — ключ не задан. Значение ключа в Config не хранится.
	Secrets *secretbox.Box
	// OneC — эталон версий 1С на SMB-обменке (шаг 10.16a); не настроено — функция выключена.
	OneC OneC
	// Routers — проверка роутеров MikroTik (шаг 10.18a).
	Routers Routers
	// RouterPoll — опрос роутеров по расписанию и журнал событий (шаг 10.18c).
	RouterPoll RouterPoll
	// RouterMaint — обслуживание роутеров: бэкапы, перезагрузка, обновления (шаг 10.22).
	RouterMaint RouterMaint
}

// Load читает окружение (getenv — os.Getenv или подмена в тестах). Ошибка
// называет параметр, но не его значение.
func Load(getenv func(string) string) (Config, error) {
	c := Config{
		Addr:     orDefault(getenv(EnvAddr), DefaultAddr),
		DBPath:   orDefault(getenv(EnvDBPath), "/data/pc-admin.db"),
		LogLevel: orDefault(getenv(EnvLogLevel), "info"),
	}
	var err error
	if c.IdempotencyTTL, err = durationEnv(getenv, EnvIdempotencyTTL, domain.MinIdempotencyTTL); err != nil {
		return Config{}, err
	}
	bodyKB, err := intEnv(getenv, EnvMaxBodyKB, 256)
	if err != nil {
		return Config{}, err
	}
	c.MaxBodyBytes = int64(bodyKB) << 10
	mode, err := domain.ParseWriteMode(getenv(EnvWriteMode))
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", EnvWriteMode, err)
	}
	if c.Guard, err = domain.NewGuard(mode); err != nil {
		return Config{}, fmt.Errorf("%s: %w", EnvWriteMode, err)
	}
	if c.SSH, err = loadSSH(getenv); err != nil {
		return Config{}, err
	}
	if v := strings.TrimSpace(getenv(EnvAutoInstallKey)); v != "" {
		if c.AutoInstallKey, err = strconv.ParseBool(v); err != nil {
			return Config{}, fmt.Errorf("%s: ожидается true или false", EnvAutoInstallKey)
		}
	}
	if c.AutoInstallKey {
		switch {
		case c.Guard.Mode() != domain.WriteAll:
			return Config{}, fmt.Errorf("%s=true требует %s=all: установка ключа — команда записи", EnvAutoInstallKey, EnvWriteMode)
		case c.SSH.KeyFile == "":
			return Config{}, fmt.Errorf("%s=true требует %s: нужен служебный ключ", EnvAutoInstallKey, EnvSSHKeyFile)
		}
	}
	if c.Poll, err = loadPoll(getenv); err != nil {
		return Config{}, err
	}
	if c.Secrets, err = loadSecrets(getenv); err != nil {
		return Config{}, err
	}
	if c.OneC, err = LoadOneC(getenv); err != nil {
		return Config{}, err
	}
	if c.Routers, err = LoadRouters(getenv); err != nil {
		return Config{}, err
	}
	if c.RouterPoll, err = LoadRouterPoll(getenv, c.Routers); err != nil {
		return Config{}, err
	}
	if c.RouterMaint, err = LoadRouterMaint(getenv); err != nil {
		return Config{}, err
	}
	if err := c.validate(); err != nil {
		return Config{}, err
	}
	c.DeployRole = deployrole.Load(getenv)
	if err := CheckDeployRole(c.DeployRole.Role, c.Guard.Mode()); err != nil {
		return Config{}, err
	}
	if c.Routers.Guard.Mode() == domain.WriteAll && !c.DeployRole.Role.AllowsLiveAll() {
		return Config{}, fmt.Errorf("%s=all запрещён на машине с ролью %s (роль — файл %s; all — только reference и production)",
			EnvRouterWriteMode, c.DeployRole.Role, deployrole.EnvFile)
	}
	// Роль известна только здесь: на dev интервал опроса может быть коротким (проверки на поддельных роутерах).
	if err := c.RouterPoll.Validate(c.Routers.MinInterval, c.DeployRole.Role.AllowsLiveAll()); err != nil {
		return Config{}, err
	}
	if err := c.RouterMaint.Validate(c.DeployRole.Role.AllowsLiveAll()); err != nil {
		return Config{}, err
	}
	return c, nil
}

// loadSecrets читает ключ шифрования паролей машин. Ошибка называет параметр, но не значение.
func loadSecrets(getenv func(string) string) (*secretbox.Box, error) {
	val := strings.TrimSpace(getenv(EnvSecretKey))
	file := strings.TrimSpace(getenv(EnvSecretKeyFile))
	switch {
	case val != "" && file != "":
		return nil, fmt.Errorf("%s и %s заданы вместе: нужно одно из двух", EnvSecretKey, EnvSecretKeyFile)
	case val != "":
		b, err := secretbox.ParseKey(val)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", EnvSecretKey, err)
		}
		return b, nil
	case file != "":
		b, err := secretbox.LoadKeyFile(file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", EnvSecretKeyFile, err)
		}
		return b, nil
	}
	return nil, nil
}

// loadPoll читает настройки автоопроса. Ошибка называет параметр, но не значение.
func loadPoll(getenv func(string) string) (Poll, error) {
	var (
		p   Poll
		err error
	)
	if v := strings.TrimSpace(getenv(EnvPollEnabled)); v != "" {
		if p.Enabled, err = strconv.ParseBool(v); err != nil {
			return Poll{}, fmt.Errorf("%s: ожидается true или false", EnvPollEnabled)
		}
	}
	for _, d := range []struct {
		dst  *time.Duration
		name string
		def  time.Duration
	}{
		{&p.StatusInterval, EnvPollStatusInterval, DefaultPollStatusInterval},
		{&p.PortsInterval, EnvPollPortsInterval, DefaultPollPortsInterval},
		{&p.SoftwareInterval, EnvPollSoftwareInterval, DefaultPollSoftwareInterval},
		{&p.FirewallInterval, EnvPollFirewallInterval, 0},
		{&p.BackoffMax, EnvPollBackoffMax, DefaultPollBackoffMax},
	} {
		if *d.dst, err = durationEnv(getenv, d.name, d.def); err != nil {
			return Poll{}, err
		}
	}
	if p.Concurrency, err = intEnv(getenv, EnvPollConcurrency, DefaultPollConcurrency); err != nil {
		return Poll{}, err
	}
	return p, nil
}

func (p Poll) validate(sshConcurrency int) error {
	switch {
	case p.StatusInterval < MinPollStatusInterval:
		return fmt.Errorf("%s: не меньше %s", EnvPollStatusInterval, MinPollStatusInterval)
	case p.PortsInterval < MinPollPortsInterval:
		return fmt.Errorf("%s: не меньше %s", EnvPollPortsInterval, MinPollPortsInterval)
	case p.SoftwareInterval < MinPollSoftwareInterval:
		return fmt.Errorf("%s: не меньше %s", EnvPollSoftwareInterval, MinPollSoftwareInterval)
	case p.FirewallInterval != 0 && p.FirewallInterval < MinPollFirewallInterval:
		return fmt.Errorf("%s: 0 (не опрашивать) или не меньше %s", EnvPollFirewallInterval, MinPollFirewallInterval)
	case p.BackoffMax < MinPollBackoffMax:
		return fmt.Errorf("%s: не меньше %s", EnvPollBackoffMax, MinPollBackoffMax)
	case p.Concurrency < 1:
		return fmt.Errorf("%s: ожидается число не меньше 1", EnvPollConcurrency)
	case p.Concurrency > sshConcurrency:
		return fmt.Errorf("%s: не больше %s (%d)", EnvPollConcurrency, EnvSSHConcurrency, sshConcurrency)
	}
	return nil
}

func loadSSH(getenv func(string) string) (SSH, error) {
	s := SSH{
		User:     orDefault(getenv(EnvSSHUser), "admin"),
		Password: domain.Secret(strings.TrimSpace(getenv(EnvSSHPassword))),
		KeyFile:  strings.TrimSpace(getenv(EnvSSHKeyFile)),
	}
	var err error
	if s.Port, err = intEnv(getenv, EnvSSHPort, 22); err != nil {
		return SSH{}, err
	}
	if s.DialTimeout, err = durationEnv(getenv, EnvSSHDialTimeout, 5*time.Second); err != nil {
		return SSH{}, err
	}
	if s.CmdTimeout, err = durationEnv(getenv, EnvSSHCmdTimeout, 30*time.Second); err != nil {
		return SSH{}, err
	}
	if s.Concurrency, err = intEnv(getenv, EnvSSHConcurrency, 5); err != nil {
		return SSH{}, err
	}
	return s, nil
}

func (s SSH) validate() error {
	switch {
	case !sshUserRe.MatchString(s.User):
		return fmt.Errorf("%s: ожидается имя пользователя: латинские буквы, цифры, «_», «.», «-», до 64 символов", EnvSSHUser)
	case s.Port < 1 || s.Port > 65535:
		return fmt.Errorf("%s: ожидается порт 1–65535", EnvSSHPort)
	case s.DialTimeout <= 0:
		return fmt.Errorf("%s: ожидается длительность больше 0", EnvSSHDialTimeout)
	case s.CmdTimeout <= 0:
		return fmt.Errorf("%s: ожидается длительность больше 0", EnvSSHCmdTimeout)
	case s.Concurrency < 1 || s.Concurrency > MaxSSHConcurrency:
		return fmt.Errorf("%s: ожидается число 1–%d", EnvSSHConcurrency, MaxSSHConcurrency)
	}
	return nil
}

// CheckDeployRole — защита «запись all только на эталоне и боевом сервере»: на
// машине с ролью dev режим записи all запрещён (off — везде).
func CheckDeployRole(role deployrole.Role, mode domain.WriteMode) error {
	if mode == domain.WriteAll && !role.AllowsLiveAll() {
		return fmt.Errorf("%s=all запрещён на машине с ролью %s (роль — файл %s; all — только reference и production)",
			EnvWriteMode, role, deployrole.EnvFile)
	}
	return nil
}

func (c Config) validate() error {
	switch {
	case strings.TrimSpace(c.DBPath) == "":
		return fmt.Errorf("%s: не задан путь к базе", EnvDBPath)
	case c.IdempotencyTTL < domain.MinIdempotencyTTL:
		return fmt.Errorf("%s: ключи хранятся не меньше %s", EnvIdempotencyTTL, domain.MinIdempotencyTTL)
	case c.MaxBodyBytes <= 0:
		return fmt.Errorf("%s: ожидается число больше 0", EnvMaxBodyKB)
	}
	if _, _, err := net.SplitHostPort(c.Addr); err != nil {
		return fmt.Errorf("%s: ожидается хост:порт", EnvAddr)
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("%s: ожидается debug, info, warn или error", EnvLogLevel)
	}
	if err := c.SSH.validate(); err != nil {
		return err
	}
	if err := c.OneC.Validate(); err != nil {
		return err
	}
	if err := c.Routers.Validate(); err != nil {
		return err
	}
	return c.Poll.validate(c.SSH.Concurrency)
}

// LoadDotEnv читает файл KEY=VALUE (строки # — комментарии) и выставляет
// переменные, которых ещё нет в окружении. Нет файла — не ошибка. Значения
// никуда не выводятся.
func LoadDotEnv(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("файл окружения %s: %w", path, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return fmt.Errorf("файл окружения %s: строка %d: ожидается KEY=VALUE", path, n)
		}
		if _, set := os.LookupEnv(key); set {
			continue
		}
		if err := os.Setenv(key, strings.Trim(strings.TrimSpace(value), `"`)); err != nil {
			return fmt.Errorf("файл окружения %s: строка %d: %w", path, n, err)
		}
	}
	return sc.Err()
}

func orDefault(v, def string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return def
}

func intEnv(getenv func(string) string, name string, def int) (int, error) {
	v := strings.TrimSpace(getenv(name))
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: ожидается целое число", name)
	}
	return n, nil
}

func durationEnv(getenv func(string) string, name string, def time.Duration) (time.Duration, error) {
	v := strings.TrimSpace(getenv(name))
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: ожидается длительность (например 24h)", name)
	}
	return d, nil
}
