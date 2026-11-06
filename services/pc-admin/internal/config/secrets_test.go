package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad_SecretKey(t *testing.T) {
	good := base64.StdEncoding.EncodeToString(make([]byte, 32))

	c, err := Load(env(nil))
	if err != nil || c.Secrets != nil {
		t.Fatalf("без ключа: %v, Secrets=%v", err, c.Secrets)
	}

	c, err = Load(env(map[string]string{EnvSecretKey: good}))
	if err != nil || c.Secrets == nil {
		t.Fatalf("ключ из окружения: %v", err)
	}

	file := filepath.Join(t.TempDir(), "secret_key")
	if err := os.WriteFile(file, []byte(good+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = Load(env(map[string]string{EnvSecretKeyFile: file}))
	if err != nil || c.Secrets == nil {
		t.Fatalf("ключ из файла: %v", err)
	}
	sealed, _ := c.Secrets.Seal("x")
	c2, _ := Load(env(map[string]string{EnvSecretKey: good}))
	if got, err := c2.Secrets.Open(sealed); err != nil || got != "x" {
		t.Errorf("ключ из файла и из окружения должны совпадать: %v", err)
	}
}

func TestLoad_SecretKeyErrors(t *testing.T) {
	good := base64.StdEncoding.EncodeToString(make([]byte, 32))
	file := filepath.Join(t.TempDir(), "secret_key")
	_ = os.WriteFile(file, []byte(good), 0o600)
	cases := map[string]map[string]string{
		"оба параметра": {EnvSecretKey: good, EnvSecretKeyFile: file},
		"не base64":     {EnvSecretKey: "###example-not-a-key###"},
		"короткий":      {EnvSecretKey: base64.StdEncoding.EncodeToString(make([]byte, 8))},
		"нет файла":     {EnvSecretKeyFile: filepath.Join(t.TempDir(), "нет")},
	}
	for name, vars := range cases {
		_, err := Load(env(vars))
		if err == nil {
			t.Errorf("%s: ошибки нет", name)
			continue
		}
		if !strings.Contains(err.Error(), "PC_ADMIN_SECRET_KEY") {
			t.Errorf("%s: ошибка не называет параметр: %v", name, err)
		}
		for _, v := range vars {
			if strings.Contains(err.Error(), v) {
				t.Errorf("%s: значение в тексте ошибки", name)
			}
		}
	}
}
