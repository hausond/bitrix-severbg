package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/libs/go/deployrole"
)

func TestLoadRouters_Defaults(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Routers
	if r.DefaultUser != "admin" || r.MinInterval != time.Minute || r.Concurrency != 3 || r.DialTimeout != 10*time.Second ||
		r.CmdTimeout != 15*time.Second || r.SessionTimeout != 30*time.Second {
		t.Fatalf("значения по умолчанию: %+v", r)
	}
	if r.PollEnabled || r.PollInterval != 30*time.Minute || r.PollBackoffMax != 2*time.Hour {
		t.Fatalf("автоопрос по умолчанию: %+v", r)
	}
}

func TestLoadRouters_Custom(t *testing.T) {
	c, err := Load(env(map[string]string{
		EnvRouterDefaultUser: "mt-example", EnvRouterMinInterval: "5m", EnvRouterConcurrency: "2",
		EnvRouterDialTimeout: "5s", EnvRouterCmdTimeout: "8s", EnvRouterSessionLimit: "20s",
		EnvRouterPollEnabled: "true", EnvRouterPollInterval: "15m", EnvRouterPollBackoffMax: "4h",
	}))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Routers
	if r.DefaultUser != "mt-example" || r.MinInterval != 5*time.Minute || r.Concurrency != 2 || r.DialTimeout != 5*time.Second ||
		r.CmdTimeout != 8*time.Second || r.SessionTimeout != 20*time.Second {
		t.Fatalf("значения: %+v", r)
	}
	if !r.PollEnabled || r.PollInterval != 15*time.Minute || r.PollBackoffMax != 4*time.Hour {
		t.Fatalf("автоопрос: %+v", r)
	}
}

func TestLoadRouters_Errors(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"логин с пробелом":            {map[string]string{EnvRouterDefaultUser: "a b"}, EnvRouterDefaultUser},
		"интервал слишком мал":        {map[string]string{EnvRouterMinInterval: "1s"}, EnvRouterMinInterval},
		"интервал не длительность":    {map[string]string{EnvRouterMinInterval: "минута"}, EnvRouterMinInterval},
		"параллельность 0":            {map[string]string{EnvRouterConcurrency: "0"}, EnvRouterConcurrency},
		"параллельность 11":           {map[string]string{EnvRouterConcurrency: "11"}, EnvRouterConcurrency},
		"параллельность не число":     {map[string]string{EnvRouterConcurrency: "много"}, EnvRouterConcurrency},
		"соединение 0":                {map[string]string{EnvRouterDialTimeout: "0s"}, EnvRouterDialTimeout},
		"команда 10m":                 {map[string]string{EnvRouterCmdTimeout: "10m"}, EnvRouterCmdTimeout},
		"сеанс короче соединения":     {map[string]string{EnvRouterDialTimeout: "20s", EnvRouterSessionLimit: "10s"}, EnvRouterSessionLimit},
		"автоопрос: флаг не bool":     {map[string]string{EnvRouterPollEnabled: "да"}, EnvRouterPollEnabled},
		"автоопрос: интервал 1s":      {map[string]string{EnvRouterPollInterval: "1s"}, EnvRouterPollInterval},
		"автоопрос: пауза < интервал": {map[string]string{EnvRouterPollInterval: "1h", EnvRouterPollBackoffMax: "30m"}, EnvRouterPollBackoffMax},
		"автоопрос: пауза > предела":  {map[string]string{EnvRouterPollBackoffMax: "48h"}, EnvRouterPollBackoffMax},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(env(tc.env))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, ждали упоминание %s", err, tc.want)
			}
		})
	}
}

func TestLoadRouters_CollectDefaults(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Routers
	if r.CollectTimeout != time.Minute || !r.StoreHostnames || r.MaxClients != 10000 || r.ActiveWindow != 15*time.Minute {
		t.Fatalf("значения по умолчанию сбора: %+v", r)
	}
}

func TestLoadRouters_CollectCustom(t *testing.T) {
	c, err := Load(env(map[string]string{
		EnvRouterCollectTimeout: "90s", EnvRouterStoreHostnames: "false", EnvRouterMaxClients: "500", EnvRouterActiveWindow: "5m",
	}))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Routers
	if r.CollectTimeout != 90*time.Second || r.StoreHostnames || r.MaxClients != 500 || r.ActiveWindow != 5*time.Minute {
		t.Fatalf("значения: %+v", r)
	}
}

func TestLoadRouters_CollectErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"сбор короче соединения": {map[string]string{EnvRouterDialTimeout: "20s", EnvRouterCollectTimeout: "10s"}, EnvRouterCollectTimeout},
		"сбор 10m":        {map[string]string{EnvRouterCollectTimeout: "10m"}, EnvRouterCollectTimeout},
		"имена не булево": {map[string]string{EnvRouterStoreHostnames: "возможно"}, EnvRouterStoreHostnames},
		"предел мал":      {map[string]string{EnvRouterMaxClients: "10"}, EnvRouterMaxClients},
		"предел велик":    {map[string]string{EnvRouterMaxClients: "1000000"}, EnvRouterMaxClients},
		"предел не число": {map[string]string{EnvRouterMaxClients: "много"}, EnvRouterMaxClients},
		"окно мало":       {map[string]string{EnvRouterActiveWindow: "10s"}, EnvRouterActiveWindow},
		"окно велико":     {map[string]string{EnvRouterActiveWindow: "48h"}, EnvRouterActiveWindow},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(env(tc.env))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, ждали упоминание %s", err, tc.want)
			}
		})
	}
}

