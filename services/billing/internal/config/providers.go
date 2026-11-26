package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"bitrix-auto/services/billing/internal/domain"
)

// Sync содержит расписание и параметры включённых интеграций.
type Sync struct {
	Interval    time.Duration
	HTTPTimeout time.Duration
	Regru       *Regru
	Mango       *Mango
	UIS         *UIS
	IPEYE       *IPEYE
}

// Enabled сообщает, включено ли хотя бы одно обновление.
func (s Sync) Enabled() bool {
	return s.Regru != nil || s.Mango != nil || s.UIS != nil || s.IPEYE != nil
}

// Account содержит устойчивый внешний ID и адрес API.
type Account struct {
	ID  string
	URL string
}

type Regru struct {
	Account
	Username string
	Password string
}

type Mango struct {
	Account
	APIKey   string
	APISalt  string
	Location *time.Location
}

type UIS struct {
	Account
	Token       string
	Currency    string
	SnapshotDir string
}

type IPEYE struct {
	Account
	Token string
}

func loadSync() (Sync, error) {
	interval, err := duration("BILLING_SYNC_INTERVAL", "15m")
	if err != nil {
		return Sync{}, err
	}
	timeout, err := duration("BILLING_HTTP_TIMEOUT", "10s")
	if err != nil {
		return Sync{}, err
	}
	s := Sync{Interval: interval, HTTPTimeout: timeout}
	s.Regru, err = loadProvider("BILLING_REGRU", "https://api.reg.ru/api/regru2", loadRegru)
	if err != nil {
		return Sync{}, err
	}
	s.Mango, err = loadProvider("BILLING_MANGO", "https://app.mango-office.ru", loadMango)
	if err != nil {
		return Sync{}, err
	}
	s.UIS, err = loadUIS()
	if err != nil {
		return Sync{}, err
	}
	s.IPEYE, err = loadIPEYE()
	return s, err
}

var accountIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func loadProvider[T any](prefix, defaultURL string, load func(string, Account) (*T, error)) (*T, error) {
	account, err := loadAccount(prefix)
	if err != nil || account.ID == "" {
		return nil, err
	}
	account.URL, err = loadEndpoint(prefix, defaultURL)
	if err != nil {
		return nil, err
	}
	return load(prefix, account)
}

func loadAccount(prefix string) (Account, error) {
	enabled, err := strconv.ParseBool(env(prefix+"_ENABLED", "false"))
	if err != nil {
		return Account{}, fmt.Errorf("%s_ENABLED: ожидается true или false", prefix)
	}
	if !enabled {
		return Account{}, nil
	}

	id := strings.TrimSpace(env(prefix+"_ACCOUNT_ID", ""))
	if !accountIDPattern.MatchString(id) {
		return Account{}, fmt.Errorf("%s_ACCOUNT_ID: ожидается устойчивый идентификатор аккаунта", prefix)
	}
	return Account{ID: id}, nil
}

func loadEndpoint(prefix, defaultURL string) (string, error) {
	endpoint := env(prefix+"_URL", defaultURL)
	u, err := url.Parse(endpoint)
	if err != nil || !validEndpoint(u) {
		return "", fmt.Errorf("%s_URL: ожидается URL HTTPS или локальный URL HTTP", prefix)
	}
	return endpoint, nil
}

func validEndpoint(u *url.URL) bool {
	if u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	host := u.Hostname()
	return u.Scheme == "http" && (host == "localhost" || net.ParseIP(host).IsLoopback())
}

func loadRegru(prefix string, account Account) (*Regru, error) {
	cfg := &Regru{Account: account}
	err := errors.Join(required(prefix+"_USERNAME", &cfg.Username), required(prefix+"_PASSWORD", &cfg.Password))
	return cfg, err
}

func loadMango(prefix string, account Account) (*Mango, error) {
	cfg := &Mango{Account: account}
	if err := errors.Join(required(prefix+"_API_KEY", &cfg.APIKey), required(prefix+"_API_SALT", &cfg.APISalt)); err != nil {
		return nil, err
	}
	zone := env(prefix+"_TIMEZONE", "")
	location, err := time.LoadLocation(zone)
	if err != nil || zone == "" || zone == "Local" {
		return nil, fmt.Errorf("%s_TIMEZONE: ожидается явно заданный часовой пояс IANA", prefix)
	}
	cfg.Location = location
	return cfg, nil
}

func loadIPEYE() (*IPEYE, error) {
	const prefix = "BILLING_IPEYE"
	account, err := loadAccount(prefix)
	if err != nil || account.ID == "" {
		return nil, err
	}
	account.URL = env(prefix+"_GW_URL", "")
	u, err := url.Parse(account.URL)
	if err != nil || !validIPEYEEndpoint(u) {
		return nil, errors.New("BILLING_IPEYE_GW_URL: ожидается базовый HTTP(S) URL внутреннего шлюза")
	}
	cfg := &IPEYE{Account: account}
	return cfg, required(prefix+"_GW_TOKEN", &cfg.Token)
}

func validIPEYEEndpoint(u *url.URL) bool {
	return (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" &&
		u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" &&
		(u.EscapedPath() == "" || u.EscapedPath() == "/")
}

func loadUIS() (*UIS, error) {
	const prefix = "BILLING_UIS"
	account, err := loadAccount(prefix)
	if err != nil || account.ID == "" {
		return nil, err
	}
	id, err := strconv.ParseUint(account.ID, 10, 64)
	if err != nil || id == 0 || strconv.FormatUint(id, 10) != account.ID {
		return nil, fmt.Errorf("%s_ACCOUNT_ID: ожидается числовой app_id", prefix)
	}
	cfg := &UIS{Account: account, Currency: env(prefix+"_CURRENCY", "")}
	switch env(prefix+"_MODE", "data_api") {
	case "snapshot":
		if cfg.Currency != "RUB" {
			return nil, errors.New("BILLING_UIS_CURRENCY: для снимка ожидается RUB")
		}
		cfg.SnapshotDir = env(prefix+"_SNAPSHOT_DIR", "")
		if !filepath.IsAbs(cfg.SnapshotDir) {
			return nil, errors.New("BILLING_UIS_SNAPSHOT_DIR: ожидается абсолютный путь")
		}
		return cfg, nil
	case "data_api":
		cfg.URL, err = loadEndpoint(prefix, "https://dataapi.uiscom.ru/v2.0")
		if err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("BILLING_UIS_MODE: ожидается data_api или snapshot")
	}
	if _, err := domain.ParseMoney("0", cfg.Currency); err != nil {
		return nil, fmt.Errorf("%s_CURRENCY: ожидается код валюты ISO 4217", prefix)
	}
	return cfg, required(prefix+"_TOKEN", &cfg.Token)
}

func required(key string, value *string) error {
	*value = env(key, "")
	if strings.TrimSpace(*value) == "" {
		return fmt.Errorf("%s: значение обязательно", key)
	}
	return nil
}

func duration(key, fallback string) (time.Duration, error) {
	value, err := time.ParseDuration(env(key, fallback))
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s: ожидается положительная длительность, например %s", key, fallback)
	}
	return value, nil
}
