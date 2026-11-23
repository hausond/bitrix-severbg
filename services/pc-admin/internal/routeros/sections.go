package routeros

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Значения по умолчанию для обновления данных, экспорта и журнала.
const (
	DefaultRefreshTimeout   = 120 * time.Second
	DefaultRefreshMaxOutput = 8 << 20
	DefaultExportTimeout    = 60 * time.Second
	maxSectionValueRunes    = 200
)

// Row — строка таблицы раздела: только значения из белого списка колонок команды; логические колонки — bool.
type Row map[string]any

type partKind int

const (
	partTable partKind = iota
	partKV
	partHealth
)

// partSpec — одна команда чтения (с вариантами) и разбор её вывода. Колонки заданы явно: произвольные колонки в
// раздел не попадают, а comment запрашивается только у объектов с PC_ADMIN_ROUTER_COLLECT_OBJECT_COMMENTS=true.
type partSpec struct {
	key  string
	cmds []string
	kind partKind
	// keys — текстовые колонки; bools — логические (имя колонки → буква флага terse).
	keys  []string
	bools map[string]byte
	limit int
	// optional — отказ команды («нет такой», права) не ломает раздел: часть помечается недоступной.
	optional bool
}

type sectionSpec struct {
	name  string
	parts []partSpec
}

func pl(menu string, props ...string) string {
	return menu + " print terse without-paging proplist=" + strings.Join(props, ",")
}

// withComment добавляет comment в список колонок (если включено); пользовательских значений в команде нет.
func withComment(on bool, props []string) []string {
	if on {
		return append(append([]string(nil), props...), "comment")
	}
	return props
}

func fieldKeys(on bool, keys []string) []string { return withComment(on, keys) }

