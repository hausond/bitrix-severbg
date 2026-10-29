package ipeye

// Веб-интерфейс ЛК IPEYE (ipeye_service/index.php) — для того, чего нет в API:
// создание псевдопользователя и выдача ему прав на камеры. Формат восстановлен по
// записям браузера и проверен на тестовых логинах (2026-10-26):
//
//   - вход — POST route=proc_login (login, pass, captcha=false), сессия — в куках.
//     Капчу ЛК требует только после неудачных входов: тогда клиент останавливается
//     (капча не обходится) и час не пробует войти; после отказа в пароле — 15 мин;
//   - без сессии любой route отдаёт HTML страницы входа — вход заново и повтор
//     (запрос не выполнен, повтор безопасен и для изменений);
//   - мастер псевдопользователя: route=proc_sub_user_add (новый) или
//     proc_sub_user_edit_multi (sub_user=<id>); step-1 и step-2 только проверяют
//     поля, step-3 сохраняет. Ответ — {danger, success, errorMessageArray};
//     success шага step-3 при создании — id нового псевдопользователя;
//   - права ставятся по id камер ЛК (не devcode): devices[] и
//     permissions[<раздел>][<право>]=1 — только переданным камерам, права на
//     остальные не меняются; groups[] без devices[] прав не даёт;
//   - СПЕЦИАЛЬНЫЕ ПРАВА (sub_admin_access, devices_add_access, devices_access,
//     accounting_access, balance_visibility): сервер смотрит только на наличие
//     поля — «sub_admin_access=0» ВКЛЮЧАЕТ право (проверено). Право выключено,
//     только если поля нет, и правка без этих полей снимает уже включённые.
//     Поэтому тело запроса собирается из белого списка полей, транспорт не
//     пропускает никакие другие, а после сохранения флаги перечитываются;
//   - email, comments, group_id и pass, не переданные в правке, не меняются.
//
// group_id в мастере — группа ПСЕВДОПОЛЬЗОВАТЕЛЕЙ (метка в списке ЛК: «users»,
// «Стрим», …), не группа камер; камер и специальных прав у групп нет (проверено).
// Новые жильцы получают группу из настроек (LKOptions.UserGroup), существующим
// группа не меняется.
//
// Персональные данные: ответы ЛК содержат логины, email и комментарии жильцов.
// Клиент читает только id, логин, группу и флаги; логины в логи и ошибки — через
// MaskLogin.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// DefaultLKURL — адрес веб-интерфейса ЛК.
const DefaultLKURL = "https://www.ipeye.ru/ipeye_service/index.php"

// Маршруты веб-ЛК.
const (
	lkRouteLoginPage   = "page_login"
	lkRouteLogin       = "proc_login"
	lkRouteUsers       = "proc_sub_users_list"
	lkRouteUserGroups  = "proc_sub_users_groups_table"
	lkRouteDevices     = "proc_sub_user_group_permissions_table"
	lkRouteAdd         = "proc_sub_user_add"
	lkRouteEdit        = "proc_sub_user_edit_multi"
	lkPermLive         = "permissions[online_play][online_play]"       // «Просмотр эфира»
	lkPermArchive      = "permissions[archive_alarms][archive_alarms]" // «Просмотр архива» (в API — arch_map и archive_alarms)
	lkMaxBody          = 32 << 20
	lkTablePage        = 500
	lkMaxTablePages    = 40
	lkCaptchaBackoff   = time.Hour
	lkDefaultLoginWait = 15 * time.Minute
)

// lkReadRoutes — маршруты, которые только читают (POST — из-за формата datatables).
var lkReadRoutes = map[string]bool{lkRouteLogin: true, lkRouteUsers: true, lkRouteUserGroups: true, lkRouteDevices: true}

// lkWriteFields — все поля, которые может нести запрос мастера. Специальных
// прав (см. комментарий пакета), email, pass_change, pass_email_recover и прочих
// разделов прав здесь нет и быть не должно.
var lkWriteFields = map[string]bool{
	"step": true, "sub_user": true, "group_id": true, "login": true, "pass": true, "comments": true,
	"groups[]": true, "devices[]": true, lkPermLive: true, lkPermArchive: true,
}

// lkLoginRe — логин псевдопользователя, который примет ЛК: 3–30 символов из
// латинских букв, цифр, «_» и «-».
var lkLoginRe = regexp.MustCompile(`^[A-Za-z0-9_-]{3,30}$`)

// lkPasswordRe — пароль псевдопользователя для ЛК: 3–16 таких же символов.
var lkPasswordRe = regexp.MustCompile(`^[A-Za-z0-9_-]{3,16}$`)

// ValidLKLogin — примет ли веб-ЛК такой логин нового псевдопользователя.
func ValidLKLogin(login string) bool { return lkLoginRe.MatchString(login) }

// LKOptions — настройки клиента веб-ЛК. Нулевые значения заменяются значениями по умолчанию.
type LKOptions struct {
	URL string
	// Login, Password — учётная запись ЛК (та же, что у API; секрет: только из окружения).
	Login, Password string
	// UserGroup — название группы псевдопользователей ЛК для новых жильцов;
	// пусто — «Без группы».
	UserGroup      string
	RateLimitRPS   float64       // по умолчанию 2
	RateLimitBurst int           // по умолчанию 1
	MaxAttempts    int           // попыток читающего запроса, по умолчанию 4
	RetryBaseDelay time.Duration // по умолчанию 1с
	RetryMaxDelay  time.Duration // по умолчанию 30с
	RequestTimeout time.Duration // по умолчанию 60с
	// LoginBackoff — пауза после отказа во входе (неверный пароль ЛК), чтобы
	// повторные попытки не привели к капче; по умолчанию 15 мин.
	LoginBackoff time.Duration
	// Live — боевой режим: изменения разрешены для любых логинов.
	Live bool
	// TestLogins — логины, которые можно менять и вне боевого режима.
	TestLogins []string
	Logger     *slog.Logger
	Transport  http.RoundTripper // для тестов; nil — http.DefaultTransport
	Now        func() time.Time
	// Observer вызывается после каждого HTTP-запроса к веб-ЛК: op — «метод route»
	// (для мастера — с шагом), err — итог (nil — успех). Логинов в op нет.
	Observer func(op string, err error)
}

