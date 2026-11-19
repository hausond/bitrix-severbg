package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Запись на роутеры MikroTik (шаг 10.19b/c). Каждое действие — узкая операция со строгой проверкой входных значений:
// произвольной команды и свободного comment нет. Значения, пришедшие от пользователя, проходят только через
// проверки этого файла и попадают на роутер лишь в виде IP-адреса, MAC, номера порта или имени из
// ограниченного алфавита.

// Действия аудита записи на роутеры. В записи — id роутера и итог; без адресов, MAC, имён и значений параметров.
const (
	ActionRouterDHCPLease  = "router_dhcp_lease"
	ActionRouterNATForward = "router_nat_forward"
	// ActionRouterNATList — чтение списка своих правил NAT (метка pcadmin:).
	ActionRouterNATList         = "router_nat_list"
	ActionRouterInstallAccess   = "router_install_access"
	ActionRouterInstallBulk     = "router_install_access_bulk"
	ActionRouterRestrictSSH     = "router_restrict_ssh"
	ActionRouterRestrictConfirm = "router_restrict_ssh_confirm"
	ActionRouterDisableServices = "router_disable_services"
	// ActionRouterClientComment — смена названия устройства (comment аренды DHCP) из списка устройств.
	ActionRouterClientComment = "router_client_comment"
)

// Эндпоинты записи на роутеры (имя в метриках и отпечатке запроса).
const (
	OpRouterDHCPLease       Operation = "routerDhcpLease"
	OpRouterNATForward      Operation = "routerNatForward"
	OpInstallRouterAccess   Operation = "installRouterAccess"
	OpInstallRoutersAccess  Operation = "installRoutersAccess"
	OpRestrictRouterSSH     Operation = "restrictRouterSsh"
	OpConfirmRouterSSH      Operation = "confirmRouterSsh"
	OpDisableRouterServices Operation = "disableRouterServices"
	OpRouterClientComment   Operation = "routerClientComment"
)

// Итоги записи (поле status ответа).
const (
	WriteApplied        = "applied"
	WriteAlreadyApplied = "already_applied"
	WriteDryRun         = "dry_run"
	// WritePending — действие выполнено, но ждёт подтверждения (restrict-ssh: таймер отката ещё идёт).
	WritePending = "pending_confirmation"
)

// Коды отказа до записи (проверка перед командой нашла несоответствие). Запись не выполнялась.
const (
	RefuseNotFound      = "not_found"
	RefuseConflict      = "conflict"
	RefuseNotOwned      = "not_owned"
	RefuseNotConfigured = "not_configured"
	RefuseSourceUnk     = "source_unknown"
	RefuseSourceNotIn   = "source_not_allowed"
	RefusePending       = "revert_pending"
	RefuseReverted      = "revert_happened"
	RefuseExists        = "already_installed"
)

// WriteRefusal — отказ записи: роутер отвечает, но состояние не позволяет выполнить действие. Запись не
// выполнялась. Detail — безопасное объяснение (без адресов и имён).
type WriteRefusal struct {
	Code   string
	Detail string
	// Audited — сервис уже записал этот отказ в аудит (отказ в ходе сеанса); без него запись делает слой HTTP.
	Audited bool
}

func (e *WriteRefusal) Error() string { return "запись отклонена: " + e.Code }

// ---- DHCP: аренды ----

// Виды действий над арендой DHCP.
const (
	LeaseMakeStatic = "make_static"
	LeaseAdd        = "add"
	LeaseDisable    = "disable"
	LeaseEnable     = "enable"
	LeaseDelete     = "delete"
)

var (
	routerObjIDRe = regexp.MustCompile(`^\*[0-9A-Fa-f]{1,8}$`)
	writeMACRe    = regexp.MustCompile(`^[0-9A-Fa-f]{2}([:-][0-9A-Fa-f]{2}){5}$`)
	routerNameRe  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)
)

// DHCPLeaseRequest — действие над арендой. Аренда задаётся парой «адрес + MAC» (номера объектов `*1A` не используются);
// имя DHCP-сервера нужно только для add.
type DHCPLeaseRequest struct {
	Action  string
	Address string
	MAC     string
	Server  string
	DryRun  bool
}

