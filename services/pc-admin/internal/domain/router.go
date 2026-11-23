package domain

import (
	"net/netip"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Пределы полей роутера (контракт api/pc-admin.v1.yaml, шаг 10.18a).
const (
	MaxRouterNameLen = 120
	MaxRouterUserLen = 64
	// MinRouterPasswordLen — пароль короче не сохраняется и считается «заглушкой»: роутер без пароля не опрашивается.
	MinRouterPasswordLen = 4
	// DefaultRouterPort — порт SSH, если не указан.
	DefaultRouterPort = 22
	// ImportRouterPort — порт SSH роутеров при импорте файла: порт из колонки «ip» (там порт Winbox) отбрасывается.
	ImportRouterPort = 52122
	// MaxRouterBatch — сколько роутеров принимает одна пачка проверок.
	MaxRouterBatch = 50
	// MaxRouterImportRows и MaxRouterImportBytes — пределы файла импорта роутеров.
	MaxRouterImportRows  = 500
	MaxRouterImportBytes = 256 << 10
)

// Состояния роутера (поле state).
const (
	RouterUnchecked   = "unchecked"
	RouterOK          = "ok"
	RouterUnreachable = "unreachable"
	RouterPaused      = "paused"
	RouterNoPass      = "no_password"
)

// Причины паузы (paused_reason): роутер с паузой не опрашивается.
const (
	RouterPauseAuthFailed      = "auth_failed"
	RouterPauseHostKeyMismatch = "host_key_mismatch"
)

// Коды ошибки проверки (last_error_code).
const (
	RouterErrTimeout         = "timeout"
	RouterErrRefused         = "refused"
	RouterErrHandshake       = "handshake"
	RouterErrAuthFailed      = "auth_failed"
	RouterErrHostKeyMismatch = "host_key_mismatch"
	RouterErrCommandFailed   = "command_failed"
	RouterErrOutputTooLarge  = "output_too_large"
	RouterErrNoKey           = "secrets_unavailable"
)

// Действия аудита роутеров. В записи — только id роутера (в поле machine_id) и код результата: без адреса,
// названия, логина и пароля.
const (
	ActionRouterCreate        = "router_create"
	ActionRouterUpdate        = "router_update"
	ActionRouterDelete        = "router_delete"
	ActionRouterImport        = "router_import"
	ActionRouterCredentials   = "router_credentials_set"
	ActionRouterHostKeyAccept = "router_host_key_accept"
	ActionRouterHostKeyPinned = "router_host_key_pinned"
	ActionRouterCheck         = "router_check"
	ActionRouterCheckBulk     = "router_check_bulk"
)

// Эндпоинты, меняющие данные роутеров (имя в метриках и отпечатке запроса).
const (
	OpCreateRouter         Operation = "createRouter"
	OpImportRouters        Operation = "importRouters"
	OpUpdateRouter         Operation = "updateRouter"
	OpDeleteRouter         Operation = "deleteRouter"
	OpPutRouterCredentials Operation = "putRouterCredentials"
	OpCheckRouter          Operation = "checkRouter"
	OpCheckRoutersBatch    Operation = "checkRoutersBatch"
	OpAcceptRouterHostKey  Operation = "acceptRouterHostKey"
)

// Router — роутер MikroTik реестра. Пароля в структуре нет: он лежит в базе шифрованным и читается отдельным
// вызовом в момент SSH-входа (PasswordSet только сообщает, что пароль задан).
type Router struct {
	ID       string
	Name     string
	Host     string
	Port     int
	Username string
	// PasswordSet — пароль задан (шифрованное значение есть в базе).
	PasswordSet          bool
	CredentialsUpdatedAt *time.Time
	LegacySSH            bool
	// ReadOnly — запись на роутер запрещена (по умолчанию да): сервис ничего на нём не меняет (шаг 10.19b).
	ReadOnly bool
	// Access — доступ по ключу, если он установлен (шаг 10.19c); nil — вход по паролю из реестра.
	Access *RouterAccess

	State        string
	PausedReason string
	// HostKeyFingerprint — запомненный отпечаток ключа хоста (TOFU); HostKeyPending — предъявленный при
	// несовпадении и ожидающий принятия.
	HostKeyFingerprint string
	HostKeyPending     string

	LastAttemptAt   *time.Time
	LastOKAt        *time.Time
	LastErrorCode   string
	LastErrorDetail string

	Identity      string
	BoardName     string
	Model         string
	ROSVersion    string
	UptimeSeconds *int64

	// Итоги сбора устройств (шаг 10.18b): размеры снимка, лежащего в базе, и последний прогон. Устройства считаются
	// без собственных интерфейсов роутера.
	ClientsCount       int
	ActiveClientsCount int
	NeighborsCount     int
	LastCollectedAt    *time.Time
	CollectResult      string

	// Опрос по расписанию (шаг 10.18c). PollEnabled по умолчанию false; остальное заполняет планировщик.
	PollEnabled   bool
	LastPolledAt  *time.Time
	NextDueAt     *time.Time
	PollErrorCode string

	CreatedAt time.Time
	UpdatedAt time.Time
}

// RouterPatch — изменяемые поля роутера; nil — поле не менялось.
type RouterPatch struct {
	Name      *string
	Host      *string
	Port      *int
	LegacySSH *bool
	ReadOnly  *bool
	// PollEnabled — включить или выключить опрос по расписанию; в таблицу routers не пишется (расписание хранится отдельно).
	PollEnabled *bool
}

// IsEmpty — в запросе нет ни одного поля.
func (p RouterPatch) IsEmpty() bool {
	return p.Name == nil && p.Host == nil && p.Port == nil && p.LegacySSH == nil && p.ReadOnly == nil && p.PollEnabled == nil
}

// OnlyPollEnabled — в правке задан только переключатель опроса.
func (p RouterPatch) OnlyPollEnabled() bool {
	return p.PollEnabled != nil && p.Name == nil && p.Host == nil && p.Port == nil && p.LegacySSH == nil && p.ReadOnly == nil
}

// RouterSpec — поля нового роутера после проверки.
type RouterSpec struct {
	Name     string
	Host     string
	Port     int
	Username string
	// Password — открытый пароль из запроса; пустой — не задан. Применимость (длина) проверяет UsablePassword.
	Password Secret
}

// UsablePassword — пароль годится для сохранения и входа: не короче MinRouterPasswordLen символов. Пустой и «заглушка»
// из одного-трёх символов — нет: такой роутер не опрашивается никогда.
func UsablePassword(p Secret) bool {
	return utf8.RuneCountInString(p.Reveal()) >= MinRouterPasswordLen
}

var routerUserRe = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,64}$`)

// CheckRouterName проверяет название объекта: непустое, до MaxRouterNameLen символов, без управляющих.
func CheckRouterName(field, name string) error {
	return checkText(field, name, MaxRouterNameLen, true)
}

// CheckRouterUser проверяет логин на роутере.
func CheckRouterUser(field, user string) error {
	if !routerUserRe.MatchString(user) {
		return &FieldError{Field: field, Reason: "ожидается логин: латинские буквы, цифры, «_», «.», «@», «-», до 64 символов"}
	}
	return nil
}

// CheckRouterPort проверяет порт SSH.
func CheckRouterPort(field string, port int) error {
	if port < 1 || port > 65535 {
		return &FieldError{Field: field, Reason: "ожидается порт 1–65535"}
	}
	return nil
}

// NormalizeRouterHost проверяет адрес роутера и приводит к каноническому виду: только IPv4 в десятичной записи; не
// 0.0.0.0/8, не link-local (в том числе 169.254.169.254), не multicast и не широковещательный. Приватные адреса и
// loopback допускаются (loopback нужен проверкам на поддельном SSH-сервере; в боевом реестре его нет). Имена хостов отклоняются. Значение в ошибку не попадает.
func NormalizeRouterHost(field, s string) (string, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil || !addr.Is4() {
		return "", &FieldError{Field: field, Reason: "ожидается адрес IPv4 в десятичной записи"}
	}
	b := addr.As4()
	switch {
	case addr.IsUnspecified(), addr.IsLinkLocalUnicast(), addr.IsMulticast(),
		addr == netip.AddrFrom4([4]byte{255, 255, 255, 255}), b[0] == 0:
		return "", &FieldError{Field: field, Reason: "адрес не годится для роутера"}
	}
	return addr.String(), nil
}

// ParseHostPort разбирает значение «host:port» или «host»; порт по умолчанию — DefaultRouterPort. Возвращает
// канонический адрес и порт.
func ParseHostPort(field, s string) (string, int, error) {
	s = strings.TrimSpace(s)
	host, portStr, hasPort := strings.Cut(s, ":")
	port := DefaultRouterPort
	if hasPort {
		n, ok := atoiStrict(strings.TrimSpace(portStr))
		if !ok {
			return "", 0, &FieldError{Field: "port", Reason: "ожидается число 1–65535"}
		}
		port = n
		if err := CheckRouterPort("port", port); err != nil {
			return "", 0, err
		}
	}
	h, err := NormalizeRouterHost(field, host)
	if err != nil {
		return "", 0, err
	}
	return h, port, nil
}

// atoiStrict разбирает неотрицательное десятичное число до 6 цифр без знака и пробелов.
func atoiStrict(s string) (int, bool) {
	if s == "" || len(s) > 6 {
		return 0, false
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, true
}

// NewRouterSpec проверяет поля нового роутера. Логин пустой — defaultUser; порт 0 — DefaultRouterPort.
func NewRouterSpec(name, host string, port int, username, defaultUser string, pw Secret) (RouterSpec, error) {
	if err := CheckRouterName("name", name); err != nil {
		return RouterSpec{}, err
	}
	h, err := NormalizeRouterHost("host", host)
	if err != nil {
		return RouterSpec{}, err
	}
	if port == 0 {
		port = DefaultRouterPort
	}
	if err := CheckRouterPort("port", port); err != nil {
		return RouterSpec{}, err
	}
	if strings.TrimSpace(username) == "" {
		username = defaultUser
	}
	if err := CheckRouterUser("username", username); err != nil {
		return RouterSpec{}, err
	}
	if err := CheckPassword("password", pw.Reveal()); err != nil {
		return RouterSpec{}, err
	}
	return RouterSpec{Name: strings.TrimSpace(name), Host: h, Port: port, Username: username, Password: pw}, nil
}

// NormalizeRouterPatch проверяет присланные поля и приводит их к виду для базы.
func NormalizeRouterPatch(p RouterPatch) (RouterPatch, error) {
	if p.IsEmpty() {
		return RouterPatch{}, &FieldError{Field: "body", Reason: "нет ни одного поля для изменения"}
	}
	out := RouterPatch{LegacySSH: p.LegacySSH, ReadOnly: p.ReadOnly, PollEnabled: p.PollEnabled}
	if p.Name != nil {
		if err := CheckRouterName("name", *p.Name); err != nil {
			return RouterPatch{}, err
		}
		v := strings.TrimSpace(*p.Name)
		out.Name = &v
	}
	if p.Host != nil {
		v, err := NormalizeRouterHost("host", *p.Host)
		if err != nil {
			return RouterPatch{}, err
		}
		out.Host = &v
	}
	if p.Port != nil {
		if err := CheckRouterPort("port", *p.Port); err != nil {
			return RouterPatch{}, err
		}
		v := *p.Port
		out.Port = &v
	}
	return out, nil
}

// CheckFingerprint проверяет отпечаток ключа хоста в виде «SHA256:<43 символа base64>».
func CheckFingerprint(field, fp string) error {
	if !fingerprintRe.MatchString(fp) {
		return &FieldError{Field: field, Reason: "ожидается отпечаток вида SHA256:…"}
	}
	return nil
}

var fingerprintRe = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

// RouterCheckOutcome — итог проверки связи для записи в базу.
type RouterCheckOutcome struct {
	// OK — проверка удалась (вход выполнен, identity и resource прочитаны).
	OK bool
	// ErrorCode — код ошибки (RouterErr*) при OK == false.
	ErrorCode   string
	ErrorDetail string
	// Authenticated — вход на роутер выполнен (даже если команды потом не удались): по нему запоминается отпечаток.
	Authenticated bool
	// Fingerprint — отпечаток ключа, который предъявил роутер.
	Fingerprint string

	Identity      string
	BoardName     string
	Model         string
	ROSVersion    string
	UptimeSeconds *int64
}

// RouterImportRow — строка CSV импорта роутеров, прошедшая проверку.
type RouterImportRow struct {
	Line     int
	Name     string
	Host     string
	Port     int
	Username string
	// Password — пароль из файла (пусто — колонки нет или ячейка пустая).
	Password Secret
}

// RouterImportIssue — строка CSV с ошибкой. Reason — без содержимого строки.
type RouterImportIssue struct {
	Line   int
	Code   string
	Reason string
}

// Коды ошибок строки импорта.
const (
	ImportBadCSV         = "bad_csv"
	ImportNameRequired   = "name_required"
	ImportNameInvalid    = "name_invalid"
	ImportHostRequired   = "host_required"
	ImportHostInvalid    = "host_invalid"
	ImportPortInvalid    = "port_invalid"
	ImportUserInvalid    = "username_invalid"
	ImportPassBad        = "password_invalid"
	ImportDuplicateInCSV = "duplicate_in_file"
)

// RouterImportOutcome — итог записи импорта.
type RouterImportOutcome struct {
	Created int
	Updated int
	Skipped int
	// Failed — строки, которые не удалось применить (например, нет ключа шифрования для пароля).
	Issues []RouterImportIssue
}