// SectionSpecs — команды разделов данных роутера. Список жёсткий: параметров у команд нет, значения пользователя в
// них не попадают. Имена колонок для RouterOS 6 и 7 не подтверждены на живом роутере (документация MikroTik их не
// перечисляет): у таблиц есть запасной вариант с короткой колонкой; общий print без proplist не используется
// никогда — иначе comment приходил бы всегда.
func SectionSpecs(comments bool) []sectionSpec {
	ifaceFull := []string{"name", "type", "running", "disabled", "mtu", "rx-byte", "tx-byte", "rx-packet", "tx-packet"}
	ifaceMin := []string{"name", "type", "running", "disabled", "mtu"}
	filterBase := []string{"chain", "action", "protocol", "src-address", "dst-address", "src-port", "dst-port", "in-interface", "out-interface"}
	filterFull := append(append([]string(nil), filterBase...), "connection-state", "disabled", "dynamic", "bytes", "packets")
	filterMin := append(append([]string(nil), filterBase...), "disabled", "dynamic")
	natFull := append(append([]string(nil), filterBase...), "to-addresses", "to-ports", "disabled", "dynamic", "bytes", "packets")
	natMin := append(append([]string(nil), filterBase...), "to-addresses", "to-ports", "disabled", "dynamic")
	routeFull := []string{"dst-address", "gateway", "distance", "active", "dynamic", "disabled"}
	routeMin := []string{"dst-address", "gateway", "distance", "dynamic", "disabled"}

	cm := func(keys ...string) []string { return fieldKeys(comments, keys) }
	return []sectionSpec{
		{domain.SectionInterfaces, []partSpec{{key: "interfaces", kind: partTable, limit: domain.MaxSectionRows,
			cmds: []string{pl("/interface", withComment(comments, ifaceFull)...), pl("/interface", withComment(comments, ifaceMin)...)},
			keys: cm("name", "type", "mtu", "rx-byte", "tx-byte", "rx-packet", "tx-packet"), bools: map[string]byte{"running": 'R', "disabled": 'X'}}}},
		{domain.SectionAddresses, []partSpec{{key: "addresses", kind: partTable, limit: domain.MaxSectionRows,
			cmds: []string{pl("/ip address", withComment(comments, []string{"address", "network", "interface", "disabled", "dynamic"})...)},
			keys: cm("address", "network", "interface"), bools: map[string]byte{"disabled": 'X', "dynamic": 'D'}}}},
		{domain.SectionRoutes, []partSpec{{key: "routes", kind: partTable, limit: domain.MaxRouteRows,
			cmds: []string{pl("/ip route", withComment(comments, routeFull)...), pl("/ip route", withComment(comments, routeMin)...)},
			keys: cm("dst-address", "gateway", "distance"), bools: map[string]byte{"active": 'A', "dynamic": 'D', "disabled": 'X'}}}},
		{domain.SectionDHCP, []partSpec{
			{key: "servers", kind: partTable, limit: domain.MaxSectionRows, optional: true,
				cmds: []string{pl("/ip dhcp-server", "name", "interface", "address-pool", "lease-time", "disabled")},
				keys: []string{"name", "interface", "address-pool", "lease-time"}, bools: map[string]byte{"disabled": 'X'}},
			{key: "pools", kind: partTable, limit: domain.MaxSectionRows, optional: true,
				cmds: []string{pl("/ip pool", "name", "ranges")}, keys: []string{"name", "ranges"}},
			{key: "networks", kind: partTable, limit: domain.MaxSectionRows, optional: true,
				cmds: []string{pl("/ip dhcp-server network", "address", "gateway", "dns-server")}, keys: []string{"address", "gateway", "dns-server"}},
		}},
		{domain.SectionFirewallFilter, []partSpec{{key: "rules", kind: partTable, limit: domain.MaxSectionRows,
			cmds: []string{pl("/ip firewall filter", withComment(comments, filterFull)...), pl("/ip firewall filter", withComment(comments, filterMin)...)},
			keys: cm("chain", "action", "protocol", "src-address", "dst-address", "src-port", "dst-port", "in-interface", "out-interface",
				"connection-state", "bytes", "packets"), bools: map[string]byte{"disabled": 'X', "dynamic": 'D'}}}},
		{domain.SectionFirewallNAT, []partSpec{{key: "rules", kind: partTable, limit: domain.MaxSectionRows,
			cmds: []string{pl("/ip firewall nat", withComment(comments, natFull)...), pl("/ip firewall nat", withComment(comments, natMin)...)},
			keys: cm("chain", "action", "protocol", "src-address", "dst-address", "src-port", "dst-port", "in-interface", "out-interface",
				"to-addresses", "to-ports", "bytes", "packets"), bools: map[string]byte{"disabled": 'X', "dynamic": 'D'}}}},
		{domain.SectionQueues, []partSpec{
			{key: "simple", kind: partTable, limit: domain.MaxSectionRows, optional: true,
				cmds: []string{pl("/queue simple", withComment(comments, []string{"name", "target", "max-limit", "disabled"})...)},
				keys: cm("name", "target", "max-limit"), bools: map[string]byte{"disabled": 'X'}},
			{key: "tree", kind: partTable, limit: domain.MaxSectionRows, optional: true,
				cmds: []string{pl("/queue tree", withComment(comments, []string{"name", "parent", "max-limit", "disabled"})...)},
				keys: cm("name", "parent", "max-limit"), bools: map[string]byte{"disabled": 'X'}},
		}},
		// Статические записи DNS не собираются: в них бывают имена внутренних хостов.
		{domain.SectionDNS, []partSpec{{key: "settings", kind: partKV, cmds: []string{"/ip dns print"},
			keys: []string{"servers", "dynamic-servers", "allow-remote-requests", "cache-size", "cache-used"}}}},
		{domain.SectionSystem, []partSpec{
			{key: "identity", kind: partKV, cmds: []string{CmdIdentity}, keys: []string{"name"}},
			{key: "resource", kind: partKV, cmds: []string{CmdResource}, keys: []string{"cpu-load", "free-memory", "total-memory", "uptime",
				"version", "board-name", "architecture-name", "cpu", "cpu-count", "cpu-frequency", "free-hdd-space", "total-hdd-space", "platform"}},
			{key: "health", kind: partHealth, optional: true, cmds: []string{"/system health print terse without-paging", "/system health print"}},
			{key: "routerboard", kind: partKV, optional: true, cmds: []string{CmdRouterboard},
				keys: []string{"routerboard", "model", "current-firmware", "upgrade-firmware", "factory-firmware"}},
			{key: "packages", kind: partTable, limit: 200, optional: true,
				cmds: []string{pl("/system package", "name", "version", "disabled")}, keys: []string{"name", "version"}, bools: map[string]byte{"disabled": 'X'}},
			// Только чтение текущего состояния: проверка обновлений (check-for-updates) не запускается.
			{key: "update", kind: partKV, optional: true, cmds: []string{"/system package update print"},
				keys: []string{"channel", "installed-version", "latest-version", "status"}},
		}},
		{domain.SectionUsers, []partSpec{{key: "users", kind: partTable, limit: 500,
			cmds: []string{pl("/user", "name", "group", "disabled", "last-logged-in", "address")},
			keys: []string{"name", "group", "last-logged-in", "address"}, bools: map[string]byte{"disabled": 'X'}}}},
		{domain.SectionServices, []partSpec{{key: "services", kind: partTable, limit: 100,
			cmds: []string{pl("/ip service", "name", "port", "address", "disabled")},
			keys: []string{"name", "port", "address"}, bools: map[string]byte{"disabled": 'X'}}}},
	}
}

