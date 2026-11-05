package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"
)

// Пределы разбора ответа system_status: ответ машины — чужие данные, им нельзя
// доверять (размер, число элементов, длина строк).
const (
	maxStatusText   = 200
	maxStatusDisks  = 64
	maxStatusAdapts = 64
	maxStatusIPs    = 32
)

// ErrBadStatus — ответ system_status не разобран или не прошёл проверку.
var ErrBadStatus = errors.New("ответ system_status не разобран")

// SystemStatus — характеристики и состояние машины из команды каталога
// system_status. Формат JSON совпадает со схемой SystemInfo контракта: в базе
// хранится он же. Вошедшие пользователи, процессы, файлы и переменные окружения
// не собираются.
type SystemStatus struct {
	Hostname string `json:"hostname"`
	OS       struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Build   string `json:"build"`
	} `json:"os"`
	Hardware struct {
		Manufacturer string `json:"manufacturer"`
		Model        string `json:"model"`
		BIOSSerial   string `json:"bios_serial"`
	} `json:"hardware"`
	CPU struct {
		Model       string `json:"model"`
		Cores       int    `json:"cores"`
		Threads     int    `json:"threads"`
		LoadPercent *int   `json:"load_percent"`
	} `json:"cpu"`
	Memory struct {
		TotalMB int64 `json:"total_mb"`
		FreeMB  int64 `json:"free_mb"`
	} `json:"memory"`
	Disks         []DiskStatus    `json:"disks"`
	BootTime      time.Time       `json:"boot_time"`
	UptimeSeconds int64           `json:"uptime_seconds"`
	Network       []AdapterStatus `json:"network"`
}

// DiskStatus — логический диск типа «локальный».
type DiskStatus struct {
	Letter    string  `json:"letter"`
	Label     *string `json:"label,omitempty"`
	SizeBytes int64   `json:"size_bytes"`
	FreeBytes int64   `json:"free_bytes"`
}

// AdapterStatus — включённый сетевой адаптер с IPv4.
type AdapterStatus struct {
	IPv4 []string `json:"ipv4"`
	MAC  string   `json:"mac"`
}

// ParseSystemStatus разбирает вывод скрипта system_status: JSON в одной строке
// (возможны BOM и предшествующие строки — берётся последняя непустая). Неизвестные
// поля отбрасываются, поэтому в базу попадает только белый список полей.
func ParseSystemStatus(out []byte) (SystemStatus, error) {
	line := lastLine(out)
	if len(line) == 0 {
		return SystemStatus{}, fmt.Errorf("%w: пустой вывод", ErrBadStatus)
	}
	var st SystemStatus
	if err := json.Unmarshal(line, &st); err != nil {
		// Текст ошибки разбора может содержать кусок вывода машины — наружу не отдаём.
		return SystemStatus{}, fmt.Errorf("%w: не JSON", ErrBadStatus)
	}
	if err := st.normalize(); err != nil {
		return SystemStatus{}, err
	}
	return st, nil
}

func lastLine(out []byte) []byte {
	out = bytes.TrimPrefix(bytes.TrimSpace(out), []byte("\xef\xbb\xbf"))
	lines := bytes.Split(out, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if l := bytes.TrimSpace(lines[i]); len(l) > 0 {
			return l
		}
	}
	return nil
}

// normalize проверяет значения и обрезает текст: строки — до maxStatusText символов
// без управляющих, списки — до пределов, числа — неотрицательные.
func (s *SystemStatus) normalize() error {
	if strings.TrimSpace(s.Hostname) == "" {
		return fmt.Errorf("%w: нет имени компьютера", ErrBadStatus)
	}
	for _, p := range []*string{&s.Hostname, &s.OS.Name, &s.OS.Version, &s.OS.Build, &s.Hardware.Manufacturer,
		&s.Hardware.Model, &s.Hardware.BIOSSerial, &s.CPU.Model} {
		*p = cleanText(*p)
	}
	if s.CPU.Cores < 0 || s.CPU.Threads < 0 || s.Memory.TotalMB < 0 || s.Memory.FreeMB < 0 || s.UptimeSeconds < 0 {
		return fmt.Errorf("%w: отрицательное число", ErrBadStatus)
	}
	if l := s.CPU.LoadPercent; l != nil && (*l < 0 || *l > 100) {
		return fmt.Errorf("%w: загрузка процессора вне 0–100", ErrBadStatus)
	}
	if len(s.Disks) > maxStatusDisks || len(s.Network) > maxStatusAdapts {
		return fmt.Errorf("%w: слишком много элементов", ErrBadStatus)
	}
	if s.Disks == nil {
		s.Disks = []DiskStatus{}
	}
	for i := range s.Disks {
		d := &s.Disks[i]
		d.Letter = cleanText(d.Letter)
		if d.Letter == "" || d.SizeBytes < 0 || d.FreeBytes < 0 {
			return fmt.Errorf("%w: диск", ErrBadStatus)
		}
		if d.Label != nil {
			if l := cleanText(*d.Label); l != "" {
				d.Label = &l
			} else {
				d.Label = nil
			}
		}
	}
	return s.normalizeNetwork()
}

func (s *SystemStatus) normalizeNetwork() error {
	if s.Network == nil {
		s.Network = []AdapterStatus{}
	}
	for i := range s.Network {
		a := &s.Network[i]
		if len(a.IPv4) > maxStatusIPs {
			return fmt.Errorf("%w: слишком много адресов", ErrBadStatus)
		}
		ips := make([]string, 0, len(a.IPv4))
		for _, raw := range a.IPv4 {
			ip, err := netip.ParseAddr(strings.TrimSpace(raw))
			if err != nil || !ip.Is4() {
				return fmt.Errorf("%w: адрес", ErrBadStatus)
			}
			ips = append(ips, ip.String())
		}
		a.IPv4, a.MAC = ips, cleanText(a.MAC)
	}
	return nil
}

// cleanText обрезает пробелы, убирает управляющие символы и режет до maxStatusText рун.
func cleanText(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if utf8.RuneCountInString(s) > maxStatusText {
		s = string([]rune(s)[:maxStatusText])
	}
	return s
}

// Коды причин, по которым опрос не удался (поле error_code снимка). Значения
// совпадают с кодами пакета sshx и со схемой MachineStatus контракта.
const (
	StatusErrUnreachable    = "ssh_unreachable"
	StatusErrAuthFailed     = "ssh_auth_failed"
	StatusErrHostKey        = "host_key_mismatch"
	StatusErrTimeout        = "command_timeout"
	StatusErrScriptFailed   = "script_failed"
	StatusErrOutputTooLarge = "output_too_large"
	StatusErrBadOutput      = "bad_output"
)

// MachineStatus — последний снимок состояния машины. Online true — подключились и
// скрипт вернул разбираемый ответ. При Online false в базе остаются характеристики
// с последнего удачного опроса: при записи снимка System nil их не меняет.
type MachineStatus struct {
	MachineID   string
	CollectedAt time.Time
	Online      bool
	ErrorCode   string
	// System — характеристики; nil — их ещё ни разу не получали.
	System *SystemStatus
}
