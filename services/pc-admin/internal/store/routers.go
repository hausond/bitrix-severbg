package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"modernc.org/sqlite"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/secretbox"
)

// Ошибки реестра роутеров.
var (
	// ErrRouterNotFound — роутера с таким id нет.
	ErrRouterNotFound = errors.New("роутер не найден")
	// ErrRouterDuplicate — роутер с таким адресом и портом уже есть.
	ErrRouterDuplicate = errors.New("роутер с таким адресом и портом уже есть")
	// ErrNoPendingHostKey — у роутера нет ожидающего принятия отпечатка ключа.
	ErrNoPendingHostKey = errors.New("у роутера нет ожидающего принятия отпечатка ключа")
	// ErrNoRouterAccess — у роутера нет доступа по ключу.
	ErrNoRouterAccess = errors.New("у роутера нет доступа по ключу")
	// ErrFingerprintMismatch — присланный отпечаток не совпал с предъявленным роутером.
	ErrFingerprintMismatch = errors.New("отпечаток не совпал с предъявленным роутером")
)

// Пароль роутера (routers.password_enc) — шифрованное значение «v1:…» (secretbox, как пароль машины). Открытый
// пароль читает только RouterPassword — в момент SSH-входа; в domain.Router пароля нет.

const routerSelect = `SELECT routers.id, name, host, port, routers.username, password_enc IS NOT NULL, credentials_updated_at,
	host_key_fingerprint, host_key_pending, legacy_ssh, state, paused_reason, last_attempt_at, routers.last_ok_at,
	routers.last_error_code, last_error_detail, identity, board_name, model, ros_version, uptime_seconds, created_at, updated_at,
	COALESCE(c.clients, 0), COALESCE(c.active_clients, 0), COALESCE(c.neighbors, 0), c.finished_at, c.result,
	read_only, a.username, a.key_type, a.fingerprint, a.installed_at, a.restrict_state, a.restrict_until,
	routers.poll_enabled, p.last_polled_at, p.next_due_at, p.last_error_code, COALESCE(ma.enabled, 0)
	FROM routers LEFT JOIN router_collect_runs c ON c.router_id = routers.id
	LEFT JOIN router_access a ON a.router_id = routers.id
	LEFT JOIN router_poll_state p ON p.router_id = routers.id
	LEFT JOIN router_maint_access ma ON ma.router_id = routers.id`