// SectionCommands — все команды разделов (для проверок «comment не запрашивается»).
func SectionCommands(comments bool) []string {
	var out []string
	for _, s := range SectionSpecs(comments) {
		for _, p := range s.parts {
			out = append(out, p.cmds...)
		}
	}
	return out
}

// collectSections читает разделы по очереди; budget — остаток общего предела вывода (уменьшается).
func (c *Client) collectSections(ctx context.Context, client *ssh.Client, budget *int) []domain.RouterSectionSave {
	var out []domain.RouterSectionSave
	for _, sec := range SectionSpecs(c.cfg.ObjectComments) {
		if ctx.Err() != nil {
			out = append(out, domain.RouterSectionSave{Section: sec.name, ErrorCode: string(CodeTimeout)})
			continue
		}
		out = append(out, c.collectSection(ctx, client, sec, budget))
	}
	return out
}

func (c *Client) collectSection(ctx context.Context, client *ssh.Client, sec sectionSpec, budget *int) domain.RouterSectionSave {
	res := domain.RouterSectionSave{Section: sec.name}
	data := map[string]any{}
	var unavailable, truncated []string
	for _, p := range sec.parts {
		text, used, serr := c.collectSource(ctx, client, p.cmds, *budget)
		*budget -= used
		if serr != nil {
			if serr.unknown || (p.optional && serr.Code == CodeCommandFailed) {
				unavailable = append(unavailable, p.key)
				data[p.key] = emptyPart(p)
				continue
			}
			res.ErrorCode = string(serr.Code)
			return res
		}
		val, cut := parsePart(p, text)
		data[p.key] = val
		if cut {
			truncated = append(truncated, p.key)
		}
	}
	if len(unavailable) > 0 {
		// Команда не поддерживается роутером (нет пакета, другая версия): часть пуста, это не ошибка.
		data["unavailable"] = unavailable
	}
	if len(truncated) > 0 {
		data["truncated"] = truncated
	}
	js, err := json.Marshal(data)
	if err != nil {
		res.ErrorCode = string(CodeCommandFailed)
		return res
	}
	res.OK, res.Data = true, js
	return res
}

func emptyPart(p partSpec) any {
	if p.kind == partTable {
		return []Row{}
	}
	return Row{}
}

var healthKeyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)

// parsePart разбирает вывод одной команды. Для таблицы возвращает []Row (не больше limit; cut — были лишние).
func parsePart(p partSpec, text string) (any, bool) {
	switch p.kind {
	case partKV:
		kv := parseKV(text)
		row := Row{}
		for _, k := range p.keys {
			if v, ok := kv[k]; ok && v != "" {
				row[k] = clipValue(v)
			}
		}
		return row, false
	case partHealth:
		return parseHealth(text), false
	}
	rows := []Row{}
	cut := false
	for _, rec := range splitRecords(text) {
		if len(rec.kv) == 0 {
			continue
		}
		if p.limit > 0 && len(rows) >= p.limit {
			cut = true
			break
		}
		rows = append(rows, buildRow(rec, p))
	}
	return rows, cut
}

func buildRow(rec record, p partSpec) Row {
	row := Row{}
	for _, k := range p.keys {
		if v := rec.kv[k]; v != "" {
			row[k] = clipValue(v)
		}
	}
	for k, flag := range p.bools {
		row[k] = rec.yes(k, flag)
	}
	return row
}

func clipValue(v string) string { return limit(domain.SanitizeRouterText(v), maxSectionValueRunes) }

// parseHealth: RouterOS 7 печатает таблицу «name, value, type», RouterOS 6 — отдельные значения «voltage: 24.1V».
// Результат — «показатель → значение»; не более 30 показателей, имена только из латиницы, цифр и «._-».
func parseHealth(text string) Row {
	row := Row{}
	add := func(k, v string) {
		k = strings.ToLower(strings.TrimSpace(k))
		if v = clipValue(v); healthKeyRe.MatchString(k) && v != "" && len(row) < 30 {
			row[k] = v
		}
	}
	recs := splitRecords(text)
	table := false
	for _, r := range recs {
		if name, ok := r.kv["name"]; ok {
			if val, ok := r.kv["value"]; ok {
				table = true
				add(name, val)
			}
		}
	}
	if table {
		return row
	}
	for k, v := range parseKV(text) {
		add(k, v)
	}
	return row
}

// ExportResult — итог экспорта конфигурации.
type ExportResult struct {
	Result
	Text string
}

// LogResult — итог чтения журнала.
type LogResult struct {
	Result
	Lines []string
}

// Tools — действия по запросу вне регулярного сбора: экспорт конфигурации, журнал и список своих правил NAT. Все —
// один сеанс (вход, три команды сведений о роутере, команды чтения), только читают. Реализация — Client.
type Tools interface {
	Export(ctx context.Context, t Target) (ExportResult, error)
	Log(ctx context.Context, t Target, req domain.LogRequest) (LogResult, error)
	// OwnedNAT — правила dstnat с меткой сервиса (шаг 10.19b): выбор действия в панели без номеров объектов.
	OwnedNAT(ctx context.Context, t Target) (OwnedNATResult, error)
	// FilterRules — свои правила firewall filter (шаг 10.20).
	FilterRules(ctx context.Context, t Target) (FilterRulesResult, error)
	// AddressEntries — записи адресного списка по имени (шаг 10.20).
	AddressEntries(ctx context.Context, t Target, list string) (AddrEntriesResult, error)
}

var _ Tools = (*Client)(nil)

// session — общий порядок: вход, сведения о роутере, затем fn. Срок — timeout.
func (c *Client) session(ctx context.Context, t Target, timeout time.Duration, fn func(ctx context.Context, client *ssh.Client, res *Result) error) (Result, error) {
	sctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var res Result
	client, err := c.connect(sctx, t, &res)
	if err != nil {
		return res, err
	}
	defer client.Close()
	res.Authenticated = true
	stop := context.AfterFunc(sctx, func() { _ = client.Close() })
	defer stop()
	if err := c.identify(sctx, client, &res); err != nil {
		return res, err
	}
	return res, fn(sctx, client, &res)
}

