package domain

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const goodStatus = `{"hostname":"PC-01","os":{"name":"Windows 11 Pro","version":"10.0.26200","build":"26200"},` +
	`"hardware":{"manufacturer":"Example","model":"X","bios_serial":"SN1"},` +
	`"cpu":{"model":"CPU","cores":4,"threads":8,"load_percent":7},"memory":{"total_mb":16384,"free_mb":4096},` +
	`"disks":[{"letter":"C:","label":"System","size_bytes":1000,"free_bytes":400},{"letter":"D:","size_bytes":2000,"free_bytes":2000}],` +
	`"boot_time":"2026-11-01T08:00:00Z","uptime_seconds":3600,"network":[{"ipv4":["11.100.0.10"],"mac":"AA:BB:CC:DD:EE:01"}],` +
	`"unknown_field":"not-kept","logged_in_user":"Кто-то"}`

func TestParseSystemStatus_Good(t *testing.T) {
	// BOM и строки перед JSON (предупреждения PowerShell) допустимы: берётся последняя непустая строка.
	out := "\xef\xbb\xbfWARNING: x\r\n" + goodStatus + "\r\n\r\n"
	st, err := ParseSystemStatus([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if st.Hostname != "PC-01" || st.CPU.Cores != 4 || *st.CPU.LoadPercent != 7 || st.Memory.TotalMB != 16384 ||
		len(st.Disks) != 2 || st.Disks[0].Label == nil || st.Disks[1].Label != nil ||
		st.UptimeSeconds != 3600 || st.Network[0].IPv4[0] != "11.100.0.10" || st.BootTime.IsZero() {
		t.Errorf("разобрано: %+v", st)
	}
}

func TestParseSystemStatus_StoresOnlyWhitelistedFields(t *testing.T) {
	st, err := ParseSystemStatus([]byte(goodStatus))
	if err != nil {
		t.Fatal(err)
	}
	// Повторная сериализация — то, что попадает в базу: лишних полей (пользователи и т. п.) в ней нет.
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(b)
	for _, leak := range []string{"unknown_field", "logged_in_user", "Кто-то"} {
		if strings.Contains(raw, leak) {
			t.Errorf("в сохраняемом снимке есть %q", leak)
		}
	}
}

func TestParseSystemStatus_Bad(t *testing.T) {
	tests := map[string]string{
		"пусто":              "",
		"не_json":            "Access denied",
		"нет_hostname":       `{"hostname":""}`,
		"отрицательное":      `{"hostname":"A","memory":{"total_mb":-1}}`,
		"нагрузка_вне_0_100": `{"hostname":"A","cpu":{"load_percent":150}}`,
		"плохой_ip":          `{"hostname":"A","network":[{"ipv4":["not-an-ip"],"mac":"x"}]}`,
		"ipv6_вместо_ipv4":   `{"hostname":"A","network":[{"ipv4":["::1"],"mac":"x"}]}`,
		"диск_без_буквы":     `{"hostname":"A","disks":[{"letter":"","size_bytes":1,"free_bytes":1}]}`,
	}
	for name, out := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := ParseSystemStatus([]byte(out))
			if !errors.Is(err, ErrBadStatus) {
				t.Errorf("ожидалась ErrBadStatus: %v", err)
			}
			if out != "" && strings.Contains(err.Error(), out) {
				t.Error("в тексте ошибки есть вывод машины")
			}
		})
	}
}

func TestParseSystemStatus_Limits(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"hostname":"A","disks":[`)
	for i := 0; i < maxStatusDisks+1; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"letter":"C:","size_bytes":1,"free_bytes":1}`)
	}
	b.WriteString(`]}`)
	if _, err := ParseSystemStatus([]byte(b.String())); !errors.Is(err, ErrBadStatus) {
		t.Errorf("слишком много дисков: %v", err)
	}
	long := strings.Repeat("я", 500) + "\x01"
	st, err := ParseSystemStatus([]byte(`{"hostname":"` + long[:len(long)-1] + `\u0001"}`))
	if err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(st.Hostname)); n != maxStatusText || strings.ContainsRune(st.Hostname, 1) {
		t.Errorf("строка должна быть обрезана до %d рун без управляющих: %d", maxStatusText, n)
	}
}

func TestPollCodes(t *testing.T) {
	for _, c := range []string{"ssh_auth_failed", "host_key_mismatch"} {
		if !IsPauseCode(c) || IsUnreachableCode(c) {
			t.Errorf("%s: должна быть пауза, а не недоступность", c)
		}
	}
	for _, c := range []string{"ssh_unreachable", "command_timeout"} {
		if IsPauseCode(c) || !IsUnreachableCode(c) {
			t.Errorf("%s: должна быть недоступность, а не пауза", c)
		}
	}
	for _, c := range []string{"", "bad_output", "script_failed", "output_too_large", "canceled"} {
		if IsPauseCode(c) || IsUnreachableCode(c) {
			t.Errorf("%q не должен ни ставить паузу, ни считаться недоступностью", c)
		}
	}
	if PollStatus.Heavy() || !PollPorts.Heavy() || !PollSoftware.Heavy() || !PollFirewall.Heavy() {
		t.Error("тяжёлые виды: все, кроме состояния")
	}
	if len(PollKinds) != 4 || PollKinds[0] != PollStatus {
		t.Errorf("порядок видов: %v", PollKinds)
	}
}
