package httpapi

import (
	"net/http"
	"testing"

	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

// TestRouterOwnedNatList — список своих правил NAT по запросу: читается с роутера, чужие комментарии не возвращаются.
func TestRouterOwnedNatList(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.201", rtGoodPW)
	own := `0 chain=dstnat action=dst-nat protocol=tcp dst-port=8080 to-addresses=192.168.1.10 to-ports=80 in-interface=ether1 disabled=no comment=pcadmin:1a2b3c4d` + "\n"
	foreign := `1 chain=dstnat action=dst-nat protocol=tcp dst-port=8081 to-addresses=192.168.1.11 comment=чужое правило` + "\n"
	f.rt.setOutput(routeros.NatOwnedListCmd, sshxtest.Reply{Stdout: []byte(own + foreign)})

	resp := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/nat/owned", headers: map[string]string{"X-Actor": "admin"}})
	if resp.status != http.StatusOK {
		t.Fatalf("статус %d %s", resp.status, resp.body)
	}
	body := resp.json(t)
	items, _ := body["rules"].([]any)
	if len(items) != 1 {
		t.Fatalf("правила: %s", resp.body)
	}
	rule, _ := items[0].(map[string]any)
	if rule["label"] != "pcadmin:1a2b3c4d" || rule["dst_port"] != "8080" || rule["to_addresses"] != "192.168.1.10" ||
		rule["to_ports"] != "80" || rule["in_interface"] != "ether1" || rule["disabled"] != false {
		t.Fatalf("правило: %v", rule)
	}
	if e, ok := body["error_code"]; ok && e != nil {
		t.Fatalf("error_code: %v", e)
	}
}