func (o *LKOptions) setDefaults() {
	if o.URL == "" {
		o.URL = DefaultLKURL
	}
	if o.RateLimitRPS <= 0 {
		o.RateLimitRPS = 2
	}
	if o.RateLimitBurst <= 0 {
		o.RateLimitBurst = 1
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 4
	}
	if o.RetryBaseDelay <= 0 {
		o.RetryBaseDelay = time.Second
	}
	if o.RetryMaxDelay < o.RetryBaseDelay {
		o.RetryMaxDelay = max(30*time.Second, o.RetryBaseDelay)
	}
	if o.RequestTimeout <= 0 {
		o.RequestTimeout = 60 * time.Second
	}
	if o.LoginBackoff <= 0 {
		o.LoginBackoff = lkDefaultLoginWait
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Transport == nil {
		o.Transport = http.DefaultTransport
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Observer == nil {
		o.Observer = func(string, error) {}
	}
}

// LK — клиент веб-ЛК IPEYE. Безопасен для использования из нескольких горутин.
type LK struct {
	url     string
	http    *http.Client
	jar     http.CookieJar
	limiter *rate.Limiter
	opts    LKOptions
	log     *slog.Logger
	test    map[string]bool

	mu           sync.Mutex // сессия; вход под мьютексом
	loggedIn     bool
	blockedUntil time.Time // после отказа во входе — не входить до этого времени
	blockErr     *Error
}

// NewLK создаёт клиента веб-ЛК. Логин и пароль ЛК обязательны.
func NewLK(opts LKOptions) (*LK, error) {
	opts.setDefaults()
	if strings.TrimSpace(opts.Login) == "" || opts.Password == "" {
		return nil, errors.New("не заданы логин и пароль веб-ЛК IPEYE")
	}
	u, err := url.Parse(strings.TrimSpace(opts.URL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" {
		return nil, errors.New("адрес веб-ЛК IPEYE: ожидается https://<хост>/ipeye_service/index.php")
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	test := map[string]bool{}
	for _, l := range opts.TestLogins {
		if l = strings.TrimSpace(l); l != "" {
			test[l] = true
		}
	}
	return &LK{
		url:     u.String(),
		http:    &http.Client{Timeout: opts.RequestTimeout, Jar: jar, Transport: &lkGuardTransport{next: opts.Transport}},
		jar:     jar,
		limiter: rate.NewLimiter(rate.Limit(opts.RateLimitRPS), opts.RateLimitBurst),
		opts:    opts,
		log:     opts.Logger,
		test:    test,
	}, nil
}

// redact вычищает из текста логин/пароль ЛК и значения кук сессии.
func (l *LK) redact(s string) string {
	secrets := []string{l.opts.Password, l.opts.Login}
	if u, err := url.Parse(l.url); err == nil {
		for _, c := range l.jar.Cookies(u) {
			secrets = append(secrets, c.Value)
		}
	}
	for _, sec := range secrets {
		if len(sec) >= 4 {
			s = strings.ReplaceAll(s, sec, "***")
		}
	}
	return s
}

// ---------- вход ----------

// ensureLogin входит в ЛК, если сессии нет. stale — сессия, которую сервер
// только что не принял (вход заново).
func (l *LK) ensureLogin(ctx context.Context, stale bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if stale {
		l.loggedIn = false
	}
	if l.loggedIn {
		return nil
	}
	if now := l.opts.Now(); now.Before(l.blockedUntil) && l.blockErr != nil {
		e := *l.blockErr
		e.Message = fmt.Sprintf("%s; следующая попытка входа не раньше %s", e.Message, l.blockedUntil.Format("15:04"))
		return &e
	}
	const op = "POST " + lkRouteLogin
	// Страница входа выдаёт куку сессии; без неё вход принимается, но сессия не живёт.
	if _, err := l.send(ctx, http.MethodGet, lkRouteLoginPage, nil, nil, nil); err != nil {
		return err
	}
	form := url.Values{"service_url_relative": {"/ipeye_service/"}, "login": {l.opts.Login}, "pass": {l.opts.Password}, "captcha": {"false"}}
	raw, err := l.send(ctx, http.MethodPost, lkRouteLogin, nil, form, nil)
	if err != nil {
		return err
	}
	var res struct {
		Success json.RawMessage `json:"success"`
		Danger  json.RawMessage `json:"danger"`
		Captcha json.RawMessage `json:"captcha"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return &Error{Op: op, Kind: KindUnexpectedResponse, Err: errors.New("ответ на вход не JSON")}
	}
	if rawText(res.Success) != "" {
		l.loggedIn, l.blockErr = true, nil
		l.log.Debug("ipeye: вход в веб-ЛК выполнен")
		return nil
	}
	e := &Error{Op: op, Kind: KindUnauthorized, Message: l.redact(truncate(rawText(res.Danger), 300)), NotApplied: true}
	wait := l.opts.LoginBackoff
	if rawText(res.Captcha) != "" {
		e.Kind, wait = KindCaptcha, lkCaptchaBackoff
		e.Message = ErrCaptcha.Error()
	}
	if e.Message == "" {
		e.Message = ErrUnauthorized.Error()
	}
	l.blockedUntil, l.blockErr = l.opts.Now().Add(wait), e
	l.log.Error("ipeye: веб-ЛК не принял вход — повторный вход приостановлен", "err", e.Error(), "wait", wait.String())
	return e
}

// ---------- запросы ----------

// lkLoginPageErr — вместо ответа пришла страница входа: сессии нет.
var lkLoginPageErr = errors.New("сессия веб-ЛК не действует")

// send — один HTTP-запрос к веб-ЛК; возвращает тело ответа. mut — метка
// изменяющего запроса (проверяет транспорт).
func (l *LK) send(ctx context.Context, method, route string, query, form url.Values, mut *lkMutation) (raw []byte, err error) {
	op := method + " " + route
	if err := l.limiter.Wait(ctx); err != nil {
		return nil, err
	}
	obsOp := op
	if s := form.Get("step"); s != "" && mut != nil {
		obsOp += " " + s
	}
	defer func() { l.opts.Observer(obsOp, err) }()
	q := url.Values{"route": {route}}
	for k, v := range query {
		q[k] = v
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	if mut != nil {
		ctx = context.WithValue(ctx, lkMutationKey{}, *mut)
	}
	req, err := http.NewRequestWithContext(ctx, method, l.url+"?"+q.Encode(), body)
	if err != nil {
		return nil, &Error{Op: op, Kind: KindBadRequest, Err: errors.New(l.redact(err.Error())), NotApplied: true}
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	}
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Accept", "application/json, text/html")
	resp, err := l.http.Do(req)
	if err != nil {
		if errors.Is(err, ErrMutationNotAllowed) {
			return nil, &Error{Op: op, Kind: KindMutationNotAllowed, Err: ErrMutationNotAllowed, NotApplied: true}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &Error{Op: op, Kind: KindTransport, Err: errors.New(l.redact(err.Error()))}
	}
	defer resp.Body.Close()
	raw, err = io.ReadAll(io.LimitReader(resp.Body, lkMaxBody))
	if err != nil {
		return nil, &Error{Op: op, Kind: KindTransport, HTTPStatus: resp.StatusCode, Err: errors.New(l.redact(err.Error()))}
	}
	if resp.StatusCode >= 300 {
		return nil, &Error{Op: op, Kind: classifyStatus(resp.StatusCode), HTTPStatus: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	}
	if route != lkRouteLoginPage && isLoginPage(raw) {
		return nil, &Error{Op: op, Kind: KindUnauthorized, Err: lkLoginPageErr, NotApplied: true}
	}
	return raw, nil
}

// isLoginPage — ответ не JSON, а страница входа.
func isLoginPage(raw []byte) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 && t[0] != '{' && t[0] != '[' && bytes.Contains(raw, []byte(`id="loginform"`))
}

// call — запрос с сессией: вход при необходимости, один повторный вход, если
// сессия истекла; повторы сбоев сети/сервера — только при retry (чтение).
func (l *LK) call(ctx context.Context, route string, query, form url.Values, mut *lkMutation, retry bool) ([]byte, error) {
	op := "POST " + route
	delay := l.opts.RetryBaseDelay
	relogged := false
	for attempt := 1; ; attempt++ {
		if err := l.ensureLogin(ctx, false); err != nil {
			return nil, err
		}
		started := time.Now()
		raw, err := l.send(ctx, http.MethodPost, route, query, form, mut)
		if err == nil {
			l.log.Debug("ipeye: веб-ЛК", "op", op, "attempt", attempt, "duration", time.Since(started).Round(time.Millisecond))
			return raw, nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		var e *Error
		if !errors.As(err, &e) {
			return nil, err
		}
		if errors.Is(e.Err, lkLoginPageErr) && !relogged {
			relogged = true
			if err := l.ensureLogin(ctx, true); err != nil {
				return nil, err
			}
			attempt--
			continue
		}
		if !e.retryable() || !(retry || e.Kind == KindRateLimited) || attempt >= l.opts.MaxAttempts {
			return nil, e
		}
		l.log.Warn("ipeye: повтор запроса к веб-ЛК", "op", op, "attempt", attempt, "http", e.HTTPStatus, "delay", delay.String())
		if err := sleep(ctx, delay); err != nil {
			return nil, err
		}
		delay = min(delay*2, l.opts.RetryMaxDelay)
	}
}

// table читает таблицу datatables целиком (постранично) и отдаёт строки в each.
func (l *LK) table(ctx context.Context, route string, query url.Values, each func(json.RawMessage) error) error {
	start := 0
	for page := 0; page < lkMaxTablePages; page++ {
		form := url.Values{"draw": {strconv.Itoa(page + 1)}, "start": {strconv.Itoa(start)}, "length": {strconv.Itoa(lkTablePage)}}
		raw, err := l.call(ctx, route, query, form, nil, true)
		if err != nil {
			return err
		}
		var res struct {
			Data  []json.RawMessage `json:"data"`
			Total flexInt           `json:"recordsTotal"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return &Error{Op: "POST " + route, Kind: KindUnexpectedResponse, Err: errors.New("таблица не JSON")}
		}
		for _, row := range res.Data {
			if err := each(row); err != nil {
				return &Error{Op: "POST " + route, Kind: KindUnexpectedResponse, Err: err}
			}
		}
		start += len(res.Data)
		if len(res.Data) == 0 || start >= int(res.Total) {
			return nil
		}
	}
	return &Error{Op: "POST " + route, Kind: KindUnexpectedResponse, Err: fmt.Errorf("больше %d страниц", lkMaxTablePages)}
}

// ---------- чтение ----------

// SpecialAccess — специальные права псевдопользователя (или группы) в ЛК.
// Жильцу не выдаётся ни одно.
type SpecialAccess struct {
	SubAdmin       bool // «Ограниченное администрирование псевдопользователей»
	DevicesAdd     bool // «Добавление устройств»
	Devices        bool // «Доступ ко всем устройствам» (полный доступ ко всем камерам)
	DevicesArchDel bool // удаление архива на всех устройствах
	DevicesDel     bool // удаление устройств
	Accounting     bool // «Бухгалтерский доступ»
	Balance        bool // «Показывать баланс»
}

// Any — включено хоть одно специальное право.
func (s SpecialAccess) Any() bool { return s != SpecialAccess{} }

// String — включённые права через запятую (для логов).
func (s SpecialAccess) String() string {
	var out []string
	for _, f := range []struct {
		on   bool
		name string
	}{{s.SubAdmin, "sub_admin"}, {s.DevicesAdd, "devices_add"}, {s.Devices, "devices"}, {s.DevicesArchDel, "devices_arch_del"},
		{s.DevicesDel, "devices_del"}, {s.Accounting, "accounting"}, {s.Balance, "balance_visibility"}} {
		if f.on {
			out = append(out, f.name)
		}
	}
	if len(out) == 0 {
		return "нет"
	}
	return strings.Join(out, ",")
}

// lkSpecialRow — флаги специальных прав строки таблицы ЛК (строками «1» или числом 0).
type lkSpecialRow struct {
	SubAdmin       flexInt `json:"sub_admin_access"`
	DevicesAdd     flexInt `json:"devices_add_access"`
	Devices        flexInt `json:"devices_access"`
	DevicesArchDel flexInt `json:"devices_arch_del_access"`
	DevicesDel     flexInt `json:"devices_del_access"`
	Accounting     flexInt `json:"accounting_access"`
	Balance        flexInt `json:"balance_visibility"`
}

func (r lkSpecialRow) access() SpecialAccess {
	return SpecialAccess{SubAdmin: r.SubAdmin != 0, DevicesAdd: r.DevicesAdd != 0, Devices: r.Devices != 0,
		DevicesArchDel: r.DevicesArchDel != 0, DevicesDel: r.DevicesDel != 0, Accounting: r.Accounting != 0, Balance: r.Balance != 0}
}

// LKUser — псевдопользователь по списку веб-ЛК (email и комментарий не читаются).
type LKUser struct {
	ID      int64
	Login   string // может содержать адрес или ФИО: выводить только через MaskLogin
	GroupID int64  // группа псевдопользователей; 0 — «Без группы»
	Special SpecialAccess
}

// ListUsers возвращает псевдопользователей со специальными правами и группой.
func (l *LK) ListUsers(ctx context.Context) ([]LKUser, error) {
	var out []LKUser
	err := l.table(ctx, lkRouteUsers, url.Values{"permissions_checked": {""}}, func(raw json.RawMessage) error {
		var r struct {
			ID      flexInt `json:"id"`
			Login   string  `json:"login"`
			GroupID flexInt `json:"group_id"`
			lkSpecialRow
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("строка псевдопользователя: %v", err)
		}
		out = append(out, LKUser{ID: int64(r.ID), Login: r.Login, GroupID: int64(r.GroupID), Special: r.access()})
		return nil
	})
	return out, err
}

// LKUserGroup — группа псевдопользователей ЛК.
type LKUserGroup struct {
	ID      int64
	Name    string
	Users   int
	Special SpecialAccess
}

// ListUserGroups возвращает группы псевдопользователей.
func (l *LK) ListUserGroups(ctx context.Context) ([]LKUserGroup, error) {
	var out []LKUserGroup
	err := l.table(ctx, lkRouteUserGroups, nil, func(raw json.RawMessage) error {
		var r struct {
			ID    flexInt `json:"id"`
			Name  string  `json:"name"`
			Users flexInt `json:"sub_users_count"`
			lkSpecialRow
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("строка группы: %v", err)
		}
		out = append(out, LKUserGroup{ID: int64(r.ID), Name: r.Name, Users: int(r.Users), Special: r.access()})
		return nil
	})
	return out, err
}

// LKDevice — камера в веб-ЛК: id (им адресуются права в мастере) и группа устройств.
type LKDevice struct {
	ID      int64
	GroupID int64
}

// lkGroupDevices — камеры (devcode → id ЛК) и права группы псевдопользователей.
type lkGroupDevices struct {
	devices map[string]LKDevice
	// granted — у группы есть права хоть на одну камеру.
	granted int
}

// readGroupDevices читает таблицу прав группы псевдопользователей: в ней все
// камеры ЛК с devcode и id, и права самой группы.
func (l *LK) readGroupDevices(ctx context.Context, groupID int64) (lkGroupDevices, error) {
	out := lkGroupDevices{devices: map[string]LKDevice{}}
	err := l.table(ctx, lkRouteDevices, url.Values{"sub_user_group": {strconv.FormatInt(groupID, 10)}}, func(raw json.RawMessage) error {
		var r map[string]json.RawMessage
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("строка камеры: %v", err)
		}
		var id, group flexInt
		var devcode string
		if json.Unmarshal(r["id"], &id) != nil || json.Unmarshal(r["group_id"], &group) != nil ||
			json.Unmarshal(r["devcode"], &devcode) != nil || id == 0 || devcode == "" {
			return errors.New("строка камеры без id или devcode")
		}
		out.devices[devcode] = LKDevice{ID: int64(id), GroupID: int64(group)}
		for _, k := range []string{"online_play", "live_watch_outside", "live_ptz", "live_radio", "live_push",
			"archive_alarms", "arch_attentions", "arch_map", "arch_del", "dev_edit", "dev_del"} {
			if truthy(r[k]) {
				out.granted++
				break
			}
		}
		return nil
	})
	return out, err
}

// Devices — камеры ЛК: devcode (как в API) → id ЛК и группа устройств.
func (l *LK) Devices(ctx context.Context) (map[string]LKDevice, error) {
	groups, err := l.ListUserGroups(ctx)
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		return nil, &Error{Op: "POST " + lkRouteDevices, Kind: KindUnexpectedResponse,
			Err: errors.New("в ЛК нет ни одной группы псевдопользователей — список камер с id взять неоткуда")}
	}
	gd, err := l.readGroupDevices(ctx, groups[0].ID)
	return gd.devices, err
}

// FindUser ищет псевдопользователя в списке веб-ЛК (группа и специальные
// права): точно по логину, иначе единственный без учёта регистра.
func (l *LK) FindUser(ctx context.Context, login string) (LKUser, bool, error) {
	users, err := l.ListUsers(ctx)
	if err != nil {
		return LKUser{}, false, err
	}
	u, ok := findLKUser(users, strings.TrimSpace(login))
	return u, ok, nil
}

// LoginBlocked — вход в веб-ЛК приостановлен после отказа (капча, неверный
// пароль): detail — причина без секретов. Для /readyz; в сеть не ходит.
func (l *LK) LoginBlocked() (bool, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.blockErr == nil || !l.opts.Now().Before(l.blockedUntil) {
		return false, ""
	}
	return true, l.blockErr.Message
}

// ---------- изменения ----------

// NewUser — новый псевдопользователь жильца.
type NewUser struct {
	Login string
	// Password — первоначальный пароль (ЛК без него не создаёт пользователя);
	// не хранится и не логируется.
	Password string
	// Devcodes — камеры с правами «эфир и архив».
	Devcodes []string
	// Comment — комментарий в ЛК (без ПДн: например, номер сделки).
	Comment string
	// GroupID — группа псевдопользователей; 0 — группа из настроек (LKOptions.UserGroup).
	GroupID int64
}

// lkMutationKey помечает контекст изменяющего запроса веб-ЛК.
type lkMutationKey struct{}

// lkMutation — что разрешено изменяющему запросу (проверяет транспорт).
type lkMutation struct {
	route   string // lkRouteAdd или lkRouteEdit
	login   string // логин в теле — ровно этот
	subUser string // sub_user в теле: "" для нового, id для правки
	groupID string // group_id в теле (только при создании; в правке поля нет)
}

// allowMutation — первый рубеж: изменение псевдопользователя с логином login
// разрешено в боевом режиме или для тестовых логинов.
func (l *LK) allowMutation(op, login string) error {
	if l.opts.Live || l.test[login] {
		return nil
	}
	return &Error{Op: op, Kind: KindMutationNotAllowed, NotApplied: true,
		Err: fmt.Errorf("%w (логин %s)", ErrMutationNotAllowed, MaskLogin(login))}
}

// stepResult — ответ шага мастера.
type stepResult struct {
	Danger  json.RawMessage   `json:"danger"`
	Success json.RawMessage   `json:"success"`
	Fields  map[string]string `json:"errorMessageArray"`
}

// step отправляет шаг мастера и проверяет ответ. Ошибка проверки полей
// (step-1, step-2 и отказ step-3 с danger) — KindValidation/KindLoginTaken, NotApplied.
func (l *LK) step(ctx context.Context, mut lkMutation, step string, form url.Values) (stepResult, error) {
	op := "POST " + mut.route + " " + step
	f := url.Values{"step": {step}}
	for k, v := range form {
		f[k] = v
	}
	raw, err := l.call(ctx, mut.route, nil, f, &mut, false)
	if err != nil {
		return stepResult{}, err
	}
	var res stepResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return stepResult{}, &Error{Op: op, Kind: KindUnexpectedResponse, Err: errors.New("ответ шага не JSON")}
	}
	if danger := rawText(res.Danger); danger != "" || len(res.Fields) > 0 {
		e := &Error{Op: op, Kind: KindValidation, NotApplied: true}
		var parts []string
		for k, v := range res.Fields {
			parts = append(parts, k+": "+v)
			if k == "login" && strings.Contains(strings.ToLower(v), "уже используется") {
				e.Kind = KindLoginTaken
			}
		}
		if len(parts) == 0 {
			parts = append(parts, danger)
		}
		e.Message = l.redact(truncate(strings.ReplaceAll(strings.Join(parts, "; "), mut.login, MaskLogin(mut.login)), 300))
		return res, e
	}
	return res, nil
}

