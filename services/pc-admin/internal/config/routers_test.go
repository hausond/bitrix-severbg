package config

import (
	"strings"
	"testing"
	"time"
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
}

func TestLoadRouters_Custom(t *testing.T) {
	c, err := Load(env(map[string]string{
		EnvRouterDefaultUser: "mt-example", EnvRouterMinInterval: "5m", EnvRouterConcurrency: "2",
		EnvRouterDialTimeout: "5s", EnvRouterCmdTimeout: "8s", EnvRouterSessionLimit: "20s",
	}))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Routers
	if r.DefaultUser != "mt-example" || r.MinInterval != 5*time.Minute || r.Concurrency != 2 || r.DialTimeout != 5*time.Second ||
		r.CmdTimeout != 8*time.Second || r.SessionTimeout != 20*time.Second {
		t.Fatalf("значения: %+v", r)
	}
}

func TestLoadRouters_Errors(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"логин с пробелом":         {map[string]string{EnvRouterDefaultUser: "a b"}, EnvRouterDefaultUser},
		"интервал слишком мал":     {map[string]string{EnvRouterMinInterval: "1s"}, EnvRouterMinInterval},
		"интервал не длительность": {map[string]string{EnvRouterMinInterval: "минута"}, EnvRouterMinInterval},
		"параллельность 0":         {map[string]string{EnvRouterConcurrency: "0"}, EnvRouterConcurrency},
		"параллельность 11":        {map[string]string{EnvRouterConcurrency: "11"}, EnvRouterConcurrency},
		"параллельность не число":  {map[string]string{EnvRouterConcurrency: "много"}, EnvRouterConcurrency},
		"соединение 0":             {map[string]string{EnvRouterDialTimeout: "0s"}, EnvRouterDialTimeout},
		"команда 10m":              {map[string]string{EnvRouterCmdTimeout: "10m"}, EnvRouterCmdTimeout},
		"сеанс короче соединения":  {map[string]string{EnvRouterDialTimeout: "20s", EnvRouterSessionLimit: "10s"}, EnvRouterSessionLimit},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(env(tc.env))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, ждали упоминание %s", err, tc.want)
			}
		})
	}
}