// Validate проверяет и нормализует запрос: MAC в верхнем регистре через «:», адрес — каноническая запись IPv4.
func (r DHCPLeaseRequest) Validate() (DHCPLeaseRequest, error) {
	switch r.Action {
	case LeaseMakeStatic, LeaseDisable, LeaseEnable, LeaseDelete:
		addr, err := CheckClientIPv4("address", r.Address)
		if err != nil {
			return r, err
		}
		mac, err := CheckMAC("mac_address", r.MAC)
		if err != nil {
			return r, err
		}
		if r.Server != "" {
			return r, &FieldError{Field: "action", Reason: "server задаётся только для add"}
		}
		r.Address, r.MAC = addr, mac
	case LeaseAdd:
		addr, err := CheckClientIPv4("address", r.Address)
		if err != nil {
			return r, err
		}
		mac, err := CheckMAC("mac_address", r.MAC)
		if err != nil {
			return r, err
		}
		if !routerNameRe.MatchString(r.Server) {
			return r, &FieldError{Field: "server", Reason: "ожидается имя DHCP-сервера: латинские буквы, цифры, «.», «_», «-», до 32 символов"}
		}
		r.Address, r.MAC = addr, mac
	default:
		return r, &FieldError{Field: "action", Reason: "ожидается make_static, add, disable, enable или delete"}
	}
	return r, nil
}

// CheckRouterObjectID проверяет внутренний номер объекта RouterOS («*1A»).
func CheckRouterObjectID(field, id string) error {
	if !routerObjIDRe.MatchString(id) {
		return &FieldError{Field: field, Reason: "ожидается номер объекта RouterOS вида *1A"}
	}
	return nil
}

var natLabelRe = regexp.MustCompile(`^pcadmin:[0-9a-f]{8}$`)

// CheckNATLabel проверяет метку правила, созданного сервисом («pcadmin:1a2b3c4d»).
func CheckNATLabel(field, s string) error {
	if !natLabelRe.MatchString(s) {
		return &FieldError{Field: field, Reason: "ожидается метка правила вида pcadmin:1a2b3c4d"}
	}
	return nil
}

// NATRule — правило dstnat с меткой сервиса (список для выбора действия в панели). Комментарии чужих правил не читаются.
type NATRule struct {
	Label       string
	Chain       string
	Action      string
	Protocol    string
	DstPort     string
	ToAddresses string
	ToPorts     string
	InInterface string
	Disabled    bool
}

// CheckClientIPv4 проверяет адрес клиента: обычный IPv4 (не нулевой, не loopback, не multicast, не широковещательный).
func CheckClientIPv4(field, s string) (string, error) {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() || a.IsUnspecified() || a.IsLoopback() || a.IsMulticast() || a == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
		return "", &FieldError{Field: field, Reason: "ожидается IPv4-адрес"}
	}
	return a.String(), nil
}

// CheckMAC проверяет MAC и приводит его к виду «AA:BB:CC:DD:EE:FF».
func CheckMAC(field, s string) (string, error) {
	if !writeMACRe.MatchString(s) {
		return "", &FieldError{Field: field, Reason: "ожидается MAC-адрес вида AA:BB:CC:DD:EE:FF"}
	}
	return strings.ToUpper(strings.ReplaceAll(s, "-", ":")), nil
}

// ---- NAT: проброс портов ----

// Виды действий над правилом проброса.
const (
	NATAdd     = "add"
	NATDisable = "disable"
	NATEnable  = "enable"
	NATDelete  = "delete"
)

// NATLabelPrefix — метка правил, созданных сервисом. Менять и удалять можно только правила с этой меткой.
const NATLabelPrefix = "pcadmin:"

// Пределы проброса портов.
const (
	// MaxNATPortRange — сколько портов может покрывать одно правило.
	MaxNATPortRange = 100
)

// protectedForwardPorts — порты управления роутером: на них проброс запрещён (порт SSH роутера добавляется отдельно).
var protectedForwardPorts = []int{21, 22, 23, 80, 443, 8291, 8728, 8729}

// NATForwardRequest — действие над правилом проброса (chain=dstnat, action=dst-nat).
type NATForwardRequest struct {
	Action string
	// RuleLabel — метка правила, созданного сервисом («pcadmin:1a2b3c4d»); номер объекта `*1A` не используется.
	RuleLabel string
	// Protocol — tcp или udp; DstPortFrom..DstPortTo — внешний порт или диапазон; ToAddress — адрес внутри сети;
	// ToPort — порт назначения (0 — тот же); InInterface — необязательно, имя интерфейса роутера.
	Protocol    string
	DstPortFrom int
	DstPortTo   int
	ToAddress   string
	ToPort      int
	InInterface string
	DryRun      bool
}

// ParsePortRange разбирает «8080» или «8000-8010».
func ParsePortRange(field, s string) (from, to int, err error) {
	lo, hi, isRange := strings.Cut(s, "-")
	f, e1 := strconv.Atoi(lo)
	t := f
	var e2 error
	if isRange {
		t, e2 = strconv.Atoi(hi)
	}
	if e1 != nil || e2 != nil || f < 1 || t > 65535 || t < f || strconv.Itoa(f) != lo || (isRange && strconv.Itoa(t) != hi) {
		return 0, 0, &FieldError{Field: field, Reason: "ожидается порт 1–65535 или диапазон «от-до»"}
	}
	return f, t, nil
}

