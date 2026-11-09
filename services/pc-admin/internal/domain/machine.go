package domain

import (
	"fmt"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"
)

// Пределы полей машины (контракт api/pc-admin.v1.yaml).
const (
	MaxNameLen     = 100
	MaxGroupLen    = 100
	MaxAssigneeLen = 200
	// MaxPasswordLen — предел пароля машины для входа по SSH.
	MaxPasswordLen = 128
)

// FieldError — поле запроса не прошло проверку (400 validation_failed). Значение
// поля в текст не попадает: ответственный — ФИО, то есть ПДн.
type FieldError struct{ Field, Reason string }

func (e *FieldError) Error() string { return e.Field + ": " + e.Reason }

// Machine — машина реестра. Group, Assignee, Online и LastSeenAt необязательны:
// nil — значение не задано (в API — null).
type Machine struct {
	ID         string
	Name       string
	IP         string
	Group      *string
	Assignee   *string
	ReadOnly   bool
	Online     *bool
	LastSeenAt *time.Time
	// SSHKeyInstalled — служебный ключ сервиса установлен и проверен: вход по ключу,
	// иначе по паролю машины, а нет его — по эталонному паролю из окружения.
	SSHKeyInstalled bool
	// SSHHostKeySHA256 — запомненный отпечаток ключа хоста («SHA256:…»); пусто — не запомнен.
	SSHHostKeySHA256 string
	// SSHPassword — свой пароль машины для входа по SSH; пусто — эталонный пароль из окружения.
	// Секрет: не выводится в JSON и журнал (тип Secret).
	SSHPassword Secret
	// LastErrorCode — причина последнего неудачного опроса; nil — не опрашивали или опрос удался.
	LastErrorCode *string
	// StatusAttemptedAt — когда состояние опрашивали в последний раз (удачно или нет); nil — не опрашивали.
	StatusAttemptedAt *time.Time
	// PollPausedReason — почему автоопрос машину не опрашивает (domain.Pause*); nil — не остановлен.
	PollPausedReason *string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// MachineSpec — поля новой машины после проверки.
type MachineSpec struct {
	Name     string
	IP       string
	Group    *string
	Assignee *string
	ReadOnly bool
	// Password — свой пароль машины; пусто — эталонный пароль из окружения.
	Password Secret
}

// MachinePatch — изменяемые поля; nil — поле не менялось. Пустая строка в Group и
// Assignee сбрасывает значение (в базе станет NULL); в Password — сбрасывает пароль
// машины: вход снова идёт эталонным паролем из окружения.
type MachinePatch struct {
	Name     *string
	IP       *string
	Group    *string
	Assignee *string
	ReadOnly *bool
	Password *Secret
}

// IsEmpty — в запросе нет ни одного поля.
func (p MachinePatch) IsEmpty() bool {
	return p.Name == nil && p.IP == nil && p.Group == nil && p.Assignee == nil && p.ReadOnly == nil && p.Password == nil
}

// CheckName проверяет имя машины: непустое, до MaxNameLen символов, без управляющих.
func CheckName(field, name string) error {
	return checkText(field, name, MaxNameLen, true)
}

func checkText(field, v string, maxLen int, required bool) error {
	switch {
	case !utf8.ValidString(v):
		return &FieldError{Field: field, Reason: "ожидается текст в UTF-8"}
	case required && strings.TrimSpace(v) == "":
		return &FieldError{Field: field, Reason: "обязательное поле"}
	case utf8.RuneCountInString(v) > maxLen:
		return &FieldError{Field: field, Reason: fmt.Sprintf("не длиннее %d символов", maxLen)}
	case strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return &FieldError{Field: field, Reason: "управляющие символы не допускаются"}
	}
	return nil
}

// NormalizeIP проверяет адрес машины и приводит его к каноническому виду: IPv4,
// не «0.0.0.0», не широковещательный и не многоадресный.
func NormalizeIP(field, s string) (string, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(s))
	switch {
	case err != nil || !addr.Is4():
		return "", &FieldError{Field: field, Reason: "ожидается адрес IPv4 в десятичной записи"}
	case addr.IsUnspecified() || addr.IsMulticast() || addr == netip.AddrFrom4([4]byte{255, 255, 255, 255}):
		return "", &FieldError{Field: field, Reason: "адрес не годится для машины"}
	}
	return addr.String(), nil
}