// watchForm — поля прав «эфир и архив» на камеры devcodes (по id ЛК).
func watchForm(devices map[string]LKDevice, devcodes []string) (url.Values, error) {
	f := url.Values{}
	seenGroup := map[int64]bool{}
	for _, dc := range devcodes {
		d, ok := devices[dc]
		if !ok {
			return nil, fmt.Errorf("камеры %s нет в списке веб-ЛК", dc)
		}
		f.Add("devices[]", strconv.FormatInt(d.ID, 10))
		if d.GroupID != 0 && !seenGroup[d.GroupID] {
			seenGroup[d.GroupID] = true
			f.Add("groups[]", strconv.FormatInt(d.GroupID, 10))
		}
	}
	f.Set(lkPermLive, "1")
	f.Set(lkPermArchive, "1")
	return f, nil
}

// findLKUser — псевдопользователь по логину: точно, иначе единственный без учёта регистра.
func findLKUser(users []LKUser, login string) (LKUser, bool) {
	var ci []LKUser
	for _, u := range users {
		if u.Login == login {
			return u, true
		}
		if strings.EqualFold(u.Login, login) {
			ci = append(ci, u)
		}
	}
	if len(ci) == 1 {
		return ci[0], true
	}
	return LKUser{}, false
}

// resolveUserGroup — id группы псевдопользователей для новых жильцов: явный
// (explicit > 0) или по названию из настроек; у группы не должно быть
// специальных прав и прав на камеры.
func (l *LK) resolveUserGroup(ctx context.Context, explicit int64) (int64, error) {
	const op = "группа псевдопользователей"
	name := strings.TrimSpace(l.opts.UserGroup)
	if name == "" && explicit == 0 {
		return 0, nil
	}
	groups, err := l.ListUserGroups(ctx)
	if err != nil {
		return 0, err
	}
	var found []LKUserGroup
	for _, g := range groups {
		if (explicit > 0 && g.ID == explicit) || (explicit == 0 && strings.EqualFold(strings.TrimSpace(g.Name), name)) {
			found = append(found, g)
		}
	}
	if len(found) != 1 {
		what := fmt.Sprintf("%q", name)
		if explicit > 0 {
			what = "id " + strconv.FormatInt(explicit, 10)
		}
		return 0, &Error{Op: op, Kind: KindValidation, NotApplied: true,
			Err: fmt.Errorf("группа псевдопользователей %s в ЛК: найдено %d", what, len(found))}
	}
	g := found[0]
	name = g.Name
	if g.Special.Any() {
		return 0, &Error{Op: op, Kind: KindSpecialAccess, NotApplied: true,
			Err: fmt.Errorf("у группы %q включены специальные права (%s) — жильцам её не назначаем", name, g.Special)}
	}
	gd, err := l.readGroupDevices(ctx, g.ID)
	if err != nil {
		return 0, err
	}
	if gd.granted > 0 {
		return 0, &Error{Op: op, Kind: KindSpecialAccess, NotApplied: true,
			Err: fmt.Errorf("у группы %q есть права на %d камер — жильцам её не назначаем", name, gd.granted)}
	}
	return g.ID, nil
}

