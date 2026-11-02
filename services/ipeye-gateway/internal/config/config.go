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
	"bitrix-auto/services/ipeye-gateway/internal/domain"
)

// Prefix — префикс переменных окружения шлюза.
const Prefix = "IPEYE_GW"

// Переменные окружения.
const (
	EnvLogin          = Prefix + "_LOGIN"    // учётная запись ЛК (API и веб-ЛК) — секрет
	EnvPassword       = Prefix + "_PASSWORD" // секрет
	EnvLKLogin        = Prefix + "_LK_LOGIN" // другая учётная запись для веб-ЛК (необязательно) — секрет
	EnvLKPassword     = Prefix + "_LK_PASSWORD"
	EnvAPIURL         = Prefix + "_API_URL"
	EnvLKURL          = Prefix + "_LK_URL"
	EnvLKUserGroup    = Prefix + "_LK_USER_GROUP"
	EnvAddr           = Prefix + "_ADDR"
	EnvDBPath         = Prefix + "_DB_PATH"
	EnvSnapshotTTL    = Prefix + "_SNAPSHOT_TTL"
	EnvWriteMode      = Prefix + "_WRITE_MODE"
	EnvTestLogins     = Prefix + "_TEST_LOGINS"
	EnvAPIRate        = Prefix + "_API_RATE"
	EnvLKInterval     = Prefix + "_LK_INTERVAL"
	EnvLKMaxWait      = Prefix + "_LK_MAX_WAIT"
	EnvRequestTimeout = Prefix + "_REQUEST_TIMEOUT"
	EnvWriteTimeout   = Prefix + "_WRITE_TIMEOUT"
	EnvMaxBodyKB      = Prefix + "_MAX_BODY_KB"
	EnvIdempotencyTTL = Prefix + "_IDEMPOTENCY_TTL"
	EnvLogLevel       = Prefix + "_LOG_LEVEL"
)

// DefaultLKURL — адрес веб-ЛК IPEYE (адрес API значения по умолчанию не имеет).
const DefaultLKURL = "https://www.ipeye.ru/ipeye_service/index.php"

// MinLKInterval — веб-ЛК: не чаще одного действия в 3 с (стандарт §7).
const MinLKInterval = 3 * time.Second

// DefaultAddr — адрес HTTP API по умолчанию: только локальный запуск. В образе
// Docker — IPEYE_GW_ADDR=0.0.0.0:8080 (ENV в Dockerfile).
const DefaultAddr = "127.0.0.1:8084"

// Config — настройки шлюза. Секреты — Login, Password, LKLogin, LKPassword (не
// логировать и не печатать); токены вызывающих читает bearer.FromEnv.
type Config struct {
	Login, Password     string
	LKLogin, LKPassword string
	APIURL              string
	LKURL               string
	// LKUserGroup — группа псевдопользователей ЛК для новых жильцов (название);
	// пусто — «Без группы».
	LKUserGroup string
	Addr        string
	DBPath      string
	// SnapshotTTL — сколько держать снимок ЛК в кэше; 0 — не кэшировать.
	SnapshotTTL time.Duration
	Guard       domain.Guard
	// APIRate — лимит запросов к API IPEYE, запросов в секунду.
	APIRate float64
	// LKInterval — пауза между действиями в веб-ЛК (не меньше 3 с).
	LKInterval time.Duration
	// LKMaxWait — сколько операция ждёт очереди к веб-ЛК; дольше — 429.
	LKMaxWait time.Duration
	// RequestTimeout — таймаут одного HTTP-запроса к IPEYE.
	RequestTimeout time.Duration
	// WriteTimeout — срок изменения вместе с проверками (создание через веб-ЛК —
	// около десяти действий по 3 с).
	WriteTimeout   time.Duration
	MaxBodyBytes   int64
	IdempotencyTTL time.Duration
	LogLevel       string
	// DeployRole — роль машины (файл вне репозитория): в роли dev запись all запрещена.
	DeployRole deployrole.Result
}

