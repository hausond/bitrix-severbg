package config

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"bitrix-auto/libs/go/deployrole"
	"bitrix-auto/services/bitrix-gateway/internal/domain"
)

// Prefix — префикс переменных окружения шлюза.
const Prefix = "BITRIX_GW"

// Переменные окружения.
const (
	EnvWebhookURL     = Prefix + "_WEBHOOK_URL" // секрет
	EnvAddr           = Prefix + "_ADDR"
	EnvDBPath         = Prefix + "_DB_PATH"
	EnvRate           = Prefix + "_RATE"
	EnvRateMaxWait    = Prefix + "_RATE_MAX_WAIT"
	EnvPolicyFile     = Prefix + "_POLICY_FILE"
	EnvTestObjects    = Prefix + "_TEST_OBJECTS"
	EnvTestSources    = Prefix + "_TEST_SOURCE_DEALS"
	EnvMaxFileMB      = Prefix + "_MAX_FILE_MB"
	EnvMaxBodyMB      = Prefix + "_MAX_BODY_MB"
	EnvIdempotencyTTL = Prefix + "_IDEMPOTENCY_TTL"
	EnvLogLevel       = Prefix + "_LOG_LEVEL"
	EnvCabinetPilot   = Prefix + "_CABINET_PILOT"
	EnvCabinetSession = Prefix + "_CABINET_SESSION" // секрет, читается только для пилота
)

// DefaultAddr — адрес HTTP API по умолчанию: только локальный запуск. В образе
// Docker — BITRIX_GW_ADDR=0.0.0.0:8080 (ENV в Dockerfile).
const DefaultAddr = "127.0.0.1:8083"

// Config — настройки шлюза. Секрет в структуре — WebhookURL (не логировать и не печатать);
// токены вызывающих читает bearer.FromEnv.
type Config struct {
	WebhookURL string
	Addr       string
	DBPath     string
	// Rate — общий лимит запросов к порталу, запросов в секунду (переходный период — 1).
	Rate float64
	// RateMaxWait — сколько запрос ждёт слота в очереди; дольше — 429 + Retry-After.
	RateMaxWait time.Duration
	PolicyFile  string
	TestObjects bool
	// TestSourceDeals — сделки, из которых /v1/test/deals копирует файлы (copy_files).
	TestSourceDeals map[int64]bool
	// DeployRole — роль машины (файл вне репозитория): в роли dev запись all запрещена.
	DeployRole     deployrole.Result
	MaxFileBytes   int64
	MaxBodyBytes   int64
	IdempotencyTTL time.Duration
	LogLevel       string
	Policies       Policies
}

// Policies — политики вызывающих из файла политик.
type Policies struct {
	// TestCategoryID — воронка тестовых сделок (/v1/test/deals).
	TestCategoryID int64
	ByCaller       map[string]domain.Policy
}

// Load читает окружение (getenv — os.Getenv или подмена в тестах), файл политик и
// роль машины. Ошибка называет параметр, но не его значение.
func Load(getenv func(string) string) (Config, error) {
	c := Config{
		WebhookURL: strings.TrimSpace(getenv(EnvWebhookURL)),
		Addr:       orDefault(getenv(EnvAddr), DefaultAddr),
		DBPath:     orDefault(getenv(EnvDBPath), "/data/bitrix-gateway.db"),
		PolicyFile: orDefault(getenv(EnvPolicyFile), "/etc/bitrix-gateway/policy.yaml"),
		LogLevel:   orDefault(getenv(EnvLogLevel), "info"),
	}
	var err error
	if c.Rate, err = floatEnv(getenv, EnvRate, 1); err != nil {
		return Config{}, err
	}
	if c.RateMaxWait, err = durationEnv(getenv, EnvRateMaxWait, 30*time.Second); err != nil {
		return Config{}, err
	}
	if c.IdempotencyTTL, err = durationEnv(getenv, EnvIdempotencyTTL, domain.MinIdempotencyTTL); err != nil {
		return Config{}, err
	}
	fileMB, err := intEnv(getenv, EnvMaxFileMB, 40)
	if err != nil {
		return Config{}, err
	}
	bodyMB, err := intEnv(getenv, EnvMaxBodyMB, 30)
	if err != nil {
		return Config{}, err
	}
	c.MaxFileBytes, c.MaxBodyBytes = int64(fileMB)<<20, int64(bodyMB)<<20
	switch v := strings.ToLower(strings.TrimSpace(getenv(EnvTestObjects))); v {
	case "", "off":
	case "on":
		c.TestObjects = true
	default:
		return Config{}, fmt.Errorf("%s: ожидается on или off", EnvTestObjects)
	}
	if c.TestSourceDeals, err = idsEnv(getenv, EnvTestSources); err != nil {
		return Config{}, err
	}
	if err := c.validate(); err != nil {
		return Config{}, err
	}
	if c.Policies, err = LoadPolicies(c.PolicyFile); err != nil {
		return Config{}, err
	}
	c.DeployRole = deployrole.Load(getenv)
	if err := CheckDeployRole(c.DeployRole.Role, c.Policies); err != nil {
		return Config{}, err
	}
	return c, nil
}