// Validate проверяет и нормализует запрос. sshPort — порт SSH самого роутера (его пробрасывать нельзя).
func (r NATForwardRequest) Validate(sshPort int) (NATForwardRequest, error) {
	switch r.Action {
	case NATDisable, NATEnable, NATDelete:
		if err := CheckNATLabel("label", r.RuleLabel); err != nil {
			return r, err
		}
		if r.Protocol != "" || r.DstPortFrom != 0 || r.ToAddress != "" || r.ToPort != 0 || r.InInterface != "" {
			return r, &FieldError{Field: "action", Reason: "параметры правила задаются только для add"}
		}
		return r, nil
	case NATAdd:
	default:
		return r, &FieldError{Field: "action", Reason: "ожидается add, disable, enable или delete"}
	}
	if r.RuleLabel != "" {
		return r, &FieldError{Field: "label", Reason: "не задаётся для add"}
	}
	if r.Protocol != "tcp" && r.Protocol != "udp" {
		return r, &FieldError{Field: "protocol", Reason: "ожидается tcp или udp"}
	}
	if r.DstPortFrom < 1 || r.DstPortTo < r.DstPortFrom || r.DstPortTo > 65535 {
		return r, &FieldError{Field: "dst_port", Reason: "ожидается порт 1–65535 или диапазон «от-до»"}
	}
	if r.DstPortTo-r.DstPortFrom+1 > MaxNATPortRange {
		return r, &FieldError{Field: "dst_port", Reason: fmt.Sprintf("диапазон не больше %d портов", MaxNATPortRange)}
	}
	for _, p := range append([]int{sshPort}, protectedForwardPorts...) {
		if p >= r.DstPortFrom && p <= r.DstPortTo {
			return r, &FieldError{Field: "dst_port", Reason: "порт управления роутером: проброс запрещён"}
		}
	}
	addr, err := netip.ParseAddr(r.ToAddress)
	if err != nil || !addr.Is4() || !addr.IsPrivate() {
		return r, &FieldError{Field: "to_address", Reason: "ожидается частный IPv4-адрес внутри сети (10/8, 172.16/12, 192.168/16)"}
	}
	r.ToAddress = addr.String()
	if r.ToPort < 0 || r.ToPort > 65535 {
		return r, &FieldError{Field: "to_port", Reason: "ожидается порт 1–65535"}
	}
	if r.InInterface != "" && !routerNameRe.MatchString(r.InInterface) {
		return r, &FieldError{Field: "in_interface", Reason: "ожидается имя интерфейса: латинские буквы, цифры, «.», «_», «-», до 32 символов"}
	}
	return r, nil
}

// Label — метка правила: «pcadmin:» и 8 шестнадцатеричных знаков от параметров. Одинаковые параметры дают одинаковую
// метку, поэтому повтор запроса находит уже созданное правило.
func (r NATForwardRequest) Label() string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d|%s|%d|%s", r.Protocol, r.DstPortFrom, r.DstPortTo, r.ToAddress, r.ToPort, r.InInterface)))
	return NATLabelPrefix + hex.EncodeToString(sum[:4])
}

// DstPortString — значение dst-port: «8080» или «8000-8010».
func (r NATForwardRequest) DstPortString() string {
	if r.DstPortFrom == r.DstPortTo {
		return strconv.Itoa(r.DstPortFrom)
	}
	return fmt.Sprintf("%d-%d", r.DstPortFrom, r.DstPortTo)
}

// ---- Сервисы RouterOS ----

// DisableableServices — сервисы, которые разрешено отключать. ssh и winbox в список не входят никогда.
var DisableableServices = []string{"telnet", "ftp", "www", "api", "api-ssl"}

// DisableServicesRequest — отключение лишних сервисов.
type DisableServicesRequest struct {
	Services []string
	DryRun   bool
}

// Validate проверяет список: непустой, только разрешённые имена, без повторов; порядок — как в DisableableServices.
func (r DisableServicesRequest) Validate() (DisableServicesRequest, error) {
	if len(r.Services) == 0 {
		return r, &FieldError{Field: "services", Reason: "нужен хотя бы один сервис"}
	}
	want := map[string]bool{}
	for _, s := range r.Services {
		ok := false
		for _, a := range DisableableServices {
			ok = ok || a == s
		}
		if !ok {
			return r, &FieldError{Field: "services", Reason: "можно отключать только telnet, ftp, www, api, api-ssl"}
		}
		want[s] = true
	}
	r.Services = r.Services[:0:0]
	for _, a := range DisableableServices {
		if want[a] {
			r.Services = append(r.Services, a)
		}
	}
	return r, nil
}

// ---- Источники доступа и доступ по ключу ----