func scanRouter(row rowScanner) (domain.Router, error) {
	var (
		r                                                          domain.Router
		pwSet, legacy                                              int
		credAt, fp, pending, paused, attempt, okAt, errCode, errDt sql.NullString
		identity, board, model, ver                                sql.NullString
		uptime                                                     sql.NullInt64
		created, updated                                           string
		collectedAt, collectResult                                 sql.NullString
		readOnly                                                   int
		accUser, accType, accFP, accAt, accState, accUntil         sql.NullString
		pollOn                                                     int
		polledAt, nextDue, pollErr                                 sql.NullString
		maint                                                      int
	)
	if err := row.Scan(&r.ID, &r.Name, &r.Host, &r.Port, &r.Username, &pwSet, &credAt, &fp, &pending, &legacy, &r.State,
		&paused, &attempt, &okAt, &errCode, &errDt, &identity, &board, &model, &ver, &uptime, &created, &updated,
		&r.ClientsCount, &r.ActiveClientsCount, &r.NeighborsCount, &collectedAt, &collectResult,
		&readOnly, &accUser, &accType, &accFP, &accAt, &accState, &accUntil, &pollOn, &polledAt, &nextDue, &pollErr, &maint); err != nil {
		return domain.Router{}, err
	}
	r.PasswordSet, r.LegacySSH, r.ReadOnly = pwSet == 1, legacy == 1, readOnly == 1
	r.PollEnabled, r.PollErrorCode = pollOn == 1, pollErr.String
	if accUser.Valid {
		acc := domain.RouterAccess{Username: accUser.String, KeyType: accType.String, Fingerprint: accFP.String, RestrictState: accState.String}
		t, perr := time.Parse(time.RFC3339Nano, accAt.String)
		if perr != nil {
			return domain.Router{}, fmt.Errorf("чтение роутера: время установки доступа: %w", perr)
		}
		acc.InstalledAt = t
		if accUntil.Valid {
			u, perr := time.Parse(time.RFC3339Nano, accUntil.String)
			if perr != nil {
				return domain.Router{}, fmt.Errorf("чтение роутера: срок ограничения: %w", perr)
			}
			acc.RestrictUntil = &u
		}
		acc.Maintenance = maint == 1
		r.Access = &acc
	}
	r.HostKeyFingerprint, r.HostKeyPending, r.PausedReason = fp.String, pending.String, paused.String
	r.LastErrorCode, r.LastErrorDetail = errCode.String, errDt.String
	r.CollectResult = collectResult.String
	r.Identity, r.BoardName, r.Model, r.ROSVersion = identity.String, board.String, model.String, ver.String
	if uptime.Valid {
		v := uptime.Int64
		r.UptimeSeconds = &v
	}
	var err error
	for _, f := range []struct {
		src sql.NullString
		dst **time.Time
	}{{credAt, &r.CredentialsUpdatedAt}, {attempt, &r.LastAttemptAt}, {okAt, &r.LastOKAt}, {collectedAt, &r.LastCollectedAt},
		{polledAt, &r.LastPolledAt}, {nextDue, &r.NextDueAt}} {
		if !f.src.Valid {
			continue
		}
		t, perr := time.Parse(time.RFC3339Nano, f.src.String)
		if perr != nil {
			return domain.Router{}, fmt.Errorf("чтение роутера: время: %w", perr)
		}
		*f.dst = &t
	}
	if r.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return domain.Router{}, fmt.Errorf("чтение роутера: created_at: %w", err)
	}
	if r.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated); err != nil {
		return domain.Router{}, fmt.Errorf("чтение роутера: updated_at: %w", err)
	}
	return r, nil
}

func mapRouterWriteError(err error) error {
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqliteConstraintUnique {
		return ErrRouterDuplicate
	}
	return fmt.Errorf("запись роутера: %w", err)
}

// sealRouterPassword — значение столбца password_enc для открытого пароля: непригодный (пустой, короче минимума)
// пароль не сохраняется (пустая строка, в SQL NULL); без ключа шифрования — ErrSecretsDisabled.
func (s *Store) sealRouterPassword(p domain.Secret) (string, error) {
	if !domain.UsablePassword(p) {
		return "", nil
	}
	if s.box == nil {
		return "", ErrSecretsDisabled
	}
	return s.box.Seal(p.Reveal())
}

// RouterPassword возвращает открытый пароль роутера для SSH-входа. Пусто — пароль не задан. Без ключа шифрования —
// ErrSecretsDisabled, с повреждением или другим ключом — secretbox.ErrInvalid.
func (s *Store) RouterPassword(ctx context.Context, id string) (domain.Secret, error) {
	var enc sql.NullString
	err := s.db.QueryRowContext(ctx, "SELECT password_enc FROM routers WHERE id = ?", id).Scan(&enc)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", ErrRouterNotFound
	case err != nil:
		return "", fmt.Errorf("пароль роутера: %w", err)
	case !enc.Valid || enc.String == "":
		return "", nil
	case s.box == nil:
		return "", ErrSecretsDisabled
	case !secretbox.IsSealed(enc.String):
		return "", secretbox.ErrInvalid
	}
	plain, err := s.box.Open(enc.String)
	if err != nil {
		return "", err
	}
	return domain.Secret(plain), nil
}

