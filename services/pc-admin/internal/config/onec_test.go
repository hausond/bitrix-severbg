package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Выдуманные значения: тесты проверяют, что секреты не попадают в ошибки и текст конфигурации.
const (
	testSMBUser = "example-smb-user"
	testSMBPass = "example-smb-secret-77"
)

func onecEnv(extra map[string]string) map[string]string {
	m := map[string]string{
		EnvSMBUser: testSMBUser, EnvSMBPassword: testSMBPass,
		EnvOneCShareHost: "files.example.test", EnvOneCShareName: "share", EnvOneCSharePath: "Версии 1с",
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func loadOneC(env map[string]string) (OneC, error) {
	return LoadOneC(func(k string) string { return env[k] })
}

func TestOneC_NotConfigured(t *testing.T) {
	c, err := Load(func(k string) string { return map[string]string{}[k] })
	if err != nil {
		t.Fatal(err)
	}
	if c.OneC.Configured() {
		t.Error("без настроек функция должна быть выключена")
	}
	if c.OneC.CheckInterval != DefaultOneCCheckInterval || c.OneC.Timeout != DefaultSMBTimeout {
		t.Errorf("значения по умолчанию: %v %v", c.OneC.CheckInterval, c.OneC.Timeout)
	}
}

func TestOneC_Defaults(t *testing.T) {
	o, err := loadOneC(onecEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !o.Configured() || o.CheckInterval != time.Hour || o.Timeout != 20*time.Second {
		t.Errorf("%+v", o)
	}
	if o.SharePath != "Версии 1с" {
		t.Errorf("кириллица и пробел в пути: %q", o.SharePath)
	}
}

func TestOneC_CheckIntervalBounds(t *testing.T) {
	cases := map[string]bool{"0": true, "5m": true, "1h": true, "24h": true, "4m59s": false, "1s": false, "-1h": false, "abc": false}
	for v, ok := range cases {
		_, err := loadOneC(onecEnv(map[string]string{EnvOneCCheckInterval: v}))
		if (err == nil) != ok {
			t.Errorf("%s: ошибка = %v, ожидалась успешная загрузка = %v", v, err, ok)
		}
		if err != nil && !strings.Contains(err.Error(), EnvOneCCheckInterval) {
			t.Errorf("%s: ошибка не называет параметр: %v", v, err)
		}
	}
	o, err := loadOneC(onecEnv(map[string]string{EnvOneCCheckInterval: "0"}))
	if err != nil || o.CheckInterval != 0 {
		t.Errorf("0 — автопроверка выключена: %+v %v", o, err)
	}
}

func TestOneC_Timeout(t *testing.T) {
	if _, err := loadOneC(onecEnv(map[string]string{EnvSMBTimeout: "0s"})); err == nil || !strings.Contains(err.Error(), EnvSMBTimeout) {
		t.Errorf("нулевой срок: %v", err)
	}
	o, err := loadOneC(onecEnv(map[string]string{EnvSMBTimeout: "45s"}))
	if err != nil || o.Timeout != 45*time.Second {
		t.Errorf("%+v %v", o, err)
	}
}

func TestOneC_PartialIsStartupError(t *testing.T) {
	for _, drop := range []string{EnvSMBUser, EnvSMBPassword, EnvOneCShareHost, EnvOneCShareName, EnvOneCSharePath} {
		env := onecEnv(nil)
		delete(env, drop)
		_, err := Load(func(k string) string { return env[k] })
		if err == nil || !strings.Contains(err.Error(), drop) {
			t.Errorf("без %s: ошибка должна называть параметр, получено %v", drop, err)
		}
	}
}

func TestOneC_BadValuesNameTheParameter(t *testing.T) {
	cases := map[string]string{
		EnvOneCShareHost: `files\share`, EnvOneCShareName: "a/b", EnvOneCSharePath: "a/../b",
		EnvSMBUser: `DOM\user`, EnvSMBDomain: "dom/ain",
	}
	for k, v := range cases {
		_, err := Load(func(key string) string { return onecEnv(map[string]string{k: v})[key] })
		if err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("%s=%q: %v", k, v, err)
		}
	}
}

func TestOneC_PathNormalization(t *testing.T) {
	for in, want := range map[string]string{
		`Версии 1с`: "Версии 1с", `/Версии 1с/`: "Версии 1с", `Папка\Версии 1с`: "Папка/Версии 1с", `  Версии 1с  `: "Версии 1с",
	} {
		o, err := loadOneC(onecEnv(map[string]string{EnvOneCSharePath: in}))
		if err != nil || o.SharePath != want {
			t.Errorf("%q → %q, %v", in, o.SharePath, err)
		}
	}
}

func TestOneC_SecretNeverPrinted(t *testing.T) {
	o, err := loadOneC(onecEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{fmt.Sprintf("%v", o), fmt.Sprintf("%+v", o), fmt.Sprintf("%#v", o)} {
		if strings.Contains(s, testSMBPass) || strings.Contains(s, testSMBUser) {
			t.Errorf("учётные данные обменки попали в текст: %s", s)
		}
	}
	// Ошибки конфигурации значения не содержат.
	_, err = loadOneC(onecEnv(map[string]string{EnvOneCCheckInterval: "bad"}))
	if err == nil || strings.Contains(err.Error(), testSMBPass) || strings.Contains(err.Error(), testSMBUser) {
		t.Errorf("ошибка: %v", err)
	}
}

// Кириллица и пробел в значении: .env читает значение целиком; кавычки по краям снимаются.
func TestOneC_DotEnvCyrillicWithSpace(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, ".env")
	body := "PC_ADMIN_SMB_USER=" + testSMBUser + "\nPC_ADMIN_SMB_PASSWORD=" + testSMBPass + "\n" +
		"PC_ADMIN_1C_SHARE_HOST=files.example.test\nPC_ADMIN_1C_SHARE_NAME=share\n" +
		"PC_ADMIN_1C_SHARE_PATH=\"Версии 1с\"\n"
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{EnvSMBUser, EnvSMBPassword, EnvOneCShareHost, EnvOneCShareName, EnvOneCSharePath} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	if err := LoadDotEnv(file); err != nil {
		t.Fatal(err)
	}
	o, err := LoadOneC(os.Getenv)
	if err != nil || o.SharePath != "Версии 1с" || !o.Configured() {
		t.Fatalf("%+v %v", o, err)
	}
}

func TestOneCUpdate_AllowServerOS(t *testing.T) {
	c, err := loadOneC(onecEnv(nil))
	if err != nil || c.Update.AllowServerOS {
		t.Fatalf("по умолчанию выключено: %v %v", c.Update.AllowServerOS, err)
	}
	for v, want := range map[string]bool{"true": true, "1": true, "false": false} {
		c, err := loadOneC(onecEnv(map[string]string{EnvOneCAllowServerOS: v}))
		if err != nil || c.Update.AllowServerOS != want {
			t.Errorf("%s: %v %v", v, c.Update.AllowServerOS, err)
		}
	}
	if _, err := loadOneC(onecEnv(map[string]string{EnvOneCAllowServerOS: "maybe"})); err == nil || !strings.Contains(err.Error(), EnvOneCAllowServerOS) ||
		strings.Contains(err.Error(), "maybe") {
		t.Errorf("неверное значение — ошибка с именем параметра без значения: %v", err)
	}
}

func TestOneCUpdate_BasesSettings(t *testing.T) {
	c, err := loadOneC(onecEnv(nil))
	if err != nil || c.Update.BasesConcurrency != DefaultOneCBasesConcurrency || c.Update.CommonListPath == "" {
		t.Fatalf("по умолчанию: %+v %v", c.Update, err)
	}
	c, err = loadOneC(onecEnv(map[string]string{EnvOneCBasesApplyConcurrency: "7", EnvOneCCommonListPath: `D:\1c\bases.v8i`}))
	if err != nil || c.Update.BasesConcurrency != 7 || c.Update.CommonListPath != `D:\1c\bases.v8i` {
		t.Fatalf("свои значения: %+v %v", c.Update, err)
	}
	for _, bad := range []map[string]string{
		{EnvOneCBasesApplyConcurrency: "0"}, {EnvOneCBasesApplyConcurrency: "21"}, {EnvOneCBasesApplyConcurrency: "abc"},
		{EnvOneCCommonListPath: "relative-list.v8i"}, {EnvOneCCommonListPath: `C:\a;b\x.v8i`}, {EnvOneCCommonListPath: `C:\a\..\x.v8i`},
	} {
		_, err := loadOneC(onecEnv(bad))
		if err == nil {
			t.Errorf("значение принято: %v", bad)
			continue
		}
		for _, v := range bad {
			if len(v) > 3 && strings.Contains(err.Error(), v) {
				t.Errorf("значение в тексте ошибки: %v", err)
			}
		}
	}
}