// AccessUser — имя пользователя сервиса на роутере; AccessGroup — его группа с минимальными правами.
const (
	AccessUser  = "pcadmin"
	AccessGroup = "pcadmin"
	// RevertSchedulerName — имя задания планировщика, возвращающего прежний адрес SSH.
	RevertSchedulerName = "pcadmin-revert"
	// RestrictConfirmWord — слово подтверждения ограничения SSH.
	RestrictConfirmWord = "restrict-ssh"
)

// Состояния ограничения SSH (router_access.restrict_state).
const (
	RestrictNone      = "none"
	RestrictPending   = "pending"
	RestrictConfirmed = "confirmed"
)

// Способы входа сервиса на роутер.
const (
	AuthPwd = "password"
	AuthKey = "key"
)

// RouterAccess — доступ сервиса к роутеру по ключу (после install-access). Закрытый ключ лежит в каталоге ключей
// шифрованным; здесь — только сведения о нём.
type RouterAccess struct {
	Username    string
	KeyType     string
	Fingerprint string
	InstalledAt time.Time
	// RestrictState — состояние ограничения SSH; RestrictUntil — срок, до которого роутер сам вернёт прежний адрес.
	RestrictState string
	RestrictUntil *time.Time
	// Maintenance — у группы pcadmin на роутере включены права обслуживания (шаг 10.22: reboot, test, ftp сверх ssh,read,write).
	Maintenance bool
}

// ParseSourceAddrs разбирает список адресов-источников SSH: IP или сети через запятую. Результат — каноничный вид.
func ParseSourceAddrs(s string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		var norm string
		if strings.Contains(part, "/") {
			p, err := netip.ParsePrefix(part)
			if err != nil || !p.Addr().Is4() {
				return nil, fmt.Errorf("ожидается IPv4-адрес или сеть вида 192.0.2.0/24")
			}
			norm = p.Masked().String()
		} else {
			a, err := netip.ParseAddr(part)
			if err != nil || !a.Is4() {
				return nil, fmt.Errorf("ожидается IPv4-адрес или сеть вида 192.0.2.0/24")
			}
			norm = a.String()
		}
		if !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	sort.Strings(out)
	return out, nil
}

// AddrInSources — адрес входит в один из источников (IP или сеть).
func AddrInSources(addr string, sources []string) bool {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return false
	}
	for _, s := range sources {
		if p, err := netip.ParsePrefix(s); err == nil {
			if p.Contains(a) {
				return true
			}
			continue
		}
		if b, err := netip.ParseAddr(s); err == nil && b == a {
			return true
		}
	}
	return false
}

// MaxInstallBatch — сколько роутеров принимает одна пачка install-access.
const MaxInstallBatch = 10

// ---- Название устройства (comment аренды DHCP) ----

// MaxClientCommentRunes — предел длины названия устройства.
const MaxClientCommentRunes = 120

// ClientCommentRequest — смена комментария аренды DHCP устройства (в Winbox это «название»). Аренда ищется по MAC.
// Пустой Comment снимает комментарий.
type ClientCommentRequest struct {
	MAC     string
	Comment string
	DryRun  bool
}

// clientCommentForbidden — символы, которым нет места в названии: кавычки, обратный слэш, «$», скобки RouterOS,
// «;», «?» и обратный апостроф. Всё остальное (буквы, цифры, пробел, знаки препинания, «№», «#») допустимо:
// значение подставляется в команду только в кавычках.
const clientCommentForbidden = "\"\\$[]{};?`"

// Validate проверяет и нормализует запрос: MAC в верхнем регистре через «:», название без краевых пробелов.
func (r ClientCommentRequest) Validate() (ClientCommentRequest, error) {
	mac, err := CheckMAC("mac", r.MAC)
	if err != nil {
		return r, err
	}
	r.MAC = mac
	c, err := CheckClientComment(r.Comment)
	if err != nil {
		return r, err
	}
	r.Comment = c
	return r, nil
}

// CheckClientComment проверяет название устройства: до MaxClientCommentRunes символов, без управляющих символов,
// кавычек, обратного слэша, «$», «[ ] { }», «;», «?» и обратного апострофа; краевые пробелы и повторные пробелы
// внутри схлопываются. Пустое название допустимо (комментарий снимается).
func CheckClientComment(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", &FieldError{Field: "comment", Reason: "ожидается текст в кодировке UTF-8"}
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return "", &FieldError{Field: "comment", Reason: "управляющие символы недопустимы"}
		}
	}
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > MaxClientCommentRunes {
		return "", &FieldError{Field: "comment", Reason: "не длиннее " + strconv.Itoa(MaxClientCommentRunes) + " символов"}
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || strings.ContainsRune(clientCommentForbidden, r) {
			return "", &FieldError{Field: "comment", Reason: "недопустимый символ: нельзя кавычки, обратный слэш, $, [ ] { }, ;, ? и управляющие символы"}
		}
	}
	return s, nil
}
