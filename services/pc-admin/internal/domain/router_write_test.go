package domain

import (
	"errors"
	"strings"
	"testing"
)

// Символы, которые в значения команд RouterOS не допускаются ни в каком поле.
var writeBadChars = []string{"\"", "'", ";", "$", "[", "]", "{", "}", "\\", "=", " ", "\t", "\n", "\r", "`", "|", "&", "<", ">", "(", ")", "\x00"}

func isField(err error, field string) bool {
	var fe *FieldError
	return errors.As(err, &fe) && fe.Field == field
}

func TestDHCPLeaseValidate(t *testing.T) {
	good := []DHCPLeaseRequest{
		{Action: LeaseMakeStatic, Address: "192.168.88.10", MAC: "AA:BB:CC:DD:EE:01"},
		{Action: LeaseDisable, Address: "192.168.88.11", MAC: "aa-bb-cc-dd-ee-02"},
		{Action: LeaseEnable, Address: "10.0.0.7", MAC: "AA:BB:CC:DD:EE:03"},
		{Action: LeaseDelete, Address: "192.168.88.12", MAC: "AA:BB:CC:DD:EE:04"},
		{Action: LeaseAdd, Address: "192.168.88.10", MAC: "aa-bb-cc-dd-ee-ff", Server: "dhcp1", DryRun: true},
	}
	for _, r := range good {
		if _, err := r.Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	out, _ := DHCPLeaseRequest{Action: LeaseAdd, Address: "192.168.88.10", MAC: "aa:bb:cc:dd:ee:ff", Server: "dhcp1"}.Validate()
	if out.MAC != "AA:BB:CC:DD:EE:FF" {
		t.Errorf("MAC не приведён к верхнему регистру: %q", out.MAC)
	}
	// Аренда для остальных действий тоже задаётся парой «адрес + MAC», MAC нормализуется.
	sel, _ := DHCPLeaseRequest{Action: LeaseDisable, Address: "192.168.88.11", MAC: "aa-bb-cc-dd-ee-02"}.Validate()
	if sel.MAC != "AA:BB:CC:DD:EE:02" || sel.Address != "192.168.88.11" {
		t.Errorf("селектор аренды не нормализован: %+v", sel)
	}
	bad := map[string]DHCPLeaseRequest{
		"без действия":               {Address: "192.168.88.10", MAC: "AA:BB:CC:DD:EE:01"},
		"неизвестное действие":       {Action: "wipe", Address: "192.168.88.10", MAC: "AA:BB:CC:DD:EE:01"},
		"delete без адреса":          {Action: LeaseDelete, MAC: "AA:BB:CC:DD:EE:01"},
		"delete без MAC":             {Action: LeaseDelete, Address: "192.168.88.10"},
		"delete нулевой адрес":       {Action: LeaseDelete, Address: "0.0.0.0", MAC: "AA:BB:CC:DD:EE:01"},
		"delete широковещательный":   {Action: LeaseDelete, Address: "255.255.255.255", MAC: "AA:BB:CC:DD:EE:01"},
		"delete IPv6":                {Action: LeaseDelete, Address: "fe80::1", MAC: "AA:BB:CC:DD:EE:01"},
		"delete MAC с мусором":       {Action: LeaseDelete, Address: "192.168.88.10", MAC: "ZZ:BB:CC:DD:EE:01"},
		"delete с сервером":          {Action: LeaseDelete, Address: "192.168.88.10", MAC: "AA:BB:CC:DD:EE:01", Server: "dhcp1"},
		"add без адреса":             {Action: LeaseAdd, MAC: "AA:BB:CC:DD:EE:FF", Server: "d"},
		"add нулевой адрес":          {Action: LeaseAdd, Address: "0.0.0.0", MAC: "AA:BB:CC:DD:EE:FF", Server: "d"},
		"add широковещательный":      {Action: LeaseAdd, Address: "255.255.255.255", MAC: "AA:BB:CC:DD:EE:FF", Server: "d"},
		"add IPv6":                   {Action: LeaseAdd, Address: "fe80::1", MAC: "AA:BB:CC:DD:EE:FF", Server: "d"},
		"add MAC короткий":           {Action: LeaseAdd, Address: "192.168.1.1", MAC: "AA:BB:CC", Server: "d"},
		"add MAC с мусором":          {Action: LeaseAdd, Address: "192.168.1.1", MAC: "ZZ:BB:CC:DD:EE:FF", Server: "d"},
		"add без сервера":            {Action: LeaseAdd, Address: "192.168.1.1", MAC: "AA:BB:CC:DD:EE:FF"},
		"add сервер слишком длинный": {Action: LeaseAdd, Address: "192.168.1.1", MAC: "AA:BB:CC:DD:EE:FF", Server: strings.Repeat("a", 33)},
	}
	for name, r := range bad {
		if _, err := r.Validate(); err == nil {
			t.Errorf("%s: запрос принят", name)
		}
	}
	for _, c := range writeBadChars {
		r := DHCPLeaseRequest{Action: LeaseAdd, Address: "192.168.1.1", MAC: "AA:BB:CC:DD:EE:FF", Server: "a" + c + "b"}
		if _, err := r.Validate(); err == nil {
			t.Errorf("символ %q в имени сервера принят", c)
		}
		if _, err := (DHCPLeaseRequest{Action: LeaseDelete, Address: "192.168.1.1", MAC: "AA:BB:CC:DD:EE:0" + c}).Validate(); err == nil {
			t.Errorf("символ %q в MAC принят", c)
		}
		if _, err := (DHCPLeaseRequest{Action: LeaseDelete, Address: "192.168.1.1" + c, MAC: "AA:BB:CC:DD:EE:FF"}).Validate(); err == nil {
			t.Errorf("символ %q в адресе принят", c)
		}
	}
}

func TestParsePortRange(t *testing.T) {
	for in, want := range map[string][2]int{"8080": {8080, 8080}, "1": {1, 1}, "65535": {65535, 65535}, "8000-8010": {8000, 8010}} {
		f, to, err := ParsePortRange("dst_port", in)
		if err != nil || f != want[0] || to != want[1] {
			t.Errorf("%q: %d-%d, %v", in, f, to, err)
		}
	}
	for _, in := range []string{"", "0", "65536", "-1", "80-", "-80", "90-80", "a", "80-90-100", "080", " 80", "80;", "8e1", "1-65536"} {
		if _, _, err := ParsePortRange("dst_port", in); err == nil {
			t.Errorf("%q принят", in)
		}
	}
}

func natAdd(from, to int, addr string) NATForwardRequest {
	return NATForwardRequest{Action: NATAdd, Protocol: "tcp", DstPortFrom: from, DstPortTo: to, ToAddress: addr}
}

func TestNATForwardValidate(t *testing.T) {
	const ssh = 52122
	r, err := natAdd(8080, 8080, "192.168.88.10").Validate(ssh)
	if err != nil || r.DstPortString() != "8080" {
		t.Fatalf("простой проброс: %v %q", err, r.DstPortString())
	}
	r, err = NATForwardRequest{Action: NATAdd, Protocol: "udp", DstPortFrom: 5000, DstPortTo: 5010, ToAddress: "10.1.2.3", ToPort: 6000, InInterface: "ether1-wan"}.Validate(ssh)
	if err != nil || r.DstPortString() != "5000-5010" {
		t.Fatalf("диапазон: %v %q", err, r.DstPortString())
	}
	// Защищённые порты и порт SSH роутера — в одиночном порту и внутри диапазона.
	for _, p := range []int{21, 22, 23, 80, 443, 8291, 8728, 8729, ssh} {
		if _, err := natAdd(p, p, "192.168.1.2").Validate(ssh); !isField(err, "dst_port") {
			t.Errorf("порт %d: %v", p, err)
		}
	}
	if _, err := natAdd(8280, 8300, "192.168.1.2").Validate(ssh); !isField(err, "dst_port") {
		t.Errorf("диапазон с портом 8291: %v", err)
	}
	if _, err := natAdd(1, 101, "192.168.1.2").Validate(ssh); !isField(err, "dst_port") {
		t.Errorf("диапазон из 101 порта: %v", err)
	}
	if _, err := natAdd(1000, 1099, "192.168.1.2").Validate(ssh); err != nil {
		t.Errorf("диапазон из 100 портов: %v", err)
	}
	for _, addr := range []string{"8.8.8.8", "169.254.1.1", "127.0.0.1", "0.0.0.0", "fe80::1", "", "192.168.1.2;x"} {
		if _, err := natAdd(8080, 8080, addr).Validate(ssh); !isField(err, "to_address") {
			t.Errorf("адрес %q: %v", addr, err)
		}
	}
	for _, in := range []string{"a b", "a\"b", "a;b", "a$b", "a=b", strings.Repeat("a", 33)} {
		req := natAdd(8080, 8080, "192.168.1.2")
		req.InInterface = in
		if _, err := req.Validate(ssh); !isField(err, "in_interface") {
			t.Errorf("интерфейс %q: %v", in, err)
		}
	}
	req := natAdd(8080, 8080, "192.168.1.2")
	req.Protocol = "icmp"
	if _, err := req.Validate(ssh); !isField(err, "protocol") {
		t.Errorf("протокол icmp: %v", err)
	}
	req = natAdd(8080, 8080, "192.168.1.2")
	req.ToPort = 70000
	if _, err := req.Validate(ssh); !isField(err, "to_port") {
		t.Errorf("порт назначения 70000: %v", err)
	}
	req = natAdd(8080, 8080, "192.168.1.2")
	req.RuleLabel = "pcadmin:1a2b3c4d"
	if _, err := req.Validate(ssh); !isField(err, "label") {
		t.Errorf("add с меткой правила: %v", err)
	}
	// Действия над существующим правилом: нужна метка сервиса, параметры правила не задаются.
	for _, a := range []string{NATDisable, NATEnable, NATDelete} {
		if _, err := (NATForwardRequest{Action: a, RuleLabel: "pcadmin:1a2b3c4d"}).Validate(ssh); err != nil {
			t.Errorf("%s: %v", a, err)
		}
		if _, err := (NATForwardRequest{Action: a}).Validate(ssh); !isField(err, "label") {
			t.Errorf("%s без метки: %v", a, err)
		}
		for _, bad := range []string{"*1F", "pcadmin:", "pcadmin:1A2B3C4D", "pcadmin:1a2b3c4", "other:1a2b3c4d"} {
			if _, err := (NATForwardRequest{Action: a, RuleLabel: bad}).Validate(ssh); !isField(err, "label") {
				t.Errorf("%s с меткой %q: %v", a, bad, err)
			}
		}
		if _, err := (NATForwardRequest{Action: a, RuleLabel: "pcadmin:1a2b3c4d", ToAddress: "192.168.1.2"}).Validate(ssh); !isField(err, "action") {
			t.Errorf("%s с параметрами: %v", a, err)
		}
	}
	if _, err := (NATForwardRequest{Action: "flush"}).Validate(ssh); !isField(err, "action") {
		t.Errorf("неизвестное действие: %v", err)
	}
}

func TestNATLabelIsDeterministicAndDistinct(t *testing.T) {
	a, _ := natAdd(8080, 8080, "192.168.1.2").Validate(22)
	b, _ := natAdd(8080, 8080, "192.168.1.2").Validate(22)
	c, _ := natAdd(8081, 8081, "192.168.1.2").Validate(22)
	d, _ := NATForwardRequest{Action: NATAdd, Protocol: "udp", DstPortFrom: 8080, DstPortTo: 8080, ToAddress: "192.168.1.2"}.Validate(22)
	if a.Label() != b.Label() {
		t.Fatal("одинаковые параметры дают разные метки")
	}
	if a.Label() == c.Label() || a.Label() == d.Label() {
		t.Fatal("разные параметры дают одну метку")
	}
	if !strings.HasPrefix(a.Label(), NATLabelPrefix) || len(a.Label()) != len(NATLabelPrefix)+8 {
		t.Fatalf("вид метки: %q", a.Label())
	}
}

func TestDisableServicesValidate(t *testing.T) {
	r, err := DisableServicesRequest{Services: []string{"api-ssl", "telnet", "telnet", "ftp"}}.Validate()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.Services, ",") != "telnet,ftp,api-ssl" {
		t.Errorf("порядок и повторы: %v", r.Services)
	}
	for _, bad := range [][]string{nil, {}, {"ssh"}, {"winbox"}, {"telnet", "ssh"}, {"www-ssl"}, {"Telnet"}, {"telnet;"}, {""}} {
		if _, err := (DisableServicesRequest{Services: bad}).Validate(); err == nil {
			t.Errorf("%v принят", bad)
		}
	}
}