// CheckPassword проверяет пароль машины: до MaxPasswordLen символов, UTF-8, без
// управляющих. По краям не обрезается: пробелы могут быть частью пароля.
func CheckPassword(field, s string) error {
	switch {
	case !utf8.ValidString(s):
		return &FieldError{Field: field, Reason: "ожидается текст в UTF-8"}
	case utf8.RuneCountInString(s) > MaxPasswordLen:
		return &FieldError{Field: field, Reason: fmt.Sprintf("не длиннее %d символов", MaxPasswordLen)}
	case strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return &FieldError{Field: field, Reason: "управляющие символы не допускаются"}
	}
	return nil
}

// NewSpec проверяет поля новой машины и собирает MachineSpec. Группа и
// ответственный из пустой строки не создаются: пусто — значит не задано.
// Пароль пустой — эталонный пароль из окружения.
func NewSpec(name, ip string, group, assignee *string, readOnly bool, pw Secret) (MachineSpec, error) {
	if err := CheckName("name", name); err != nil {
		return MachineSpec{}, err
	}
	norm, err := NormalizeIP("ip", ip)
	if err != nil {
		return MachineSpec{}, err
	}
	spec := MachineSpec{Name: strings.TrimSpace(name), IP: norm, ReadOnly: readOnly, Password: pw}
	if err := CheckPassword("password", pw.Reveal()); err != nil {
		return MachineSpec{}, err
	}
	if spec.Group, err = optionalText("group", group, MaxGroupLen); err != nil {
		return MachineSpec{}, err
	}
	if spec.Assignee, err = optionalText("assignee", assignee, MaxAssigneeLen); err != nil {
		return MachineSpec{}, err
	}
	return spec, nil
}

// optionalText — необязательное поле: nil и пустая строка дают nil.
func optionalText(field string, v *string, maxLen int) (*string, error) {
	if v == nil || strings.TrimSpace(*v) == "" {
		return nil, nil
	}
	if err := checkText(field, *v, maxLen, false); err != nil {
		return nil, err
	}
	t := strings.TrimSpace(*v)
	return &t, nil
}

// NormalizePatch проверяет присланные поля и приводит их к виду для базы: имя и
// текстовые поля обрезаются по краям, IP канонизируется. Пустая строка в Group и
// Assignee остаётся пустой строкой — это команда сбросить значение.
func NormalizePatch(p MachinePatch) (MachinePatch, error) {
	if p.IsEmpty() {
		return MachinePatch{}, &FieldError{Field: "body", Reason: "нет ни одного поля для изменения"}
	}
	out := MachinePatch{ReadOnly: p.ReadOnly}
	if p.Name != nil {
		if err := CheckName("name", *p.Name); err != nil {
			return MachinePatch{}, err
		}
		v := strings.TrimSpace(*p.Name)
		out.Name = &v
	}
	if p.IP != nil {
		v, err := NormalizeIP("ip", *p.IP)
		if err != nil {
			return MachinePatch{}, err
		}
		out.IP = &v
	}
	var err error
	if out.Group, err = resettable("group", p.Group, MaxGroupLen); err != nil {
		return MachinePatch{}, err
	}
	if out.Assignee, err = resettable("assignee", p.Assignee, MaxAssigneeLen); err != nil {
		return MachinePatch{}, err
	}
	if out.Password, err = resettableSecret("password", p.Password); err != nil {
		return MachinePatch{}, err
	}
	return out, nil
}

func resettable(field string, v *string, maxLen int) (*string, error) {
	if v == nil {
		return nil, nil
	}
	if err := checkText(field, *v, maxLen, false); err != nil {
		return nil, err
	}
	t := strings.TrimSpace(*v)
	return &t, nil
}

// resettableSecret — сбрасываемое поле-секрет в патче: nil — не менялось, Empty — сброс.
func resettableSecret(field string, v *Secret) (*Secret, error) {
	if v == nil {
		return nil, nil
	}
	if err := CheckPassword(field, v.Reveal()); err != nil {
		return nil, err
	}
	return v, nil
}
