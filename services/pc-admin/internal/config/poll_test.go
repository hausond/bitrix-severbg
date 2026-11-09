package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoad_PollDefaults(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	p := c.Poll
	if p.Enabled || p.StatusInterval != 10*time.Minute || p.PortsInterval != 6*time.Hour || p.SoftwareInterval != 24*time.Hour ||
		p.FirewallInterval != 0 || p.Concurrency != 3 || p.BackoffMax != time.Hour {
		t.Errorf("автоопрос по умолчанию: %+v", p)
	}
}

func TestLoad_PollValues(t *testing.T) {
	c, err := Load(env(map[string]string{
		EnvPollEnabled: "true", EnvPollStatusInterval: "1m", EnvPollPortsInterval: "10m", EnvPollSoftwareInterval: "1h",
		EnvPollFirewallInterval: "12h", EnvPollConcurrency: "5", EnvPollBackoffMax: "2h",
	}))
	if err != nil {
		t.Fatal(err)
	}
	p := c.Poll
	if !p.Enabled || p.StatusInterval != time.Minute || p.PortsInterval != 10*time.Minute || p.SoftwareInterval != time.Hour ||
		p.FirewallInterval != 12*time.Hour || p.Concurrency != 5 || p.BackoffMax != 2*time.Hour {
		t.Errorf("автоопрос: %+v", p)
	}
}

func TestLoad_PollErrorsNameTheParameter(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"флаг_не_булев", map[string]string{EnvPollEnabled: "возможно"}, EnvPollEnabled},
		{"состояние_реже_минуты", map[string]string{EnvPollStatusInterval: "59s"}, EnvPollStatusInterval},
		{"состояние_не_срок", map[string]string{EnvPollStatusInterval: "часто"}, EnvPollStatusInterval},
		{"порты_слишком_часто", map[string]string{EnvPollPortsInterval: "9m"}, EnvPollPortsInterval},
		{"по_слишком_часто", map[string]string{EnvPollSoftwareInterval: "59m"}, EnvPollSoftwareInterval},
		{"брандмауэр_слишком_часто", map[string]string{EnvPollFirewallInterval: "30m"}, EnvPollFirewallInterval},
		{"предел_паузы_мал", map[string]string{EnvPollBackoffMax: "30s"}, EnvPollBackoffMax},
		{"параллельность_ноль", map[string]string{EnvPollConcurrency: "0"}, EnvPollConcurrency},
		{"параллельность_не_число", map[string]string{EnvPollConcurrency: "много"}, EnvPollConcurrency},
		{"параллельность_больше_ssh", map[string]string{EnvSSHConcurrency: "2", EnvPollConcurrency: "3"}, EnvPollConcurrency},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(env(tt.env))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ожидалась ошибка с %s: %v", tt.want, err)
			}
			for _, v := range tt.env {
				if strings.Contains(err.Error(), v) && len(v) > 3 {
					t.Errorf("в тексте ошибки значение %q", v)
				}
			}
		})
	}
}

func TestLoad_PollFirewallZeroMeansOff(t *testing.T) {
	c, err := Load(env(map[string]string{EnvPollFirewallInterval: "0"}))
	if err != nil || c.Poll.FirewallInterval != 0 {
		t.Fatalf("0 — не опрашивать: %v %+v", err, c.Poll)
	}
}

func TestLoad_PollConcurrencyEqualToSSHIsAllowed(t *testing.T) {
	if _, err := Load(env(map[string]string{EnvSSHConcurrency: "3", EnvPollConcurrency: "3"})); err != nil {
		t.Fatal(err)
	}
}