// Load читает окружение (getenv — os.Getenv или подмена в тестах). Ошибка
// называет параметр, но не его значение.
func Load(getenv func(string) string) (Config, error) {
	c := Config{
		Login:       strings.TrimSpace(getenv(EnvLogin)),
		Password:    getenv(EnvPassword),
		LKLogin:     strings.TrimSpace(getenv(EnvLKLogin)),
		LKPassword:  getenv(EnvLKPassword),
		APIURL:      strings.TrimSpace(getenv(EnvAPIURL)),
		LKURL:       orDefault(getenv(EnvLKURL), DefaultLKURL),
		LKUserGroup: strings.TrimSpace(getenv(EnvLKUserGroup)),
		Addr:        orDefault(getenv(EnvAddr), DefaultAddr),
		DBPath:      orDefault(getenv(EnvDBPath), "/data/ipeye-gateway.db"),
		LogLevel:    orDefault(getenv(EnvLogLevel), "info"),
	}
	if c.LKLogin == "" && c.LKPassword == "" {
		c.LKLogin, c.LKPassword = c.Login, c.Password
	}
	if err := c.loadNumbers(getenv); err != nil {
		return Config{}, err
	}
	mode, err := domain.ParseWriteMode(getenv(EnvWriteMode))
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", EnvWriteMode, err)
	}
	if c.Guard, err = domain.NewGuard(mode, strings.Split(getenv(EnvTestLogins), ",")); err != nil {
		return Config{}, fmt.Errorf("%s / %s: %w", EnvWriteMode, EnvTestLogins, err)
	}
	if err := c.validate(); err != nil {
		return Config{}, err
	}
	c.DeployRole = deployrole.Load(getenv)
	if err := CheckDeployRole(c.DeployRole.Role, c.Guard.Mode()); err != nil {
		return Config{}, err
	}
	return c, nil
}

// CheckDeployRole — защита «запись all только на эталоне»: на машине с ролью dev
// режим записи all запрещён (off и test_logins — везде).
func CheckDeployRole(role deployrole.Role, mode domain.WriteMode) error {
	if mode == domain.WriteAll && !role.AllowsLiveAll() {
		return fmt.Errorf("%s=all запрещён на машине с ролью %s (роль — файл %s; all — только reference и production)",
			EnvWriteMode, role, deployrole.EnvFile)
	}
	return nil
}

func (c *Config) loadNumbers(getenv func(string) string) error {
	var err error
	if c.SnapshotTTL, err = durationEnv(getenv, EnvSnapshotTTL, 30*time.Second); err != nil {
		return err
	}
	if c.APIRate, err = floatEnv(getenv, EnvAPIRate, 2); err != nil {
		return err
	}
	if c.LKInterval, err = durationEnv(getenv, EnvLKInterval, MinLKInterval); err != nil {
		return err
	}
	if c.LKMaxWait, err = durationEnv(getenv, EnvLKMaxWait, 2*time.Minute); err != nil {
		return err
	}
	if c.RequestTimeout, err = durationEnv(getenv, EnvRequestTimeout, 60*time.Second); err != nil {
		return err
	}
	if c.WriteTimeout, err = durationEnv(getenv, EnvWriteTimeout, 5*time.Minute); err != nil {
		return err
	}
	if c.IdempotencyTTL, err = durationEnv(getenv, EnvIdempotencyTTL, domain.MinIdempotencyTTL); err != nil {
		return err
	}
	bodyKB, err := intEnv(getenv, EnvMaxBodyKB, 64)
	if err != nil {
		return err
	}
	c.MaxBodyBytes = int64(bodyKB) << 10
	return nil
}

func (c Config) validate() error {
	switch {
	case c.Login == "" || c.Password == "":
		return fmt.Errorf("%s и %s не заданы", EnvLogin, EnvPassword)
	case c.LKLogin == "" || c.LKPassword == "":
		return fmt.Errorf("%s и %s: задайте оба или ни одного", EnvLKLogin, EnvLKPassword)
	case !validURL(c.APIURL):
		return fmt.Errorf("%s: ожидается https://<хост>/<путь> (адрес REST API IPEYE)", EnvAPIURL)
	case !validURL(c.LKURL):
		return fmt.Errorf("%s: ожидается https://<хост>/ipeye_service/index.php", EnvLKURL)
	case c.SnapshotTTL < 0:
		return fmt.Errorf("%s: ожидается длительность не меньше 0", EnvSnapshotTTL)
	case c.APIRate <= 0 || c.APIRate > 5:
		return fmt.Errorf("%s: ожидается число больше 0 и не больше 5", EnvAPIRate)
	case c.LKInterval < MinLKInterval:
		return fmt.Errorf("%s: не меньше %s (веб-ЛК — не чаще одного действия в 3 с)", EnvLKInterval, MinLKInterval)
	case c.LKMaxWait <= 0:
		return fmt.Errorf("%s: ожидается длительность больше 0", EnvLKMaxWait)
	case c.RequestTimeout <= 0:
		return fmt.Errorf("%s: ожидается длительность больше 0", EnvRequestTimeout)
	case c.WriteTimeout < time.Minute:
		return fmt.Errorf("%s: не меньше 1m (создание через веб-ЛК — около десяти действий по 3 с)", EnvWriteTimeout)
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
	return nil
}

func validURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.RawQuery == ""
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

func floatEnv(getenv func(string) string, name string, def float64) (float64, error) {
	v := strings.TrimSpace(getenv(name))
	if v == "" {
		return def, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: ожидается число", name)
	}
	return f, nil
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
		return 0, fmt.Errorf("%s: ожидается длительность (например 30s)", name)
	}
	return d, nil
}
