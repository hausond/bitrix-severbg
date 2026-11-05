package config

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/libs/go/deployrole"
)

func TestLoad_SSHDefaults(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	s := c.SSH
	if s.User != "admin" || s.Password != "" || s.KeyFile != "" || s.Port != 22 || s.DialTimeout != 5*time.Second ||
		s.CmdTimeout != 30*time.Second || s.Concurrency != 5 {
		t.Errorf("SSH по умолчанию: %+v", s)
	}
}

func TestLoad_SSHValues(t *testing.T) {
	c, err := Load(env(map[string]string{
		EnvSSHUser: "svc.pcadmin", EnvSSHPassword: "example-ssh-password", EnvSSHKeyFile: "/keys/pc-admin",
		EnvSSHPort: "2222", EnvSSHDialTimeout: "3s", EnvSSHCmdTimeout: "45s", EnvSSHConcurrency: "8",
	}))
	if err != nil {
		t.Fatal(err)
	}
	s := c.SSH
	if s.User != "svc.pcadmin" || s.Password.Reveal() != "example-ssh-password" || s.KeyFile != "/keys/pc-admin" ||
		s.Port != 2222 || s.DialTimeout != 3*time.Second || s.CmdTimeout != 45*time.Second || s.Concurrency != 8 {
		t.Errorf("SSH: %+v", s)
	}
}

func TestLoad_SSHErrors(t *testing.T) {
	const secret = "example-ssh-password"
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"плохой_пользователь", map[string]string{EnvSSHUser: "admin; rm"}, EnvSSHUser},
		{"порт_не_число", map[string]string{EnvSSHPort: "ssh"}, EnvSSHPort},
		{"порт_вне_диапазона", map[string]string{EnvSSHPort: "70000"}, EnvSSHPort},
		{"срок_соединения", map[string]string{EnvSSHDialTimeout: "быстро"}, EnvSSHDialTimeout},
		{"нулевой_срок_соединения", map[string]string{EnvSSHDialTimeout: "0s"}, EnvSSHDialTimeout},
		{"срок_команды", map[string]string{EnvSSHCmdTimeout: "-1s"}, EnvSSHCmdTimeout},
		{"параллельность_не_число", map[string]string{EnvSSHConcurrency: "много"}, EnvSSHConcurrency},
		{"параллельность_ноль", map[string]string{EnvSSHConcurrency: "0"}, EnvSSHConcurrency},
		{"параллельность_слишком_много", map[string]string{EnvSSHConcurrency: "500"}, EnvSSHConcurrency},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.env[EnvSSHPassword] = secret
			_, err := Load(env(tt.env))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ожидалась ошибка с %s: %v", tt.want, err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Error("пароль в тексте ошибки")
			}
		})
	}
}

func TestSecret_NeverPrinted(t *testing.T) {
	const value = "example-ssh-password"
	c, err := Load(env(map[string]string{EnvSSHPassword: value}))
	if err != nil {
		t.Fatal(err)
	}
	asJSON, _ := json.Marshal(c.SSH)
	var logBuf strings.Builder
	slog.New(slog.NewJSONHandler(&logBuf, nil)).Info("конфигурация", "ssh", c.SSH, "password", c.SSH.Password)
	outputs := map[string]string{
		"%v": fmt.Sprintf("%v", c), "%+v": fmt.Sprintf("%+v", c), "%#v": fmt.Sprintf("%#v", c.SSH),
		"%s": fmt.Sprintf("%s", c.SSH.Password), "json": string(asJSON), "slog": logBuf.String(),
	}
	for name, out := range outputs {
		if strings.Contains(out, value) {
			t.Errorf("пароль виден при выводе %s: %s", name, out)
		}
	}
	if c.SSH.Password.Reveal() != value {
		t.Error("Reveal должен отдавать значение для подключения")
	}
}

func TestLoad_AutoInstallKey(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil || c.AutoInstallKey {
		t.Fatalf("по умолчанию выключено: %v %v", c.AutoInstallKey, err)
	}
	roleFile := filepath.Join(t.TempDir(), "deploy-role")
	if err := os.WriteFile(roleFile, []byte("reference\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Включена, но нет режима записи all или служебного ключа — сервис не стартует.
	for name, vars := range map[string]map[string]string{
		"без_режима_записи": {EnvAutoInstallKey: "true", EnvSSHKeyFile: "/keys/pc-admin"},
		"без_ключа":         {EnvAutoInstallKey: "true", EnvWriteMode: "all", deployrole.EnvFile: roleFile},
		"не_булево":         {EnvAutoInstallKey: "да"},
	} {
		_, err := Load(env(vars))
		if err == nil || !strings.Contains(err.Error(), EnvAutoInstallKey) {
			t.Errorf("%s: ожидалась ошибка с %s: %v", name, EnvAutoInstallKey, err)
		}
	}
	ok, err := Load(env(map[string]string{EnvAutoInstallKey: "true", EnvWriteMode: "all", EnvSSHKeyFile: "/keys/pc-admin",
		deployrole.EnvFile: roleFile}))
	if err != nil || !ok.AutoInstallKey {
		t.Errorf("все условия выполнены: %v %v", ok.AutoInstallKey, err)
	}
}