// CreateRouter добавляет роутер и пишет аудит в одной транзакции. Состояние ставит хранилище: пароль годится —
// unchecked, иначе no_password (пароль не сохраняется). Занятая пара адрес+порт — ErrRouterDuplicate.
func (s *Store) CreateRouter(ctx context.Context, r domain.Router, pw domain.Secret, a domain.AuditRecord) error {
	enc, err := s.sealRouterPassword(pw)
	if err != nil {
		return err
	}
	state := domain.RouterNoPass
	var credAt any
	if enc != "" {
		state, credAt = domain.RouterUnchecked, formatTime(r.CreatedAt)
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO routers
			(id, name, host, port, username, password_enc, credentials_updated_at, legacy_ssh, state, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ID, r.Name, r.Host, r.Port, r.Username, nullString(enc), credAt, boolInt(r.LegacySSH), state,
			formatTime(r.CreatedAt), formatTime(r.UpdatedAt)); err != nil {
			return mapRouterWriteError(err)
		}
		return appendAudit(ctx, tx, a, r.ID, r.CreatedAt)
	})
}

// GetRouter возвращает роутер; нет такого — ErrRouterNotFound.
func (s *Store) GetRouter(ctx context.Context, id string) (domain.Router, error) {
	return getRouter(ctx, s.db, id)
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func getRouter(ctx context.Context, q queryRower, id string) (domain.Router, error) {
	r, err := scanRouter(q.QueryRowContext(ctx, routerSelect+" WHERE routers.id = ?", id))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.Router{}, ErrRouterNotFound
	case err != nil:
		return domain.Router{}, fmt.Errorf("чтение роутера: %w", err)
	}
	return r, nil
}

// RouterFilter — условия списка роутеров. AfterID — курсор (роутеры с большим id); Query — подстрока в названии и
// адресе без учёта регистра.
type RouterFilter struct {
	State   string
	Query   string
	AfterID string
	Limit   int
}

// ListRouters возвращает роутеры по возрастанию id (UUIDv7 — порядок добавления), не больше Limit.
func (s *Store) ListRouters(ctx context.Context, f RouterFilter) ([]domain.Router, error) {
	q := strings.ToLower(strings.TrimSpace(f.Query))
	rows, err := s.db.QueryContext(ctx, routerSelect+` WHERE routers.id > ? AND (? = '' OR state = ?) ORDER BY routers.id`,
		f.AfterID, f.State, f.State)
	if err != nil {
		return nil, fmt.Errorf("список роутеров: %w", err)
	}
	defer rows.Close()
	var out []domain.Router
	for rows.Next() {
		r, err := scanRouter(rows)
		if err != nil {
			return nil, fmt.Errorf("список роутеров: %w", err)
		}
		if q != "" && !strings.Contains(strings.ToLower(r.Name), q) && !strings.Contains(r.Host, q) {
			continue
		}
		out = append(out, r)
		if f.Limit > 0 && len(out) >= f.Limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("список роутеров: %w", err)
	}
	return out, nil
}