func TestParseSourceAddrs(t *testing.T) {
	got, err := ParseSourceAddrs(" 203.0.113.7 , 198.51.100.9/24,203.0.113.7,")
	if err != nil || strings.Join(got, "|") != "198.51.100.0/24|203.0.113.7" {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := ParseSourceAddrs(""); err != nil || len(got) != 0 {
		t.Fatalf("пустой список: %v %v", got, err)
	}
	for _, bad := range []string{"abc", "10.0.0.0/33", "::1", "10.0.0.1/24/8", "10.0.0.1;10.0.0.2", "10.0.0.1 10.0.0.2", "300.1.1.1"} {
		if _, err := ParseSourceAddrs(bad); err == nil {
			t.Errorf("%q принят", bad)
		}
	}
	src := []string{"198.51.100.0/24", "203.0.113.7"}
	for addr, want := range map[string]bool{"198.51.100.200": true, "203.0.113.7": true, "203.0.113.8": false, "198.51.101.1": false, "x": false, "": false} {
		if AddrInSources(addr, src) != want {
			t.Errorf("%q: ожидалось %v", addr, want)
		}
	}
	if AddrInSources("203.0.113.7", nil) {
		t.Error("пустой список источников пропустил адрес")
	}
}

func TestGuardAllowRouterWrite(t *testing.T) {
	off, _ := NewGuard(WriteOff)
	all, _ := NewGuard(WriteAll)
	var ge *GuardError
	if err := off.AllowRouterWrite(Router{ReadOnly: false}); !errors.As(err, &ge) {
		t.Errorf("режим off разрешил запись: %v", err)
	}
	if err := all.AllowRouterWrite(Router{ReadOnly: true}); !errors.As(err, &ge) {
		t.Errorf("read_only разрешил запись: %v", err)
	}
	if err := all.AllowRouterWrite(Router{ReadOnly: false}); err != nil {
		t.Errorf("режим all и роутер без read_only: %v", err)
	}
	var zero Guard
	if err := zero.AllowRouterWrite(Router{}); err == nil {
		t.Error("нулевая защита разрешила запись")
	}
}

func TestRouterPatchReadOnly(t *testing.T) {
	f := false
	p, err := NormalizeRouterPatch(RouterPatch{ReadOnly: &f})
	if err != nil || p.ReadOnly == nil || *p.ReadOnly {
		t.Fatalf("read_only=false потерян: %+v %v", p, err)
	}
	if (RouterPatch{ReadOnly: &f}).IsEmpty() {
		t.Fatal("правка одного read_only считается пустой")
	}
}

func TestClientCommentRequestValidate(t *testing.T) {
	got, err := ClientCommentRequest{MAC: "aa-bb-cc-00-00-01", Comment: "  Кв.   15 (подъезд 2) №3  "}.Validate()
	if err != nil || got.MAC != "AA:BB:CC:00:00:01" || got.Comment != "Кв. 15 (подъезд 2) №3" {
		t.Fatalf("нормализация: %+v %v", got, err)
	}
	if got, err = (ClientCommentRequest{MAC: "AA:BB:CC:00:00:01"}).Validate(); err != nil || got.Comment != "" {
		t.Fatalf("пустое название допустимо: %+v %v", got, err)
	}
	bad := []string{`a"b`, `a\b`, "a$b", "a[b", "a]b", "a{b", "a}b", "a;b", "a?b", "a`b", "a\nb", "a\x00b", "a b",
		strings.Repeat("я", MaxClientCommentRunes+1), "a\xffb"}
	for _, c := range bad {
		var fe *FieldError
		if _, err := (ClientCommentRequest{MAC: "AA:BB:CC:00:00:01", Comment: c}).Validate(); !errors.As(err, &fe) {
			t.Fatalf("%q принято", c)
		}
	}
	if _, err := (ClientCommentRequest{MAC: "AA:BB:CC", Comment: "x"}).Validate(); err == nil {
		t.Fatal("неверный MAC принят")
	}
	if _, err := (ClientCommentRequest{MAC: "AA:BB:CC:00:00:01", Comment: strings.Repeat("я", MaxClientCommentRunes)}).Validate(); err != nil {
		t.Fatalf("предельная длина: %v", err)
	}
}
