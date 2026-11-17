package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/libs/go/deployrole"
)

func TestLoadRouterPoll_DefaultsAreSafe(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	p := c.RouterPoll
	if p.Enabled {
		t.Fatal("по умолчанию опрос выключен (включает PC_ADMIN_ROUTER_POLL_ENABLED)")
	}
	if p.Collect {
		t.Fatal("по умолчанию опрос только проверяет связь: сбор включается PC_ADMIN_ROUTER_POLL_COLLECT")
	}
	if p.Interval != 30*time.Minute || p.SectionsInterval != 6*time.Hour || p.ConfigInterval != 24*time.Hour || p.MaxBackoff != 2*time.Hour ||
		p.Concurrency != DefaultRouterConcurrency || p.BreakerWindow != 10*time.Minute || p.BreakerThreshold != 3 || p.NetworkMinSample != 3 ||
		p.ClientKeep != 30*24*time.Hour || p.EventsRetention != 90*24*time.Hour || p.ExportMaxRows != 100000 || p.Tick != 15*time.Second {
		t.Fatalf("значения по умолчанию: %+v", p)
	}
}

func TestLoadRouterPoll_Custom(t *testing.T) {
	roleFile := filepath.Join(t.TempDir(), "deploy-role")
	if err := os.WriteFile(roleFile, []byte("reference"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(env(map[string]string{
		deployrole.EnvFile: roleFile, EnvRouterPollEnabled: "true", EnvRouterPollCollect: "true", EnvRouterPollInterval: "20m",
		EnvRouterPollSectionsInterval: "12h", EnvRouterPollConfigInterval: "48h", EnvRouterPollBackoffMax: "4h",
		EnvRouterConcurrency: "4", EnvRouterBreakerWindow: "5m",
		EnvRouterBreakerThreshold: "4", EnvRouterClientKeep: "720h", EnvRouterGoneAfter: "12h", EnvRouterAlertUnreachable: "1h",
		EnvRouterEventsRetentionDays: "30", EnvRouterExportMaxRows: "5000",
	}))
	if err != nil {
		t.Fatal(err)
	}
	p := c.RouterPoll
	if !p.Enabled || !p.Collect || p.Interval != 20*time.Minute || p.SectionsInterval != 12*time.Hour || p.ConfigInterval != 48*time.Hour ||
		p.MaxBackoff != 4*time.Hour || p.Concurrency != 4 || p.BreakerWindow != 5*time.Minute || p.BreakerThreshold != 4 ||
		p.ClientKeep != 720*time.Hour || p.GoneAfter != 12*time.Hour || p.AlertUnreachableAfter != time.Hour ||
		p.EventsRetention != 30*24*time.Hour || p.ExportMaxRows != 5000 {
		t.Fatalf("значения: %+v", p)
	}
}

func TestLoadRouterPoll_Errors(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"включение не булево":          {map[string]string{EnvRouterPollEnabled: "возможно"}, EnvRouterPollEnabled},
		"интервал не длительность":     {map[string]string{EnvRouterPollInterval: "часто"}, EnvRouterPollInterval},
		"интервал меньше минимума":     {map[string]string{EnvRouterPollInterval: "20s", EnvRouterMinInterval: "30s", EnvRouterPollBackoffMax: "1h"}, EnvRouterPollInterval},
		"разделы чаще лёгкого":         {map[string]string{EnvRouterPollSectionsInterval: "10m"}, EnvRouterPollSectionsInterval},
		"конфигурация чаще лёгкого":    {map[string]string{EnvRouterPollConfigInterval: "10m"}, EnvRouterPollConfigInterval},
		"потолок backoff меньше":       {map[string]string{EnvRouterPollBackoffMax: "10m"}, EnvRouterPollBackoffMax},
		"сбор не булев":                {map[string]string{EnvRouterPollCollect: "может"}, EnvRouterPollCollect},
		"порог предохранителя 1":       {map[string]string{EnvRouterBreakerThreshold: "1"}, EnvRouterBreakerThreshold},
		"окно предохранителя 0":        {map[string]string{EnvRouterBreakerWindow: "0s"}, EnvRouterBreakerWindow},
		"хранение устройств меньше":    {map[string]string{EnvRouterClientKeep: "1h"}, EnvRouterClientKeep},
		"пропажа устройства слишком":   {map[string]string{EnvRouterGoneAfter: "10s"}, EnvRouterGoneAfter},
		"недоступность слишком":        {map[string]string{EnvRouterAlertUnreachable: "10s"}, EnvRouterAlertUnreachable},
		"хранение событий 0 дней":      {map[string]string{EnvRouterEventsRetentionDays: "0"}, EnvRouterEventsRetentionDays},
		"хранение событий 4000 дней":   {map[string]string{EnvRouterEventsRetentionDays: "4000"}, EnvRouterEventsRetentionDays},
		"предел выгрузки 0":            {map[string]string{EnvRouterExportMaxRows: "0"}, EnvRouterExportMaxRows},
		"предел выгрузки слишком":      {map[string]string{EnvRouterExportMaxRows: "99999999"}, EnvRouterExportMaxRows},
		"выборка сети 1":               {map[string]string{EnvRouterNetworkMinSample: "1"}, EnvRouterNetworkMinSample},
		"период просмотра слишком":     {map[string]string{EnvRouterPollTick: "1ms"}, EnvRouterPollTick},
		"период просмотра не значение": {map[string]string{EnvRouterPollTick: "быстро"}, EnvRouterPollTick},
	} {
		_, err := Load(env(tc.env))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, ожидалось упоминание %s", name, err, tc.want)
		}
	}
}

// Короткий интервал нужен для проверок на поддельных роутерах и разрешён только на роли dev; на эталоне и боевом
// сервере минимум — 1 минута.
func TestLoadRouterPoll_ShortIntervalOnlyOnDev(t *testing.T) {
	short := map[string]string{EnvRouterPollInterval: "12s", EnvRouterPollSectionsInterval: "30s", EnvRouterPollConfigInterval: "60s",
		EnvRouterPollBackoffMax: "60s", EnvRouterMinInterval: "10s"}
	if _, err := Load(env(short)); err != nil {
		t.Fatalf("на dev короткий интервал допустим: %v", err)
	}
	roleFile := filepath.Join(t.TempDir(), "deploy-role")
	for _, role := range []string{"reference", "production"} {
		if err := os.WriteFile(roleFile, []byte(role), 0o600); err != nil {
			t.Fatal(err)
		}
		e := map[string]string{deployrole.EnvFile: roleFile}
		for k, v := range short {
			e[k] = v
		}
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), EnvRouterPollInterval) {
			t.Errorf("на роли %s интервал 12s должен быть отклонён: %v", role, err)
		}
		e[EnvRouterPollInterval] = "5m"
		e[EnvRouterPollSectionsInterval], e[EnvRouterPollConfigInterval], e[EnvRouterPollBackoffMax] = "6h", "24h", "2h"
		if _, err := Load(env(e)); err != nil {
			t.Errorf("на роли %s интервал 5m допустим: %v", role, err)
		}
	}
}