// CreateUser создаёт псевдопользователя с правами «эфир и архив» на камеры
// u.Devcodes, без специальных прав, в группе из настроек, и возвращает его id.
// Вне боевого режима — только для логинов из TestLogins. Неидемпотентен: после
// неоднозначного сбоя сохранения список перечитывается — если логин появился,
// создание считается выполненным, если нет — ошибка с NotApplied.
// Логин уже есть в ЛК — его id без изменений (права сверит вызывающий).
func (l *LK) CreateUser(ctx context.Context, u NewUser) (int64, error) {
	id, _, err := l.Create(ctx, u)
	return id, err
}

// Create — CreateUser с признаком created: false — логин уже был в ЛК и
// пользователь не менялся.
func (l *LK) Create(ctx context.Context, u NewUser) (int64, bool, error) {
	const op = "создание псевдопользователя"
	if err := l.allowMutation(op, u.Login); err != nil {
		return 0, false, notApplied(err)
	}
	switch {
	case !ValidLKLogin(u.Login):
		return 0, false, &Error{Op: op, Kind: KindValidation, NotApplied: true,
			Err: fmt.Errorf("логин %s: нужно 3–30 латинских букв, цифр, «_» или «-»", MaskLogin(u.Login))}
	case !lkPasswordRe.MatchString(u.Password):
		return 0, false, &Error{Op: op, Kind: KindValidation, NotApplied: true, Err: errors.New("пароль — нужно 3–16 латинских букв, цифр, «_» или «-»")}
	case len(u.Devcodes) == 0:
		return 0, false, &Error{Op: op, Kind: KindValidation, NotApplied: true, Err: errors.New("не заданы камеры")}
	}
	users, err := l.ListUsers(ctx)
	if err != nil {
		return 0, false, notApplied(err)
	}
	if ex, ok := findLKUser(users, u.Login); ok {
		l.log.Warn("ipeye: псевдопользователь уже есть в ЛК — не создаётся", "login", MaskLogin(ex.Login), "id", ex.ID)
		return ex.ID, false, nil
	}
	groupID, err := l.resolveUserGroup(ctx, u.GroupID)
	if err != nil {
		return 0, false, notApplied(err)
	}
	devices, err := l.Devices(ctx)
	if err != nil {
		return 0, false, notApplied(err)
	}
	rights, err := watchForm(devices, u.Devcodes)
	if err != nil {
		return 0, false, &Error{Op: op, Kind: KindValidation, NotApplied: true, Err: err}
	}
	gid := strconv.FormatInt(groupID, 10)
	mut := lkMutation{route: lkRouteAdd, login: u.Login, subUser: "", groupID: gid}
	base := url.Values{"sub_user": {""}, "group_id": {gid}, "login": {u.Login}, "pass": {u.Password}, "comments": {u.Comment}}
	for _, s := range []string{"step-1", "step-2"} {
		if _, err := l.step(ctx, mut, s, base); err != nil {
			return 0, false, notApplied(err)
		}
	}
	final := url.Values{}
	for k, v := range base {
		final[k] = v
	}
	for k, v := range rights {
		final[k] = v
	}
	res, err := l.step(ctx, mut, "step-3", final)
	var id int64
	if err == nil {
		var f flexInt
		if json.Unmarshal(res.Success, &f) == nil {
			id = int64(f)
		}
	}
	if err != nil && IsNotApplied(err) {
		return 0, false, err
	}
	if err != nil || id == 0 {
		// Ответ потерян или непонятен: создан ли пользователь — по списку.
		after, lerr := l.ListUsers(ctx)
		if lerr != nil {
			if err == nil {
				err = &Error{Op: op, Kind: KindUnexpectedResponse, Err: errors.New("в ответе нет id нового псевдопользователя")}
			}
			return 0, false, err
		}
		got, ok := findLKUser(after, u.Login)
		if !ok {
			if err == nil {
				err = &Error{Op: op, Kind: KindUnexpectedResponse, Err: errors.New("в ответе нет id нового псевдопользователя")}
			}
			var e *Error
			if errors.As(err, &e) {
				e.NotApplied = true // в списке логина нет — создания не было
			}
			return 0, false, err
		}
		l.log.Warn("ipeye: ответ на создание не получен, но псевдопользователь есть в ЛК — создание выполнено",
			"login", MaskLogin(got.Login), "id", got.ID)
		id = got.ID
	}
	if err := l.verifyUser(ctx, id, u.Login, &groupID); err != nil {
		return id, true, err
	}
	l.log.Info("ipeye: псевдопользователь создан в веб-ЛК", "login", MaskLogin(u.Login), "id", id, "cameras", len(u.Devcodes), "group", groupID)
	return id, true, nil
}

