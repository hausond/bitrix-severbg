package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// SaveRouterCollect записывает итог сбора устройств одной транзакцией: состояние роутера (как при проверке связи),
// аудит, снимок (если он есть — заменяется целиком) и строку последнего прогона. Снимок nil — прежний остаётся
// нетронутым, размеры и время снимка в строке прогона берутся из прежней. Роутер удалён во время сбора —
// ErrRouterNotFound (ничего не записано). Если сбор выполнил планировщик (c.Poll != nil), в той же транзакции
// записываются расписание, снимок конфигурации и события; для роутера с включённым опросом события создаются и при
// сборе по запросу человека. Снимок конфигурации без ключа шифрования — ErrSecretsDisabled до любых изменений.
func (s *Store) SaveRouterCollect(ctx context.Context, id string, c domain.RouterCollectSave, now time.Time, a domain.AuditRecord) (domain.Router, domain.CollectRun, error) {
	var (
		out domain.Router
		run = c.Run
		enc string
	)
	run.RouterID = id
	if c.Poll != nil && c.Poll.Config != nil {
		if s.box == nil {
			return domain.Router{}, domain.CollectRun{}, ErrSecretsDisabled
		}
		var err error
		if enc, err = s.box.Seal(c.Poll.Config.Content); err != nil {
			return domain.Router{}, domain.CollectRun{}, err
		}
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		pc, err := s.newPollCtx(ctx, tx, id, now)
		if err != nil {
			return err
		}
		if err := saveRouterOutcome(ctx, tx, id, c.Outcome, now, a); err != nil {
			return err
		}
		if err := outcomeEvents(ctx, tx, pc, c.Outcome); err != nil {
			return err
		}
		prev, err := getCollectRun(ctx, tx, id)
		if err != nil && !errors.Is(err, ErrNoCollectRun) {
			return err
		}
		run.SnapshotAt, run.Clients, run.ActiveClients, run.Neighbors = prev.SnapshotAt, prev.Clients, prev.ActiveClients, prev.Neighbors
		run.Truncated = prev.Truncated
		replaced := false
		if c.Snapshot != nil {
			diff, err := replaceSnapshot(ctx, tx, id, *c.Snapshot, now, pc.mon, pc.watching && pc.ps.DevicesArmed)
			if err != nil {
				return err
			}
			if err := deviceEvents(ctx, tx, pc, diff); err != nil {
				return err
			}
			replaced = true
			at := now
			run.SnapshotAt = &at
			run.Clients, run.ActiveClients = c.Snapshot.CountClients()
			run.Neighbors, run.Truncated = len(c.Snapshot.Neighbors), c.Snapshot.Truncated
		}
		if err := putCollectRun(ctx, tx, run); err != nil {
			return err
		}
		if err := replaceSections(ctx, tx, id, c.Sections, now); err != nil {
			return err
		}
		if err := servicesEvents(ctx, tx, pc, c.Sections); err != nil {
			return err
		}
		if c.Poll != nil {
			configSaved := false
			if c.Poll.Config != nil && c.Outcome.OK {
				_, info, err := putConfig(ctx, tx, id, *c.Poll.Config, enc, now)
				if err != nil {
					return err
				}
				if err := configEvent(ctx, tx, pc, c.Poll.Config.Reason, info.created, info.hadPrev); err != nil {
					return err
				}
				configSaved = true
			}
			if err := savePoll(ctx, tx, pc, *c.Poll, c.Outcome, replaced, len(c.Sections) > 0, configSaved); err != nil {
				return err
			}
		}
		out, err = getRouter(ctx, tx, id)
		return err
	})
	return out, run, err
}