// majorVersion — первое число версии RouterOS («7.14.3 (stable)» → 7); 0 — версия не разобрана.
func majorVersion(v string) int {
	i := 0
	for i < len(v) && v[i] >= '0' && v[i] <= '9' {
		i++
	}
	n, err := strconv.Atoi(v[:i])
	if err != nil {
		return 0
	}
	return n
}

// ExportCommands — варианты команды экспорта для версии RouterOS. `hide-sensitive` скрывает пароли и ключи в
// RouterOS 6; в RouterOS 7 чувствительные данные скрыты по умолчанию (параметр show-sensitive их раскрывает — он
// нигде не используется). Простой `/export` разрешён только для версии 7 и выше: в RouterOS 6 он печатает пароли.
// Работа `hide-sensitive` в 7.x — проверить на живом роутере.
func ExportCommands(version string) []string {
	if majorVersion(version) >= 7 {
		return []string{"/export hide-sensitive", "/export"}
	}
	return []string{"/export hide-sensitive"}
}

// Export снимает конфигурацию: вывод `/export` в stdout, файл на роутере не создаётся.
func (c *Client) Export(ctx context.Context, t Target) (ExportResult, error) {
	var text string
	res, err := c.session(ctx, t, c.cfg.ExportTimeout+c.cfg.DialTimeout+30*time.Second,
		func(ctx context.Context, client *ssh.Client, res *Result) error {
			var err error
			text, err = c.exportText(ctx, client, res.Info.Version)
			return err
		})
	return ExportResult{Result: res, Text: text}, err
}

// exportText — снятие конфигурации в уже открытом сеансе: перебор вариантов команды экспорта для версии RouterOS.
func (c *Client) exportText(ctx context.Context, client *ssh.Client, version string) (string, error) {
	var last error = &Error{Code: CodeCommandFailed}
	for _, cmd := range ExportCommands(version) {
		o, _, err := c.execWith(ctx, client, cmd, c.cfg.ExportMaxBytes, c.cfg.ExportTimeout)
		var re *Error
		switch {
		case err == nil:
			out := CleanOutput(o)
			if routerFailure(out) != failNone || strings.TrimSpace(out) == "" {
				last = &Error{Code: CodeCommandFailed}
				continue
			}
			return out, nil
		case errors.As(err, &re) && re.Code == CodeCommandFailed:
			last = re
			continue
		default:
			return "", err
		}
	}
	return "", last
}

// Log читает журнал: `/log print without-paging` (с фильтром по теме из белого списка); вывод не сохраняется.
// Возвращает последние req.Lines строк. Формат строк журнала на RouterOS 6 и 7 не разбирается — строки показываются как
// есть (после очистки управляющих символов).
func (c *Client) Log(ctx context.Context, t Target, req domain.LogRequest) (LogResult, error) {
	cmd := "/log print without-paging"
	if req.Topic != "" {
		cmd += ` where topics~"` + req.Topic + `"`
	}
	var lines []string
	res, err := c.session(ctx, t, c.cfg.SessionTimeout+c.cfg.DialTimeout, func(ctx context.Context, client *ssh.Client, _ *Result) error {
		o, _, err := c.execWith(ctx, client, cmd, c.cfg.MaxOutput*4, c.cfg.CmdTimeout)
		if err != nil {
			return err
		}
		out := CleanOutput(o)
		if routerFailure(out) != failNone {
			return &Error{Code: CodeCommandFailed}
		}
		for _, ln := range strings.Split(out, "\n") {
			if ln = domain.CleanLogLine(ln); ln != "" {
				lines = append(lines, ln)
			}
		}
		if len(lines) > req.Lines {
			lines = lines[len(lines)-req.Lines:]
		}
		return nil
	})
	return LogResult{Result: res, Lines: lines}, err
}