// GrantWatch даёт существующему псевдопользователю права «эфир и архив» на
// камеры devcodes (права на прочие камеры не меняются). Вне боевого режима —
// только для логинов из TestLogins. Пользователя со специальными правами не
// меняет (ErrSpecialAccess): правка ЛК сняла бы их, а у жильцов их не бывает.
// Идемпотентен: повтор с теми же камерами ничего не меняет.
func (l *LK) GrantWatch(ctx context.Context, login string, devcodes []string) error {
	const op = "права псевдопользователя"
	if !l.opts.Live && !l.test[strings.TrimSpace(login)] {
		if err := l.allowMutation(op, login); err != nil {
			return notApplied(err)
		}
	}
	if len(devcodes) == 0 {
		return &Error{Op: op, Kind: KindValidation, NotApplied: true, Err: errors.New("не заданы камеры")}
	}
	users, err := l.ListUsers(ctx)
	if err != nil {
		return notApplied(err)
	}
	u, ok := findLKUser(users, login)
	if !ok {
		return &Error{Op: op, Kind: KindUserNotFound, NotApplied: true, Err: fmt.Errorf("%w: %s", ErrUserNotFound, MaskLogin(login))}
	}
	if err := l.allowMutation(op, u.Login); err != nil {
		return notApplied(err)
	}
	if u.Special.Any() {
		return &Error{Op: op, Kind: KindSpecialAccess, NotApplied: true,
			Err: fmt.Errorf("%w: %s (%s)", ErrSpecialAccess, MaskLogin(u.Login), u.Special)}
	}
	devices, err := l.Devices(ctx)
	if err != nil {
		return notApplied(err)
	}
	rights, err := watchForm(devices, devcodes)
	if err != nil {
		return &Error{Op: op, Kind: KindValidation, NotApplied: true, Err: err}
	}
	id := strconv.FormatInt(u.ID, 10)
	mut := lkMutation{route: lkRouteEdit, login: u.Login, subUser: id}
	// Только идентификация и права: email, комментарий, группа и пароль без полей не меняются.
	base := url.Values{"sub_user": {id}, "login": {u.Login}}
	for _, s := range []string{"step-1", "step-2"} {
		if _, err := l.step(ctx, mut, s, base); err != nil {
			return notApplied(err)
		}
	}
	for k, v := range rights {
		base[k] = v
	}
	if _, err := l.step(ctx, mut, "step-3", base); err != nil {
		var e *Error
		if !errors.As(err, &e) || e.NotApplied || !e.retryable() {
			return err
		}
		// Ответ потерян: правка идемпотентна — один повтор.
		l.log.Warn("ipeye: ответ на правку прав не получен — повтор", "login", MaskLogin(u.Login), "err", e.Error())
		if _, err := l.step(ctx, mut, "step-3", base); err != nil {
			return err
		}
	}
	if err := l.verifyUser(ctx, u.ID, u.Login, nil); err != nil {
		return err
	}
	l.log.Info("ipeye: права псевдопользователя изменены в веб-ЛК", "login", MaskLogin(u.Login), "id", u.ID, "cameras", len(devcodes))
	return nil
}