// UpdateRouter меняет поля роутера и пишет аудит в одной транзакции. Смена адреса или порта сбрасывает запомненный
// и ожидающий отпечатки (это, возможно, другой роутер) и снимает паузу host_key_mismatch; пауза auth_failed остаётся.
func (s *Store) UpdateRouter(ctx context.Context, id string, p domain.RouterPatch, now time.Time, a domain.AuditRecord) (domain.Router, error) {
	var out domain.Router
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := getRouter(ctx, tx, id)
		if err != nil {
			return err
		}
		sets, args := []string{"updated_at = ?"}, []any{formatTime(now)}
		add := func(col string, v any) { sets, args = append(sets, col+" = ?"), append(args, v) }
		if p.Name != nil {
			add("name", *p.Name)
		}
		moved := false
		if p.Host != nil && *p.Host != cur.Host {
			add("host", *p.Host)
			moved = true
		}
		if p.Port != nil && *p.Port != cur.Port {
			add("port", *p.Port)
			moved = true
		}
		if p.LegacySSH != nil {
			add("legacy_ssh", boolInt(*p.LegacySSH))
		}
		if p.ReadOnly != nil {
			add("read_only", boolInt(*p.ReadOnly))
		}
		if moved {
			sets = append(sets, "host_key_fingerprint = NULL", "host_key_pending = NULL")
			if cur.State == domain.RouterPaused && cur.PausedReason == domain.RouterPauseHostKeyMismatch {
				sets = append(sets, "state = 'unchecked'", "paused_reason = NULL", "last_error_code = NULL", "last_error_detail = NULL")
			}
		}
		args = append(args, id)
		if _, err := tx.ExecContext(ctx, "UPDATE routers SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...); err != nil {
			return mapRouterWriteError(err)
		}
		if p.PollEnabled != nil {
			if _, err := setPollEnabled(ctx, tx, id, *p.PollEnabled, now); err != nil {
				return err
			}
		}
		if err := appendAudit(ctx, tx, a, id, now); err != nil {
			return err
		}
		out, err = getRouter(ctx, tx, id)
		return err
	})
	return out, err
}

// DeleteRouter удаляет роутер (вместе с шифрованным паролем) и пишет аудит в одной транзакции.
func (s *Store) DeleteRouter(ctx context.Context, id string, now time.Time, a domain.AuditRecord) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM routers WHERE id = ?", id)
		if err != nil {
			return fmt.Errorf("удаление роутера: %w", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrRouterNotFound
		}
		return appendAudit(ctx, tx, a, id, now)
	})
}

// credentialsSQL — часть UPDATE при смене учётных данных. passwordSet — пароль в запросе присутствует (иначе меняется
// только логин). Годный пароль (enc != "") — шифрованное значение и состояние unchecked (кроме паузы host_key_mismatch:
// она к паролю не относится); негодный — пароль стирается, состояние no_password, пауза снимается. Только логин —
// пароль остаётся; если он задан, роутер возвращается в unchecked (неверный логин мог быть причиной паузы), иначе
// состояние не меняется. Возвращает выражения SET и аргументы.
func credentialsSQL(cur domain.Router, username *string, passwordSet bool, enc string, now time.Time) ([]string, []any) {
	sets := []string{"credentials_updated_at = ?", "updated_at = ?"}
	args := []any{formatTime(now), formatTime(now)}
	if username != nil {
		sets, args = append(sets, "username = ?"), append(args, *username)
	}
	reset := []string{"state = 'unchecked'", "paused_reason = NULL", "last_error_code = NULL", "last_error_detail = NULL"}
	keepPause := cur.State == domain.RouterPaused && cur.PausedReason == domain.RouterPauseHostKeyMismatch
	switch {
	case passwordSet && enc == "":
		return append(sets, "password_enc = NULL", "state = 'no_password'", "paused_reason = NULL"), args
	case passwordSet:
		sets, args = append(sets, "password_enc = ?"), append(args, enc)
		if !keepPause {
			sets = append(sets, reset...)
		}
	case cur.PasswordSet && !keepPause:
		sets = append(sets, reset...)
	}
	return sets, args
}

// SetRouterCredentials меняет логин (nil — прежний) и пароль (nil — прежний) и пишет аудит в одной транзакции. Пароль
// не годится (пустой, короче минимума) — старый стирается, состояние no_password. Без ключа шифрования для годного
// пароля — ErrSecretsDisabled.
func (s *Store) SetRouterCredentials(ctx context.Context, id string, username *string, pw *domain.Secret, now time.Time,
	a domain.AuditRecord) (domain.Router, error) {
	var enc string
	if pw != nil {
		var err error
		if enc, err = s.sealRouterPassword(*pw); err != nil {
			return domain.Router{}, err
		}
	}
	var out domain.Router
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := getRouter(ctx, tx, id)
		if err != nil {
			return err
		}
		sets, args := credentialsSQL(cur, username, pw != nil, enc, now)
		args = append(args, id)
		if _, err := tx.ExecContext(ctx, "UPDATE routers SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...); err != nil {
			return fmt.Errorf("учётные данные роутера: %w", err)
		}
		// Новые учётные данные администратора означают возврат ко входу по паролю: доступ по ключу снимается
		// (закрытый ключ остаётся в каталоге ключей до следующей установки).
		if _, err := tx.ExecContext(ctx, "DELETE FROM router_access WHERE router_id = ?", id); err != nil {
			return fmt.Errorf("учётные данные роутера: %w", err)
		}
		if err := appendAudit(ctx, tx, a, id, now); err != nil {
			return err
		}
		out, err = getRouter(ctx, tx, id)
		return err
	})
	return out, err
}