func TestLoadRouters_RefreshDefaultsAndCustom(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Routers
	if r.RefreshTimeout != 120*time.Second || r.ObjectComments || r.ConfigKeep != 20 || r.ConfigMaxBytes != 2<<20 {
		t.Fatalf("значения по умолчанию: %+v", r)
	}
	c, err = Load(env(map[string]string{EnvRouterRefreshTimeout: "3m", EnvRouterObjectComments: "true",
		EnvRouterConfigKeep: "5", EnvRouterConfigMaxBytes: "131072"}))
	if err != nil {
		t.Fatal(err)
	}
	r = c.Routers
	if r.RefreshTimeout != 3*time.Minute || !r.ObjectComments || r.ConfigKeep != 5 || r.ConfigMaxBytes != 131072 {
		t.Fatalf("значения: %+v", r)
	}
}

func TestLoadRouters_RefreshErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"обновление короче соединения": {map[string]string{EnvRouterDialTimeout: "20s", EnvRouterRefreshTimeout: "10s"}, EnvRouterRefreshTimeout},
		"обновление 10m":               {map[string]string{EnvRouterRefreshTimeout: "10m"}, EnvRouterRefreshTimeout},
		"комментарии не булево":        {map[string]string{EnvRouterObjectComments: "возможно"}, EnvRouterObjectComments},
		"версий 0":                     {map[string]string{EnvRouterConfigKeep: "0"}, EnvRouterConfigKeep},
		"версий много":                 {map[string]string{EnvRouterConfigKeep: "1000"}, EnvRouterConfigKeep},
		"размер мал":                   {map[string]string{EnvRouterConfigMaxBytes: "1000"}, EnvRouterConfigMaxBytes},
		"размер велик":                 {map[string]string{EnvRouterConfigMaxBytes: "999999999"}, EnvRouterConfigMaxBytes},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(env(tc.env))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, ждали упоминание %s", err, tc.want)
			}
		})
	}
}

func TestLoadRouters_WriteDefaultsAndCustom(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Routers
	if r.Guard.Mode() != "off" || r.KeyDir != "" || !r.EraseAfterKey || r.RevertTimeout != 5*time.Minute || len(r.SourceAddrs) != 0 {
		t.Fatalf("значения записи по умолчанию: %+v", r)
	}
	c, err = Load(env(map[string]string{EnvRouterKeyDir: "/data/router-keys", EnvRouterEraseAfterKey: "false", EnvRouterRevertTimeout: "10m",
		EnvRouterSourceAddrs: "203.0.113.7, 198.51.100.9/24"}))
	if err != nil {
		t.Fatal(err)
	}
	r = c.Routers
	if r.KeyDir != "/data/router-keys" || r.EraseAfterKey || r.RevertTimeout != 10*time.Minute ||
		strings.Join(r.SourceAddrs, "|") != "198.51.100.0/24|203.0.113.7" {
		t.Fatalf("значения записи: %+v", r)
	}
}

func TestLoadRouters_WriteErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"режим записи неизвестен": {map[string]string{EnvRouterWriteMode: "maybe"}, EnvRouterWriteMode},
		"стирание не булево":      {map[string]string{EnvRouterEraseAfterKey: "возможно"}, EnvRouterEraseAfterKey},
		"таймер 10s":              {map[string]string{EnvRouterRevertTimeout: "10s"}, EnvRouterRevertTimeout},
		"таймер 2h":               {map[string]string{EnvRouterRevertTimeout: "2h"}, EnvRouterRevertTimeout},
		"источник не адрес":       {map[string]string{EnvRouterSourceAddrs: "сервер"}, EnvRouterSourceAddrs},
		"источник IPv6":           {map[string]string{EnvRouterSourceAddrs: "::1"}, EnvRouterSourceAddrs},
		"режим all без роли":      {map[string]string{EnvRouterWriteMode: "all"}, EnvRouterWriteMode},
	} {
		_, err := Load(env(tc.env))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, ожидалось упоминание %s", name, err, tc.want)
		}
	}
}

func TestLoadRouters_WriteAllNeedsRole(t *testing.T) {
	roleFile := filepath.Join(t.TempDir(), "deploy-role")
	e := map[string]string{EnvRouterWriteMode: "all", deployrole.EnvFile: roleFile}
	for _, role := range []string{"dev", "stage"} {
		if err := os.WriteFile(roleFile, []byte(role), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(env(e)); err == nil {
			t.Errorf("all при роли %s должен быть запрещён", role)
		}
	}
	for _, role := range []string{"reference", "production"} {
		if err := os.WriteFile(roleFile, []byte(role), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(env(e))
		if err != nil || c.Routers.Guard.Mode() != "all" {
			t.Errorf("all при роли %s: %v", role, err)
		}
		// Запись на роутеры не включает запись на машины: у них свой режим.
		if c.Guard.Mode() != "off" {
			t.Errorf("запись на машины включилась вместе с записью на роутеры: %v", c.Guard.Mode())
		}
	}
}

func TestLoadRouters_LeaseComments(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil || !c.Routers.LeaseComments {
		t.Fatalf("по умолчанию комментарии аренд читаются: %v %+v", err, c.Routers.LeaseComments)
	}
	c, err = Load(env(map[string]string{EnvRouterLeaseComments: "false"}))
	if err != nil || c.Routers.LeaseComments {
		t.Fatalf("false: %v %+v", err, c.Routers.LeaseComments)
	}
	if _, err = Load(env(map[string]string{EnvRouterLeaseComments: "возможно"})); err == nil ||
		!strings.Contains(err.Error(), EnvRouterLeaseComments) {
		t.Fatalf("неверное значение: %v", err)
	}
}