// verifyUser перечитывает псевдопользователя после сохранения: логин тот же,
// группа ожидаемая (groupID != nil), специальных прав нет. Если права всё же
// включены — снимает их правкой без полей (так их выключает ЛК) и сообщает об ошибке.
func (l *LK) verifyUser(ctx context.Context, id int64, login string, groupID *int64) error {
	const op = "проверка псевдопользователя"
	users, err := l.ListUsers(ctx)
	if err != nil {
		return err
	}
	var u LKUser
	for _, x := range users {
		if x.ID == id {
			u = x
		}
	}
	switch {
	case u.ID == 0:
		return &Error{Op: op, Kind: KindUnexpectedResponse, Err: fmt.Errorf("псевдопользователя id %d нет в списке ЛК", id)}
	case !strings.EqualFold(u.Login, login):
		return &Error{Op: op, Kind: KindUnexpectedResponse, Err: fmt.Errorf("у id %d другой логин: %s", id, MaskLogin(u.Login))}
	case groupID != nil && u.GroupID != *groupID:
		l.log.Warn("ipeye: группа псевдопользователя не та, что задана", "login", MaskLogin(u.Login), "group", u.GroupID, "want", *groupID)
	}
	if !u.Special.Any() {
		return nil
	}
	l.log.Error("ipeye: у псевдопользователя после сохранения включены специальные права — снимаются",
		"login", MaskLogin(u.Login), "id", id, "special", u.Special.String())
	sid := strconv.FormatInt(id, 10)
	mut := lkMutation{route: lkRouteEdit, login: u.Login, subUser: sid}
	if _, ferr := l.step(ctx, mut, "step-3", url.Values{"sub_user": {sid}, "login": {u.Login}}); ferr != nil {
		return &Error{Op: op, Kind: KindSpecialAccess, Err: fmt.Errorf("специальные права (%s) включены и НЕ сняты: %v — снимите в ЛК вручную", u.Special, ferr)}
	}
	again, err := l.ListUsers(ctx)
	if err == nil {
		for _, x := range again {
			if x.ID == id && !x.Special.Any() {
				return &Error{Op: op, Kind: KindSpecialAccess, Err: fmt.Errorf("после сохранения были включены специальные права (%s) — сняты; проверьте ЛК", u.Special)}
			}
		}
	}
	return &Error{Op: op, Kind: KindSpecialAccess, Err: fmt.Errorf("специальные права (%s) включены и, возможно, НЕ сняты — снимите в ЛК вручную", u.Special)}
}

