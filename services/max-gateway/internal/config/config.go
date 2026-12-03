package config

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/libs/go/deployrole"
	"bitrix-auto/services/max-gateway/internal/domain"
)

// Prefix — префикс переменных окружения шлюза.
const Prefix = "MAX_GW"

// Переменные окружения.
const (
	EnvAddr         = Prefix + "_ADDR"
	EnvDBPath       = Prefix + "_DB_PATH"
	EnvLogLevel     = Prefix + "_LOG_LEVEL"
	EnvInterval     = Prefix + "_INTERVAL"
	EnvCheckTO      = Prefix + "_CHECK_TIMEOUT"
	EnvPanelURL     = Prefix + "_PANEL_URL"
	EnvPanelToken   = Prefix + "_PANEL_TOKEN" // секрет
	EnvPanelFile    = Prefix + "_PANEL_FILE"
	EnvPanelTO      = Prefix + "_PANEL_TIMEOUT"
	EnvBotToken     = Prefix + "_BOT_TOKEN" // секрет
	EnvChatID       = Prefix + "_CHAT_ID"
	EnvAPIURL       = Prefix + "_API_URL"
	EnvTimeout      = Prefix + "_TIMEOUT"
	EnvExtraCA      = Prefix + "_EXTRA_CA_FILE"
	EnvAlerts       = Prefix + "_ALERTS_ENABLED"
	EnvDownAfter    = Prefix + "_DOWN_AFTER"
	EnvConfirmOK    = Prefix + "_CONFIRM_OK"
	EnvMaxBodyKB    = Prefix + "_MAX_BODY_KB"
	EnvSendInterval = Prefix + "_SEND_INTERVAL"
	EnvSendRetries  = Prefix + "_SEND_RETRIES"
	// Источники камер для автопоиска (все — только чтение).
	EnvDiscovery    = Prefix + "_DISCOVERY"
	EnvRedlineURL   = Prefix + "_REDLINE_URL"
	EnvRedlineToken = Prefix + "_REDLINE_TOKEN" // секрет
	EnvPCAdminURL   = Prefix + "_PCADMIN_URL"
	EnvPCAdminToken = Prefix + "_PCADMIN_TOKEN" // секрет
	EnvIPEYEURL     = Prefix + "_IPEYE_URL"
	EnvIPEYEToken   = Prefix + "_IPEYE_TOKEN" // секрет
)

// Значения по умолчанию.
const (
	// DefaultAddr — адрес HTTP API: только локальный запуск. В образе Docker —
	// MAX_GW_ADDR=0.0.0.0:8080 (ENV в Dockerfile).
	DefaultAddr = "127.0.0.1:8085"
	// DefaultAPIURL — адрес Bot API MAX (подписан сертификатами НУЦ Минцифры).
	DefaultAPIURL = "https://platform-api2.max.ru"
	// DefaultPanelURL — адрес панели управления (источник списка домофонов).
	DefaultPanelURL = "http://127.0.0.1:8080"
	// DefaultRedlineURL — адрес redline-gateway (локальные ANPR-камеры).
	DefaultRedlineURL = "http://127.0.0.1:8086"
	// DefaultPCAdminURL — адрес pc-admin (сетевые камеры за роутерами).
	DefaultPCAdminURL = "http://127.0.0.1:8087"
	// DefaultIPEYEURL — адрес ipeye-gateway (облачные камеры).
	DefaultIPEYEURL = "http://127.0.0.1:8084"
)

