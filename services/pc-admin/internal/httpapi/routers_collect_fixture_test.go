package httpapi

import (
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

// Синтетические выводы источников сбора (адреса — из документационных диапазонов, имена вымышлены).
const (
	rtDHCPOut = "0 D address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 host-name=ivanov-kv15 status=bound last-seen=3s dynamic=yes\n" +
		"1 address=192.0.2.11 mac-address=AA:BB:CC:00:00:02 host-name=\"phone example\" status=waiting last-seen=3h\n" +
		"2 address=192.0.2.12 mac-address=AA:BB:CC:00:00:03 status=bound last-seen=1h\n"
	rtARPOut      = "0 D address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 interface=bridge1 status=reachable complete=yes\n"
	rtBridgeOut   = "0 D mac-address=AA:BB:CC:00:00:01 on-interface=ether3 vid=20\n1 L mac-address=AA:BB:CC:FF:00:01 on-interface=bridge1 vid=1 local=yes\n"
	rtNeighborOut = "0 mac-address=AA:BB:CC:11:00:01 address=192.0.2.2 identity=switch-example platform=MikroTik board=CRS326 version=\"7.14 (stable)\" interface=ether1\n"
)

// collectCommands — основные (первые) варианты команд источников сбора: dhcp, arp, bridge, neighbor.
func collectCommands() []string {
	var out []string
	for _, s := range routeros.SourceCommands {
		out = append(out, s.Cmds[0])
	}
	return out
}

// setCollectDefaults задаёт ответы источников сбора по умолчанию.
func (rf *routerFixture) setCollectDefaults() {
	cmds := collectCommands()
	for i, out := range []string{rtDHCPOut, rtARPOut, rtBridgeOut, rtNeighborOut} {
		rf.outputs[cmds[i]] = sshxtest.Reply{Stdout: []byte(out)}
	}
}