// rawText — значение поля ответа текстом: строка, число или массив строк.
func rawText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) || bytes.Equal(raw, []byte("false")) {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var arr []string
	if json.Unmarshal(raw, &arr) == nil {
		return strings.TrimSpace(strings.Join(arr, "; "))
	}
	return strings.TrimSpace(string(raw))
}

// ---------- защита изменяющих вызовов ----------

// lkGuardTransport — второй рубеж: пропускает страницу входа (GET), вход и
// читающие таблицы (POST), а мастер псевдопользователя — только из метода
// клиента, пометившего контекст, и только с телом из белого списка полей: логин
// и sub_user — ровно помеченные, права — только «эфир» и «архив». Специальные
// права, email и прочие поля не уходят никогда. Всё остальное не уходит.
type lkGuardTransport struct {
	next http.RoundTripper
}

func (t *lkGuardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	q := req.URL.Query()
	route := q.Get("route")
	switch {
	case req.Method == http.MethodGet && route == lkRouteLoginPage && len(q) == 1:
		return t.next.RoundTrip(req)
	case req.Method == http.MethodPost && lkReadRoutes[route]:
		return t.next.RoundTrip(req)
	case req.Method == http.MethodPost && (route == lkRouteAdd || route == lkRouteEdit) && len(q) == 1:
		if err := checkLKMutation(req, route); err != nil {
			return nil, fmt.Errorf("%w: %s %s: %v", ErrMutationNotAllowed, req.Method, route, err)
		}
		return t.next.RoundTrip(req)
	}
	return nil, fmt.Errorf("%w: %s %s", ErrMutationNotAllowed, req.Method, route)
}

