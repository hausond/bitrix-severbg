package routeros

import (
	"testing"
)

// TestDecodeHostname — имя хоста из terse-вывода RouterOS 7: не-ASCII байты напечатаны hex-парами, ASCII — как есть.
func TestDecodeHostname(t *testing.T) {
	cases := map[string]string{
		"D09CD0BED0BDD0BED0B1D0BBD0BED0BA":              "Моноблок",
		"D0BCD0BAD1806":                                 "мкр6",
		"D09AD0BED0BDD181D183D0BBD18CD182D0B0D0BDD182+": "Консультант+",
		"D0A1D0B5D180D0B2D0B5D180":                      "Сервер",
		"Beward":                                        "Beward",
		"laptop-example":                                "laptop-example",
		"BEEF":                                          "BEEF",
		"1234":                                          "1234",
		"D0A3D09C17":                                    "D0A3D09C17",
		"":                                              "",
	}
	for in, want := range cases {
		if got := decodeHostname(in); got != want {
			t.Errorf("decodeHostname(%q) = %q, ожидалось %q", in, got, want)
		}
	}
	// Идемпотентность: уже раскодированное имя не меняется.
	if got := decodeHostname("Моноблок"); got != "Моноблок" {
		t.Errorf("повторное раскодирование: %q", got)
	}
}

// TestLeaseHostnameUnescapedHex — host-name без обратных слэшей (живой RouterOS 7) и с \XX (экранированная форма).
func TestLeaseHostnameUnescapedHex(t *testing.T) {
	dhcp := `0 address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 host-name=D09CD0BED0BDD0BED0B1D0BBD0BED0BA status=bound dynamic=no disabled=no
1 address=192.0.2.11 mac-address=AA:BB:CC:00:00:02 host-name=BEEF status=bound dynamic=no disabled=no
2 address=192.0.2.12 mac-address=AA:BB:CC:00:00:03 host-name="\D0\98\D0\B2\D0\B0\D0\BD" status=bound dynamic=no disabled=no
`
	res, _, _ := collectOK(t, collectOutputs(dhcp, arpV7, bridgeV7, neighborV7), nil)
	if len(res.Raw.Leases) != 3 {
		t.Fatalf("аренд: %d", len(res.Raw.Leases))
	}
	if got := res.Raw.Leases[0].Hostname; got != "Моноблок" {
		t.Fatalf("hex без слэшей: %q", got)
	}
	if got := res.Raw.Leases[1].Hostname; got != "BEEF" {
		t.Fatalf("ASCII-hex имя не должно раскодироваться: %q", got)
	}
	if got := res.Raw.Leases[2].Hostname; got != "Иван" {
		t.Fatalf("экранированная форма: %q", got)
	}
}