// CheckDeployRole — защита «запись all только на эталоне»: на машине с ролью dev
// ни у одного вызывающего нет режима записи all (off и test_objects — везде).
func CheckDeployRole(role deployrole.Role, p Policies) error {
	if role.AllowsLiveAll() {
		return nil
	}
	for caller, pol := range p.ByCaller {
		if pol.WriteMode() == domain.WriteAll {
			return fmt.Errorf("вызывающий %s: write_mode all запрещён на машине с ролью %s "+
				"(роль — файл %s; all — только reference и production)", caller, role, deployrole.EnvFile)
		}
	}
	return nil
}

func (c Config) validate() error {
	switch {
	case c.WebhookURL == "":
		return fmt.Errorf("%s не задан", EnvWebhookURL)
	case c.Rate <= 0 || c.Rate > 2:
		return fmt.Errorf("%s: ожидается число больше 0 и не больше 2 (лимит портала — 2 запроса/с на все сервисы)", EnvRate)
	case c.RateMaxWait <= 0:
		return fmt.Errorf("%s: ожидается длительность больше 0", EnvRateMaxWait)
	case c.IdempotencyTTL < domain.MinIdempotencyTTL:
		return fmt.Errorf("%s: ключи хранятся не меньше %s", EnvIdempotencyTTL, domain.MinIdempotencyTTL)
	case c.MaxFileBytes <= 0:
		return fmt.Errorf("%s: ожидается число больше 0", EnvMaxFileMB)
	case c.MaxBodyBytes <= 0:
		return fmt.Errorf("%s: ожидается число больше 0", EnvMaxBodyMB)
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

// policyFile — формат файла политик (policy.example.yaml).
type policyFile struct {
	TestCategoryID *int64                 `yaml:"test_category_id"`
	Callers        map[string]policyEntry `yaml:"callers"`
}

type policyEntry struct {
	Endpoints      []string `yaml:"endpoints"`
	Categories     []int64  `yaml:"categories"`
	ReadCategories []int64  `yaml:"read_categories"`
	TargetStages   []string `yaml:"target_stages"`
	WriteMode      string   `yaml:"write_mode"`
	DealIDs        []int64  `yaml:"deal_ids"`
	TodoAssigneeID int64    `yaml:"todo_assignee_id"`
	Email          struct {
		Sender        string `yaml:"sender"`
		SenderName    string `yaml:"sender_name"`
		ResponsibleID int64  `yaml:"responsible_id"`
	} `yaml:"email"`
}

// LoadPolicies читает и проверяет файл политик. Незнакомые ключи — ошибка
// (опечатка в имени ключа не должна молча включать значение по умолчанию).
func LoadPolicies(path string) (Policies, error) {
	f, err := os.Open(path)
	if err != nil {
		return Policies{}, fmt.Errorf("%s: файл политик: %w", EnvPolicyFile, err)
	}
	defer f.Close()
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	var pf policyFile
	if err := dec.Decode(&pf); err != nil {
		return Policies{}, fmt.Errorf("файл политик %s: %w", path, err)
	}
	if pf.TestCategoryID == nil || *pf.TestCategoryID < 0 {
		return Policies{}, fmt.Errorf("файл политик %s: test_category_id: ожидается id воронки тестовых сделок", path)
	}
	if len(pf.Callers) == 0 {
		return Policies{}, fmt.Errorf("файл политик %s: нет ни одного вызывающего (callers)", path)
	}
	out := Policies{TestCategoryID: *pf.TestCategoryID, ByCaller: map[string]domain.Policy{}}
	for caller, e := range pf.Callers {
		p, err := domain.NewPolicy(caller, domain.PolicySpec{
			Operations: e.Endpoints, Categories: e.Categories, ReadCategories: e.ReadCategories,
			TargetStages: e.TargetStages, WriteMode: e.WriteMode, DealIDs: e.DealIDs, TodoAssigneeID: e.TodoAssigneeID,
			Email: domain.EmailSender{Address: e.Email.Sender, Name: e.Email.SenderName, ResponsibleID: e.Email.ResponsibleID},
		})
		if err != nil {
			return Policies{}, fmt.Errorf("файл политик %s: %w", path, err)
		}
		out.ByCaller[caller] = p
	}
	return out, nil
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

// idsEnv разбирает список id сделок через запятую; пусто — пустой список.
func idsEnv(getenv func(string) string, name string) (map[int64]bool, error) {
	out := map[int64]bool{}
	for _, part := range strings.Split(getenv(name), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id < 1 {
			return nil, fmt.Errorf("%s: ожидаются id сделок через запятую", name)
		}
		out[id] = true
	}
	return out, nil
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