func checkLKMutation(req *http.Request, route string) error {
	mut, ok := req.Context().Value(lkMutationKey{}).(lkMutation)
	if !ok || mut.route != route || mut.login == "" || req.GetBody == nil {
		return errors.New("запрос не помечен методом клиента")
	}
	body, err := req.GetBody()
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(body, 1<<20))
	body.Close()
	if err != nil {
		return err
	}
	form, err := url.ParseQuery(string(raw))
	if err != nil {
		return errors.New("тело не форма")
	}
	for k, v := range form {
		if !lkWriteFields[k] {
			return fmt.Errorf("поле %q не разрешено", k)
		}
		if len(v) != 1 && k != "groups[]" && k != "devices[]" {
			return fmt.Errorf("поле %q повторяется", k)
		}
	}
	switch step := form.Get("step"); step {
	case "step-1", "step-2", "step-3":
	default:
		return fmt.Errorf("шаг %q", step)
	}
	if form.Get("login") != mut.login || len(form["login"]) != 1 {
		return errors.New("логин в теле не тот, что разрешён")
	}
	if len(form["sub_user"]) != 1 || form.Get("sub_user") != mut.subUser {
		return errors.New("sub_user в теле не тот, что разрешён")
	}
	if (route == lkRouteAdd) != (mut.subUser == "") {
		return errors.New("создание — без sub_user, правка — с ним")
	}
	if route == lkRouteAdd {
		if len(form["group_id"]) != 1 || form.Get("group_id") != mut.groupID {
			return errors.New("group_id в теле не тот, что разрешён")
		}
	} else if _, ok := form["group_id"]; ok {
		return errors.New("правка не меняет группу псевдопользователя")
	}
	for _, k := range []string{lkPermLive, lkPermArchive} {
		if v, ok := form[k]; ok && v[0] != "1" {
			return fmt.Errorf("поле %q = %q", k, v[0])
		}
	}
	for _, k := range []string{"groups[]", "devices[]"} {
		for _, v := range form[k] {
			if _, err := strconv.ParseInt(v, 10, 64); err != nil {
				return fmt.Errorf("поле %q: не число", k)
			}
		}
	}
	return nil
}