// Config — настройки шлюза. Секреты — PanelToken, BotToken (не логировать);
// токены вызывающих читает bearer.FromEnv.
type Config struct {
	Addr     string
	DBPath   string
	LogLevel string
	// Interval — период фоновой проверки панелей.
	Interval time.Duration
	// CheckTimeout — срок TCP-проверки одной панели.
	CheckTimeout time.Duration
	// PanelURL/PanelToken/PanelTimeout — источник списка домофонов (панель управления).
	PanelURL   string
	PanelToken string
	// PanelFile — путь к локальному JSON-файлу со списком панелей (если задан,
	// используется вместо PanelURL).
	PanelFile    string
	PanelTimeout time.Duration
	// Discovery — включать ли автопоиск камер (redline-gateway, pc-admin,
	// ipeye-gateway). false — мониторятся только подтверждённые записи реестра.
	Discovery bool
	// Источники камер (пусто/token пусто — источник выключен).
	RedlineURL   string
	RedlineToken string
	PCAdminURL   string
	PCAdminToken string
	IPEYEURL     string
	IPEYEToken   string
	// SourceTimeout — срок запроса к источникам камер.
	SourceTimeout time.Duration
	// BotToken/ChatID/APIURL/Timeout/ExtraCAFile — клиент MAX.
	BotToken    string
	ChatID      int64
	APIURL      string
	MaxTimeout  time.Duration
	ExtraCAFile string
	// AlertsEnabled — отправлять ли уведомления в MAX (по умолчанию выключено).
	AlertsEnabled bool
	// DownAfter — сколько панель должна молчать, чтобы считаться недоступной
	// (по умолчанию 20 минут). Порог по времени, не по числу проверок.
	DownAfter    time.Duration
	ConfirmOK    int
	MaxBodyBytes int64
	// SendInterval, SendRetries — троттлинг и ретраи отправки в MAX.
	SendInterval time.Duration
	SendRetries  int
	// DeployRole — роль машины (файл вне репозитория).
	DeployRole deployrole.Result
}

// Load читает окружение (getenv — os.Getenv или подмена в тестах). Ошибка
// называет параметр, но не его значение.
func Load(getenv func(string) string) (Config, error) {
	c := Config{
		Addr:          orDefault(getenv(EnvAddr), DefaultAddr),
		DBPath:        orDefault(getenv(EnvDBPath), "/data/max-gateway.db"),
		LogLevel:      orDefault(getenv(EnvLogLevel), "info"),
		PanelURL:      strings.TrimRight(orDefault(getenv(EnvPanelURL), DefaultPanelURL), "/"),
		PanelToken:    strings.TrimSpace(getenv(EnvPanelToken)),
		PanelFile:     strings.TrimSpace(getenv(EnvPanelFile)),
		BotToken:      strings.TrimSpace(getenv(EnvBotToken)),
		APIURL:        strings.TrimRight(orDefault(getenv(EnvAPIURL), DefaultAPIURL), "/"),
		ExtraCAFile:   strings.TrimSpace(getenv(EnvExtraCA)),
		AlertsEnabled: boolEnv(getenv, EnvAlerts, false),
		Discovery:     boolEnv(getenv, EnvDiscovery, true),
		RedlineURL:    strings.TrimRight(strings.TrimSpace(getenv(EnvRedlineURL)), "/"),
		RedlineToken:  strings.TrimSpace(getenv(EnvRedlineToken)),
		PCAdminURL:    strings.TrimRight(strings.TrimSpace(getenv(EnvPCAdminURL)), "/"),
		PCAdminToken:  strings.TrimSpace(getenv(EnvPCAdminToken)),
		IPEYEURL:      strings.TrimRight(strings.TrimSpace(getenv(EnvIPEYEURL)), "/"),
		IPEYEToken:    strings.TrimSpace(getenv(EnvIPEYEToken)),
	}
	var err error
	if c.Interval, err = durationEnv(getenv, EnvInterval, 60*time.Second); err != nil {
		return Config{}, err
	}
	if c.CheckTimeout, err = durationEnv(getenv, EnvCheckTO, 3*time.Second); err != nil {
		return Config{}, err
	}
	if c.PanelTimeout, err = durationEnv(getenv, EnvPanelTO, 15*time.Second); err != nil {
		return Config{}, err
	}
	if c.SourceTimeout, err = durationEnv(getenv, EnvPanelTO, 15*time.Second); err != nil {
		return Config{}, err
	}
	if c.MaxTimeout, err = durationEnv(getenv, EnvTimeout, 15*time.Second); err != nil {
		return Config{}, err
	}
	if c.DownAfter, err = durationEnv(getenv, EnvDownAfter, 20*time.Minute); err != nil {
		return Config{}, err
	}
	if c.ConfirmOK, err = intEnv(getenv, EnvConfirmOK, 2); err != nil {
		return Config{}, err
	}
	bodyKB, err := intEnv(getenv, EnvMaxBodyKB, 64)
	if err != nil {
		return Config{}, err
	}
	c.MaxBodyBytes = int64(bodyKB) << 10
	if c.ChatID, err = int64Env(getenv, EnvChatID, 0); err != nil {
		return Config{}, err
	}
	if c.SendInterval, err = durationEnv(getenv, EnvSendInterval, 500*time.Millisecond); err != nil {
		return Config{}, err
	}
	if c.SendRetries, err = intEnv(getenv, EnvSendRetries, 2); err != nil {
		return Config{}, err
	}
	if err := c.validate(); err != nil {
		return Config{}, err
	}
	c.DeployRole = deployrole.Load(getenv)
	return c, nil
}

