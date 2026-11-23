package config

import (
	"strings"
	"testing"
	"time"
)

func maintEnv(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLoadRouterMaint_DefaultsAreSafe(t *testing.T) {
	m, err := LoadRouterMaint(maintEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	if m.BackupInterval != 0 || m.BackupKeep != 4 || m.BackupMaxBytes != 16777216 || m.RebootWait != 5*time.Minute || m.UpdateWait != 15*time.Minute ||
		m.RebootCooldown != 10*time.Minute || !m.Lock || m.UpdateMinFree != 30<<20 {
		t.Fatalf("значения по умолчанию: %+v", m)
	}
	if err := m.Validate(true); err != nil {
		t.Fatal(err)
	}
}

func TestLoadRouterMaint_CustomAndErrors(t *testing.T) {
	m, err := LoadRouterMaint(maintEnv(map[string]string{EnvRouterBackupInterval: "168h", EnvRouterBackupKeep: "6", EnvRouterRebootWait: "10m",
		EnvRouterUpdateWait: "30m", EnvRouterRebootCooldown: "1h", EnvRouterBackupMaxBytes: "33554432", EnvRouterUpdateMinFree: "52428800"}))
	if err != nil || m.BackupInterval != 7*24*time.Hour || m.BackupKeep != 6 || m.RebootWait != 10*time.Minute {
		t.Fatalf("%+v %v", m, err)
	}
	if err := m.Validate(true); err != nil {
		t.Fatal(err)
	}
	bad := map[string]string{
		EnvRouterBackupInterval:  "5m",
		EnvRouterBackupKeep:      "0",
		EnvRouterBackupMaxBytes:  "100",
		EnvRouterRebootWait:      "10s",
		EnvRouterUpdateWait:      "2m",
		EnvRouterRebootCooldown:  "1s",
		EnvRouterUpdateMinFree:   "5",
		EnvRouterMaintenanceLock: "false",
	}
	for k, v := range bad {
		mm, err := LoadRouterMaint(maintEnv(map[string]string{k: v}))
		if err == nil {
			err = mm.Validate(true)
		}
		if err == nil || !strings.Contains(err.Error(), k) || strings.Contains(err.Error(), v+"\n") {
			t.Errorf("%s=%s: ошибка = %v", k, v, err)
		}
	}
	// Замок можно отключить только вне эталона и боевого сервера.
	mm, _ := LoadRouterMaint(maintEnv(map[string]string{EnvRouterMaintenanceLock: "false"}))
	if err := mm.Validate(false); err != nil {
		t.Fatalf("dev: %v", err)
	}
	for _, k := range []string{EnvRouterBackupKeep, EnvRouterBackupMaxBytes, EnvRouterRebootWait, EnvRouterMaintenanceLock} {
		if _, err := LoadRouterMaint(maintEnv(map[string]string{k: "не число"})); err == nil {
			t.Errorf("%s: мусор принят", k)
		}
	}
}