// MarkRouterAttempt записывает время попытки подключения (до самого подключения: даже оборванная попытка
// учитывается минимальным интервалом).
func (s *Store) MarkRouterAttempt(ctx context.Context, id string, now time.Time) error {
	res, err := s.db.ExecContext(ctx, "UPDATE routers SET last_attempt_at = ? WHERE id = ?", formatTime(now), id)
	if err != nil {
		return fmt.Errorf("попытка проверки роутера: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrRouterNotFound
	}
	return nil
}

// SaveRouterCheck записывает итог проверки связи и аудит в одной транзакции:
//   - удача: состояние ok, пауза снята, сведения о роутере обновлены;
//   - auth_failed: пауза auth_failed (без повторов), host_key_mismatch: пауза host_key_mismatch и предъявленный
//     отпечаток в host_key_pending;
//   - secrets_unavailable: только код ошибки (состояние не меняется: к роутеру не подключались);
//   - прочие коды: состояние unreachable.
//
// Первый удачный вход запоминает отпечаток (TOFU) с аудитом router_host_key_pinned. Роутер удалён во время
// проверки — ErrRouterNotFound.
func (s *Store) SaveRouterCheck(ctx context.Context, id string, o domain.RouterCheckOutcome, now time.Time, a domain.AuditRecord) (domain.Router, error) {
	var out domain.Router
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		pc, err := s.newPollCtx(ctx, tx, id, now)
		if err != nil {
			return err
		}
		if err := saveRouterOutcome(ctx, tx, id, o, now, a); err != nil {
			return err
		}
		if err := outcomeEvents(ctx, tx, pc, o); err != nil {
			return err
		}
		out, err = getRouter(ctx, tx, id)
		return err
	})
	return out, err
}