func (c Config) validate() error {
	switch {
	case c.PanelFile == "" && !validURL(c.PanelURL):
		return fmt.Errorf("%s: ожидается http(s)://<хост> (или задайте %s)", EnvPanelURL, EnvPanelFile)
	case !validURL(c.APIURL):
		return fmt.Errorf("%s: ожидается https://<хост>", EnvAPIURL)
	case c.Interval < time.Second:
		return fmt.Errorf("%s: не меньше 1s", EnvInterval)
	case c.CheckTimeout <= 0:
		return fmt.Errorf("%s: ожидается длительность больше 0", EnvCheckTO)
	case c.PanelTimeout <= 0:
		return fmt.Errorf("%s: ожидается длительность больше 0", EnvPanelTO)
	case c.SourceTimeout <= 0:
		return fmt.Errorf("%s: ожидается длительность больше 0", EnvPanelTO)
	case c.RedlineURL != "" && !validURL(c.RedlineURL):
		return fmt.Errorf("%s: ожидается http(s)://<хост>", EnvRedlineURL)
	case c.PCAdminURL != "" && !validURL(c.PCAdminURL):
		return fmt.Errorf("%s: ожидается http(s)://<хост>", EnvPCAdminURL)
	case c.IPEYEURL != "" && !validURL(c.IPEYEURL):
		return fmt.Errorf("%s: ожидается http(s)://<хост>", EnvIPEYEURL)
	case c.MaxTimeout <= 0:
		return fmt.Errorf("%s: ожидается длительность больше 0", EnvTimeout)
	case c.DownAfter < domain.MinDownAfter || c.DownAfter > domain.MaxDownAfter:
		return fmt.Errorf("%s: ожидается длительность от %s до %s", EnvDownAfter, domain.MinDownAfter, domain.MaxDownAfter)
	case c.ConfirmOK < domain.MinConfirm || c.ConfirmOK > domain.MaxConfirm:
		return fmt.Errorf("%s: ожидается число от %d до %d", EnvConfirmOK, domain.MinConfirm, domain.MaxConfirm)
	case c.MaxBodyBytes <= 0:
		return fmt.Errorf("%s: ожидается число больше 0", EnvMaxBodyKB)
	case c.SendInterval < 100*time.Millisecond || c.SendInterval > 10*time.Second:
		return fmt.Errorf("%s: ожидается длительность от 100ms до 10s", EnvSendInterval)
	case c.SendRetries < 0 || c.SendRetries > 10:
		return fmt.Errorf("%s: ожидается число от 0 до 10", EnvSendRetries)
	}
	if _, _, err := net.SplitHostPort(c.Addr); err != nil {
		return fmt.Errorf("%s: ожидается хост:порт", EnvAddr)
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("%s: ожидается debug, info, warn или error", EnvLogLevel)
	}
	// Согласованность оповещений: включены — нужен и токен бота, и чат.
	if c.AlertsEnabled {
		switch {
		case c.BotToken == "":
			return fmt.Errorf("%s: оповещения включены, но не задан токен бота %s", EnvAlerts, EnvBotToken)
		case c.ChatID == 0:
			return fmt.Errorf("%s: оповещения включены, но не задан id чата %s", EnvAlerts, EnvChatID)
		}
	}
	return nil
}

func validURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.RawQuery == ""
}

// LoadDotEnv читает файл KEY=VALUE (строки # — комментарии) и выставляет
// переменные, которых ещё нет в окружении. Нет файла — не ошибка.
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

func boolEnv(getenv func(string) string, name string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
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

func int64Env(getenv func(string) string, name string, def int64) (int64, error) {
	v := strings.TrimSpace(getenv(name))
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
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
		return 0, fmt.Errorf("%s: ожидается длительность (например 60s)", name)
	}
	return d, nil
}
