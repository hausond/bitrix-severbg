package httpapi

import (
	"net/http"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/routers"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

// TestRouterFilterRuleWrite — запись правила filter идёт через RouterWriter; неверное тело до него не доходит.
func TestRouterFilterRuleWrite(t *testing.T) {
	w := &fakeRouterWriter{out: routers.WriteOutcome{Status: domain.WriteApplied}}
	f := newFixtureOpts(t, fixtureOpts{routerWriter: w})
	id := f.rcreate(t, "198.51.100.211", rtGoodPW)

	body := map[string]any{"action": "add", "chain": "input", "rule_action": "accept", "protocol": "tcp", "dst_port": "8080"}
	r := f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/firewall/filter", body: jsonOf(t, body), headers: write(rkey("filter"))})
	if r.status != http.StatusOK {
		t.Fatalf("статус %d %s", r.status, r.body)
	}
	if w.count() != 1 {
		t.Fatalf("вызовов записи: %d", w.count())
	}
	before := w.count()
	bad := f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/firewall/filter",
		body: jsonOf(t, map[string]any{"action": "add", "chain": "prerouting"}), headers: write(rkey("filter2"))})
	if bad.status != http.StatusBadRequest || w.count() != before {
		t.Fatalf("плохое тело: %d, вызовов %d", bad.status, w.count())
	}
}

// TestRouterFilterRulesList — свои правила filter читаются с роутера, чужие комментарии отбрасываются.
func TestRouterFilterRulesList(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.212", rtGoodPW)
	own := `0 chain=input action=accept protocol=tcp dst-port=8080 disabled=no comment=pcadmin:1a2b3c4d` + "\n"
	foreign := `1 chain=input action=drop comment=чужое` + "\n"
	f.rt.setOutput(routeros.FilterOwnedListCmd, sshxtest.Reply{Stdout: []byte(own + foreign)})

	resp := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/firewall/rules", headers: map[string]string{"X-Actor": "admin"}})
	if resp.status != http.StatusOK {
		t.Fatalf("статус %d %s", resp.status, resp.body)
	}
	items, _ := resp.json(t)["rules"].([]any)
	if len(items) != 1 {
		t.Fatalf("правила: %s", resp.body)
	}
	rule, _ := items[0].(map[string]any)
	if rule["label"] != "pcadmin:1a2b3c4d" || rule["chain"] != "input" || rule["dst_port"] != "8080" || rule["disabled"] != false {
		t.Fatalf("правило: %v", rule)
	}
}