// saveRouterOutcome — общая часть записи итога проверки связи и сбора: состояние роутера, запоминание отпечатка и
// аудит (одна запись a; плюс router_host_key_pinned при первом удачном входе). Работает в транзакции вызывающего.
func saveRouterOutcome(ctx context.Context, tx *sql.Tx, id string, o domain.RouterCheckOutcome, now time.Time, a domain.AuditRecord) error {
	cur, err := getRouter(ctx, tx, id)
	if err != nil {
		return err
	}
	sets, args := []string{"updated_at = ?"}, []any{formatTime(now)}
	add := func(expr string, v ...any) { sets, args = append(sets, expr), append(args, v...) }
	pinned := false
	if o.Authenticated && o.Fingerprint != "" && cur.HostKeyFingerprint == "" {
		add("host_key_fingerprint = ?", o.Fingerprint)
		pinned = true
	}
	switch {
	case o.OK:
		add("state = 'ok'")
		add("paused_reason = NULL")
		add("last_ok_at = ?", formatTime(now))
		add("last_error_code = NULL")
		add("last_error_detail = NULL")
		add("host_key_pending = NULL")
		add("identity = ?", nullString(o.Identity))
		add("board_name = ?", nullString(o.BoardName))
		add("model = ?", nullString(o.Model))
		add("ros_version = ?", nullString(o.ROSVersion))
		add("uptime_seconds = ?", nullInt(o.UptimeSeconds))
	case o.ErrorCode == domain.RouterErrNoKey:
		add("last_error_code = ?", o.ErrorCode)
		add("last_error_detail = NULL")
	case o.ErrorCode == domain.RouterErrAuthFailed:
		add("state = 'paused'")
		add("paused_reason = 'auth_failed'")
		add("last_error_code = ?", o.ErrorCode)
		add("last_error_detail = NULL")
	case o.ErrorCode == domain.RouterErrHostKeyMismatch:
		add("state = 'paused'")
		add("paused_reason = 'host_key_mismatch'")
		add("last_error_code = ?", o.ErrorCode)
		add("last_error_detail = NULL")
		add("host_key_pending = ?", nullString(o.Fingerprint))
	default:
		add("state = 'unreachable'")
		add("paused_reason = NULL")
		add("last_error_code = ?", o.ErrorCode)
		add("last_error_detail = ?", nullString(o.ErrorDetail))
	}
	args = append(args, id)
	if _, err := tx.ExecContext(ctx, "UPDATE routers SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...); err != nil {
		return fmt.Errorf("итог проверки роутера: %w", err)
	}
	// Пустое действие — запись аудита не нужна (удачный плановый опрос исправного роутера).
	if a.Action != "" {
		if err := appendAudit(ctx, tx, a, id, now); err != nil {
			return err
		}
	}
	if pinned {
		p := a
		p.Action, p.Result, p.Detail = domain.ActionRouterHostKeyPinned, domain.ResultOK, ""
		if err := appendAudit(ctx, tx, p, id, now); err != nil {
			return err
		}
	}
	return nil
}

func nullInt(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

// AcceptRouterHostKey принимает ожидающий отпечаток ключа роутера: он становится запомненным, пауза
// host_key_mismatch снимается. Нет ожидающего — ErrNoPendingHostKey, другой отпечаток — ErrFingerprintMismatch.
func (s *Store) AcceptRouterHostKey(ctx context.Context, id, fingerprint string, now time.Time, a domain.AuditRecord) (domain.Router, error) {
	var out domain.Router
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := getRouter(ctx, tx, id)
		if err != nil {
			return err
		}
		switch {
		case cur.HostKeyPending == "":
			return ErrNoPendingHostKey
		case cur.HostKeyPending != fingerprint:
			return ErrFingerprintMismatch
		}
		sets := []string{"host_key_fingerprint = ?", "host_key_pending = NULL", "updated_at = ?"}
		args := []any{fingerprint, formatTime(now)}
		if cur.State == domain.RouterPaused && cur.PausedReason == domain.RouterPauseHostKeyMismatch {
			sets = append(sets, "state = 'unchecked'", "paused_reason = NULL", "last_error_code = NULL", "last_error_detail = NULL")
		}
		args = append(args, id)
		if _, err := tx.ExecContext(ctx, "UPDATE routers SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...); err != nil {
			return fmt.Errorf("принятие отпечатка роутера: %w", err)
		}
		if err := appendAudit(ctx, tx, a, id, now); err != nil {
			return err
		}
		out, err = getRouter(ctx, tx, id)
		return err
	})
	return out, err
}