// replaceSnapshot записывает устройства и соседей роутера. Устройство, которого нет в новом снимке, не удаляется:
// present = 0 и gone_at — когда оно впервые не нашлось (last_collected_at остаётся временем последнего присутствия);
// запись старше mon.ClientKeep удаляется. Вернувшееся устройство снова present = 1. first_seen_at сохраняется.
// compare — сравнить с прежним снимком и вернуть события (первый снимок после включения опроса ничего не сравнивает).
func replaceSnapshot(ctx context.Context, tx *sql.Tx, id string, snap domain.RouterSnapshot, now time.Time, mon MonitorConfig, compare bool) (domain.DeviceDiff, error) {
	var diff domain.DeviceDiff
	if compare {
		views, err := previousViews(ctx, tx, id)
		if err != nil {
			return domain.DeviceDiff{}, err
		}
		diff = domain.DiffDevices(views, snap.Clients, now, mon.GoneAfter)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE router_clients SET present = 0, gone_at = ? WHERE router_id = ? AND present = 1",
		formatTime(now), id); err != nil {
		return domain.DeviceDiff{}, fmt.Errorf("снимок роутера: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM router_neighbors WHERE router_id = ?", id); err != nil {
		return domain.DeviceDiff{}, fmt.Errorf("снимок роутера: %w", err)
	}
	ins, err := tx.PrepareContext(ctx, `INSERT INTO router_clients
		(router_id, mac, mac_key, lease_address, arp_address, ip_mismatch, hostname, hostname_lc, dhcp_status, dhcp_dynamic,
		 arp_status, interface, vid, sources, active, last_seen_router, is_router_interface, first_seen_at, last_collected_at,
		 dhcp_hostname, lease_comment, present, gone_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, NULL)
		ON CONFLICT (router_id, mac) DO UPDATE SET mac_key = excluded.mac_key, lease_address = excluded.lease_address,
		 arp_address = excluded.arp_address, ip_mismatch = excluded.ip_mismatch, hostname = excluded.hostname,
		 hostname_lc = excluded.hostname_lc, dhcp_status = excluded.dhcp_status, dhcp_dynamic = excluded.dhcp_dynamic,
		 arp_status = excluded.arp_status, interface = excluded.interface, vid = excluded.vid, sources = excluded.sources,
		 active = excluded.active, last_seen_router = excluded.last_seen_router,
		 is_router_interface = excluded.is_router_interface, last_collected_at = excluded.last_collected_at,
		 dhcp_hostname = excluded.dhcp_hostname, lease_comment = excluded.lease_comment, present = 1, gone_at = NULL`)
	if err != nil {
		return domain.DeviceDiff{}, fmt.Errorf("снимок роутера: %w", err)
	}
	defer ins.Close()
	for _, c := range snap.Clients {
		var vid any
		if c.VID != nil {
			vid = *c.VID
		}
		host := nullString(c.Hostname)
		var hostLC any
		if c.Hostname != "" {
			hostLC = strings.ToLower(c.Hostname)
		}
		if _, err := ins.ExecContext(ctx, id, c.MAC, domain.MACKey(c.MAC), nullString(c.LeaseAddress), nullString(c.ARPAddress),
			b2i(c.IPMismatch), host, hostLC, nullString(c.DHCPStatus), b2i(c.DHCPDynamic), nullString(c.ARPStatus),
			nullString(c.Interface), vid, strings.Join(c.Sources, ","), b2i(c.Active), nullString(c.LastSeenRouter),
			b2i(c.IsRouterIface), formatTime(c.FirstSeenAt), formatTime(c.LastCollectedAt),
			nullString(c.DHCPHostname), nullString(c.LeaseComment)); err != nil {
			return domain.DeviceDiff{}, fmt.Errorf("снимок роутера: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM router_clients WHERE router_id = ? AND present = 0 AND last_collected_at < ?",
		id, formatTime(now.Add(-mon.ClientKeep))); err != nil {
		return domain.DeviceDiff{}, fmt.Errorf("снимок роутера: %w", err)
	}
	// Вернувшиеся устройства и устройства, которых уже нет в базе, больше не «пропали».
	if _, err := tx.ExecContext(ctx, `UPDATE router_events SET open = 0, closed_at = ?
		WHERE router_id = ? AND kind = ? AND open = 1 AND (subject IN
		 (SELECT mac FROM router_clients WHERE router_id = ? AND present = 1)
		 OR subject NOT IN (SELECT mac FROM router_clients WHERE router_id = ?))`,
		formatTime(now), id, domain.EventDeviceGone, id, id); err != nil {
		return domain.DeviceDiff{}, fmt.Errorf("снимок роутера: %w", err)
	}
	nb, err := tx.PrepareContext(ctx, `INSERT INTO router_neighbors
		(router_id, mac, interface, address, identity, platform, board, version) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return domain.DeviceDiff{}, fmt.Errorf("снимок роутера: %w", err)
	}
	defer nb.Close()
	for _, n := range snap.Neighbors {
		if _, err := nb.ExecContext(ctx, id, n.MAC, n.Interface, nullString(n.Address), nullString(n.Identity),
			nullString(n.Platform), nullString(n.Board), nullString(n.Version)); err != nil {
			return domain.DeviceDiff{}, fmt.Errorf("снимок роутера: %w", err)
		}
	}
	return diff, nil
}

// previousViews читает прежние устройства роутера для сравнения со снимком.
func previousViews(ctx context.Context, tx *sql.Tx, id string) ([]domain.ClientView, error) {
	rows, err := tx.QueryContext(ctx, `SELECT mac, lease_address, arp_address, interface, present, last_collected_at, is_router_interface
		FROM router_clients WHERE router_id = ?`, id)
	if err != nil {
		return nil, fmt.Errorf("снимок роутера: %w", err)
	}
	defer rows.Close()
	var out []domain.ClientView
	for rows.Next() {
		var (
			v                 domain.ClientView
			lease, arp, iface sql.NullString
			present, local    int
			last              string
		)
		if err := rows.Scan(&v.MAC, &lease, &arp, &iface, &present, &last, &local); err != nil {
			return nil, fmt.Errorf("снимок роутера: %w", err)
		}
		v.IP = arp.String
		if v.IP == "" {
			v.IP = lease.String
		}
		v.Interface, v.Present, v.Local = iface.String, present == 1, local == 1
		if v.LastPresent, err = time.Parse(time.RFC3339Nano, last); err != nil {
			return nil, fmt.Errorf("снимок роутера: время: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("снимок роутера: %w", err)
	}
	return out, nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ErrNoCollectRun — сборов с роутера ещё не было.
var ErrNoCollectRun = errors.New("сборов с роутера ещё не было")

type sourceJSON struct {
	Source       string `json:"source"`
	Status       string `json:"status"`
	ErrorCode    string `json:"error_code,omitempty"`
	Records      int    `json:"records"`
	ParseSkipped int    `json:"parse_skipped"`
}

func putCollectRun(ctx context.Context, tx *sql.Tx, r domain.CollectRun) error {
	src := make([]sourceJSON, 0, len(r.Sources))
	for _, s := range r.Sources {
		src = append(src, sourceJSON{s.Source, s.Status, s.ErrorCode, s.Records, s.ParseSkipped})
	}
	js, err := json.Marshal(src)
	if err != nil {
		return fmt.Errorf("прогон сбора: %w", err)
	}
	var snapAt any
	if r.SnapshotAt != nil {
		snapAt = formatTime(*r.SnapshotAt)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO router_collect_runs
		(router_id, result, error_code, started_at, finished_at, snapshot_at, sources_json, clients, active_clients, neighbors,
		 parse_skipped, truncated) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (router_id) DO UPDATE SET result = excluded.result, error_code = excluded.error_code,
		 started_at = excluded.started_at, finished_at = excluded.finished_at, snapshot_at = excluded.snapshot_at,
		 sources_json = excluded.sources_json, clients = excluded.clients, active_clients = excluded.active_clients,
		 neighbors = excluded.neighbors, parse_skipped = excluded.parse_skipped, truncated = excluded.truncated`,
		r.RouterID, r.Result, nullString(r.ErrorCode), formatTime(r.StartedAt), formatTime(r.FinishedAt), snapAt, string(js),
		r.Clients, r.ActiveClients, r.Neighbors, r.ParseSkipped, b2i(r.Truncated))
	if err != nil {
		return fmt.Errorf("прогон сбора: %w", err)
	}
	return nil
}

// GetCollectRun возвращает последний прогон сбора роутера. Роутера нет — ErrRouterNotFound, сборов не было —
// ErrNoCollectRun.
func (s *Store) GetCollectRun(ctx context.Context, id string) (domain.CollectRun, error) {
	if _, err := getRouter(ctx, s.db, id); err != nil {
		return domain.CollectRun{}, err
	}
	return getCollectRun(ctx, s.db, id)
}

func getCollectRun(ctx context.Context, q queryRower, id string) (domain.CollectRun, error) {
	var (
		r                     domain.CollectRun
		errCode, snapAt       sql.NullString
		started, finished, js string
		trunc                 int
	)
	err := q.QueryRowContext(ctx, `SELECT result, error_code, started_at, finished_at, snapshot_at, sources_json, clients,
		active_clients, neighbors, parse_skipped, truncated FROM router_collect_runs WHERE router_id = ?`, id).
		Scan(&r.Result, &errCode, &started, &finished, &snapAt, &js, &r.Clients, &r.ActiveClients, &r.Neighbors, &r.ParseSkipped, &trunc)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.CollectRun{}, ErrNoCollectRun
	case err != nil:
		return domain.CollectRun{}, fmt.Errorf("прогон сбора: %w", err)
	}
	r.RouterID, r.ErrorCode, r.Truncated = id, errCode.String, trunc == 1
	if r.StartedAt, err = time.Parse(time.RFC3339Nano, started); err != nil {
		return domain.CollectRun{}, fmt.Errorf("прогон сбора: время: %w", err)
	}
	if r.FinishedAt, err = time.Parse(time.RFC3339Nano, finished); err != nil {
		return domain.CollectRun{}, fmt.Errorf("прогон сбора: время: %w", err)
	}
	if snapAt.Valid {
		t, err := time.Parse(time.RFC3339Nano, snapAt.String)
		if err != nil {
			return domain.CollectRun{}, fmt.Errorf("прогон сбора: время: %w", err)
		}
		r.SnapshotAt = &t
	}
	var src []sourceJSON
	if err := json.Unmarshal([]byte(js), &src); err != nil {
		return domain.CollectRun{}, fmt.Errorf("прогон сбора: источники: %w", err)
	}
	for _, x := range src {
		r.Sources = append(r.Sources, domain.SourceReport{Source: x.Source, Status: x.Status, ErrorCode: x.ErrorCode,
			Records: x.Records, ParseSkipped: x.ParseSkipped})
	}
	return r, nil
}

// ClientFilter — условия списков устройств. RouterID пуст — по всем роутерам (поиск). Источник, активность и поиск
// сочетаются через И; условия поиска (MAC, IP, имя) — через ИЛИ.
type ClientFilter struct {
	RouterID string
	Source   string
	Active   *bool
	// Interface — точное имя интерфейса; пусто — любой.
	Interface string
	// IncludeLocal — показывать собственные интерфейсы роутера (по умолчанию скрыты).
	IncludeLocal bool
	// Present — PresentYes (по умолчанию, пусто) только устройства из последнего снимка, PresentNo — только пропавшие,
	// PresentAny — все.
	Present string
	Search  domain.ClientSearch
	After   domain.ClientCursor
	Limit   int
}

// Значения ClientFilter.Present.
const (
	PresentYes = "true"
	PresentNo  = "false"
	PresentAny = "any"
)

// ClientHit — устройство и роутер, на котором оно найдено.
type ClientHit struct {
	RouterID   string
	RouterName string
	domain.RouterClient
}

// where собирает условия фильтра (без курсора).
func (f ClientFilter) where() ([]string, []any) {
	var (
		where = []string{"1 = 1"}
		args  []any
	)
	if f.RouterID != "" {
		where, args = append(where, "c.router_id = ?"), append(args, f.RouterID)
	}
	if f.Source != "" {
		where, args = append(where, "instr(',' || c.sources || ',', ?) > 0"), append(args, ","+f.Source+",")
	}
	if f.Active != nil {
		where, args = append(where, "c.active = ?"), append(args, b2i(*f.Active))
	}
	if f.Interface != "" {
		where, args = append(where, "c.interface = ?"), append(args, f.Interface)
	}
	if !f.IncludeLocal {
		where = append(where, "c.is_router_interface = 0")
	}
	switch f.Present {
	case PresentAny:
	case PresentNo:
		where = append(where, "c.present = 0")
	default:
		where = append(where, "c.present = 1")
	}
	if !f.Search.IsZero() {
		var ors []string
		if p := f.Search.IPPrefix; p != "" {
			hi := prefixUpper(p)
			ors = append(ors, "(c.arp_address >= ? AND c.arp_address < ?)", "(c.lease_address >= ? AND c.lease_address < ?)")
			args = append(args, p, hi, p, hi)
		}
		if m := f.Search.MACFragment; m != "" {
			ors, args = append(ors, "instr(c.mac_key, ?) > 0"), append(args, m)
		}
		if h := f.Search.Hostname; h != "" {
			ors, args = append(ors, "instr(c.hostname_lc, ?) > 0"), append(args, h)
		}
		where = append(where, "("+strings.Join(ors, " OR ")+")")
	}
	return where, args
}

// CountRouterClients — сколько устройств подходит под условия (курсор и Limit не учитываются). Роутера нет —
// ErrRouterNotFound (когда задан RouterID).
func (s *Store) CountRouterClients(ctx context.Context, f ClientFilter) (int, error) {
	if f.RouterID != "" {
		if _, err := getRouter(ctx, s.db, f.RouterID); err != nil {
			return 0, err
		}
	}
	where, args := f.where()
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM router_clients c WHERE "+strings.Join(where, " AND "), args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("число устройств: %w", err)
	}
	return n, nil
}

// ListRouterClients возвращает устройства по возрастанию (router_id, mac), не больше Limit. Роутера нет —
// ErrRouterNotFound (когда задан RouterID).
func (s *Store) ListRouterClients(ctx context.Context, f ClientFilter) ([]ClientHit, error) {
	if f.RouterID != "" {
		if _, err := getRouter(ctx, s.db, f.RouterID); err != nil {
			return nil, err
		}
	}
	where, args := f.where()
	if f.After.MAC != "" {
		where = append(where, "(c.router_id > ? OR (c.router_id = ? AND c.mac > ?))")
		args = append(args, f.After.RouterID, f.After.RouterID, f.After.MAC)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	q := `SELECT c.router_id, r.name, c.mac, c.lease_address, c.arp_address, c.ip_mismatch, c.hostname, c.dhcp_status,
		c.dhcp_dynamic, c.arp_status, c.interface, c.vid, c.sources, c.active, c.last_seen_router, c.is_router_interface,
		c.first_seen_at, c.last_collected_at, c.present, c.gone_at, c.dhcp_hostname, c.lease_comment
		FROM router_clients c JOIN routers r ON r.id = c.router_id WHERE ` + strings.Join(where, " AND ") +
		" ORDER BY c.router_id, c.mac LIMIT ?"
	rows, err := s.db.QueryContext(ctx, q, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("список устройств: %w", err)
	}
	defer rows.Close()
	var out []ClientHit
	for rows.Next() {
		var (
			h                                       ClientHit
			lease, arp, host, dst, ast, iface, seen sql.NullString
			dhost, lcomment, goneAt                 sql.NullString
			vid                                     sql.NullInt64
			sources, first, last                    string
			mism, dyn, act, local, present          int
		)
		if err := rows.Scan(&h.RouterID, &h.RouterName, &h.MAC, &lease, &arp, &mism, &host, &dst, &dyn, &ast, &iface, &vid,
			&sources, &act, &seen, &local, &first, &last, &present, &goneAt, &dhost, &lcomment); err != nil {
			return nil, fmt.Errorf("список устройств: %w", err)
		}
		h.LeaseAddress, h.ARPAddress, h.Hostname = lease.String, arp.String, host.String
		h.DHCPStatus, h.ARPStatus, h.Interface, h.LastSeenRouter = dst.String, ast.String, iface.String, seen.String
		h.IPMismatch, h.DHCPDynamic, h.Active, h.IsRouterIface = mism == 1, dyn == 1, act == 1, local == 1
		h.Present, h.DHCPHostname, h.LeaseComment = present == 1, dhost.String, lcomment.String
		if vid.Valid {
			v := int(vid.Int64)
			h.VID = &v
		}
		if sources != "" {
			h.Sources = strings.Split(sources, ",")
		}
		if h.FirstSeenAt, err = time.Parse(time.RFC3339Nano, first); err != nil {
			return nil, fmt.Errorf("список устройств: время: %w", err)
		}
		if h.LastCollectedAt, err = time.Parse(time.RFC3339Nano, last); err != nil {
			return nil, fmt.Errorf("список устройств: время: %w", err)
		}
		if goneAt.Valid {
			t, err := time.Parse(time.RFC3339Nano, goneAt.String)
			if err != nil {
				return nil, fmt.Errorf("список устройств: время: %w", err)
			}
			h.GoneAt = &t
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("список устройств: %w", err)
	}
	return out, nil
}

// prefixUpper — верхняя граница диапазона строк с данным началом: последний байт увеличивается на единицу.
func prefixUpper(p string) string {
	b := []byte(p)
	b[len(b)-1]++
	return string(b)
}

// ListRouterNeighbors возвращает соседей роутера по возрастанию (mac, interface). Роутера нет — ErrRouterNotFound.
func (s *Store) ListRouterNeighbors(ctx context.Context, id string) ([]domain.RouterNeighbor, error) {
	if _, err := getRouter(ctx, s.db, id); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT mac, interface, address, identity, platform, board, version
		FROM router_neighbors WHERE router_id = ? ORDER BY mac, interface`, id)
	if err != nil {
		return nil, fmt.Errorf("список соседей: %w", err)
	}
	defer rows.Close()
	var out []domain.RouterNeighbor
	for rows.Next() {
		var (
			n                             domain.RouterNeighbor
			addr, ident, plat, board, ver sql.NullString
		)
		if err := rows.Scan(&n.MAC, &n.Interface, &addr, &ident, &plat, &board, &ver); err != nil {
			return nil, fmt.Errorf("список соседей: %w", err)
		}
		n.Address, n.Identity, n.Platform, n.Board, n.Version = addr.String, ident.String, plat.String, board.String, ver.String
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("список соседей: %w", err)
	}
	return out, nil
}