// ImportRouters применяет проверенные строки импорта одной транзакцией. Существующая пара адрес+порт пропускается;
// update — обновляются название, логин (если указан в файле) и пароль (если пригоден: заглушка существующий пароль не
// стирает). dryRun — только подсчёт, ничего не пишется (ключ шифрования не нужен). Годный пароль без ключа шифрования
// при записи — ErrSecretsDisabled до любых изменений. audit строит запись аудита по итогу; при dryRun аудита нет.
func (s *Store) ImportRouters(ctx context.Context, rows []domain.RouterImportRow, defaultUser string, dryRun, update bool,
	now time.Time, newID func() string, audit func(domain.RouterImportOutcome) domain.AuditRecord) (domain.RouterImportOutcome, error) {
	sealed := make([]string, len(rows))
	if !dryRun {
		for i, r := range rows {
			enc, err := s.sealRouterPassword(r.Password)
			if err != nil {
				return domain.RouterImportOutcome{}, err
			}
			sealed[i] = enc
		}
	}
	var out domain.RouterImportOutcome
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		out = domain.RouterImportOutcome{}
		for i, r := range rows {
			id, err := importMatch(ctx, tx, r)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				out.Created++
				if dryRun {
					continue
				}
				if err := insertImported(ctx, tx, r, sealed[i], defaultUser, now, newID()); err != nil {
					return err
				}
			case err != nil:
				return fmt.Errorf("импорт роутеров: %w", err)
			case !update:
				out.Skipped++
			default:
				out.Updated++
				if dryRun {
					continue
				}
				if err := updateImported(ctx, tx, id, r, sealed[i], now); err != nil {
					return err
				}
			}
		}
		if dryRun {
			return nil
		}
		return appendAudit(ctx, tx, audit(out), "", now)
	})
	return out, err
}

// importMatch ищет существующий роутер строки импорта: сначала по паре адрес+порт, затем — единственный роутер с тем
// же адресом и другим портом (порт при импорте задаётся константой, а раньше мог быть портом Winbox из таблицы), чтобы
// импорт не плодил дубли. Нет совпадения — sql.ErrNoRows.
func importMatch(ctx context.Context, tx *sql.Tx, r domain.RouterImportRow) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, "SELECT id FROM routers WHERE host = ? AND port = ?", r.Host, r.Port).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*), coalesce(max(id), '') FROM routers WHERE host = ?", r.Host).Scan(&n, &id); err != nil {
		return "", err
	}
	if n != 1 {
		return "", sql.ErrNoRows
	}
	return id, nil
}

func insertImported(ctx context.Context, tx *sql.Tx, r domain.RouterImportRow, enc, defaultUser string, now time.Time, id string) error {
	user := r.Username
	if user == "" {
		user = defaultUser
	}
	state := domain.RouterNoPass
	var credAt any
	if enc != "" {
		state, credAt = domain.RouterUnchecked, formatTime(now)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO routers
		(id, name, host, port, username, password_enc, credentials_updated_at, state, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, r.Name, r.Host, r.Port, user, nullString(enc), credAt, state, formatTime(now), formatTime(now)); err != nil {
		return mapRouterWriteError(err)
	}
	return nil
}

func updateImported(ctx context.Context, tx *sql.Tx, id string, r domain.RouterImportRow, enc string, now time.Time) error {
	cur, err := getRouter(ctx, tx, id)
	if err != nil {
		return err
	}
	sets, args := []string{"name = ?", "updated_at = ?"}, []any{r.Name, formatTime(now)}
	var user *string
	if r.Username != "" {
		user = &r.Username
	}
	switch {
	case enc != "":
		cs, ca := credentialsSQL(cur, user, true, enc, now)
		sets, args = cs, ca
		sets, args = append(sets, "name = ?"), append(args, r.Name)
	case user != nil && *user != cur.Username:
		// Логин сменился, пароля в файле нет: учётные данные другие — пауза auth_failed снимается.
		sets, args = append(sets, "username = ?", "credentials_updated_at = ?"), append(args, *user, formatTime(now))
		if cur.State == domain.RouterPaused && cur.PausedReason == domain.RouterPauseAuthFailed {
			sets = append(sets, "state = 'unchecked'", "paused_reason = NULL", "last_error_code = NULL", "last_error_detail = NULL")
		}
	}
	if cur.Port != r.Port {
		sets, args = append(sets, "port = ?"), append(args, r.Port)
	}
	args = append(args, id)
	if _, err := tx.ExecContext(ctx, "UPDATE routers SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...); err != nil {
		return mapRouterWriteError(err)
	}
	return nil
}
