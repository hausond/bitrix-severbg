package ipeyetest

// Мок веб-ЛК IPEYE (ipeye_service/index.php) — в том виде, в каком его
// проверили на тестовых логинах 2026-10-26:
//   - без сессии любой route отдаёт HTML страницы входа (id="loginform");
//   - вход — POST proc_login, ответ {success, danger, captcha};
//   - таблицы datatables: {data, recordsTotal}, числа — строками, флаги — "1" или 0;
//   - мастер: step-1/step-2 только проверяют поля, step-3 сохраняет; success
//     при создании — id; специальные права включаются НАЛИЧИЕМ поля (даже «=0»),
//     а правка без них их снимает; email, comments, group_id, pass без полей не меняются;
//   - права — только на переданные devices[], у остальных камер не меняются.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// LKSpecial — названия полей специальных прав.
var LKSpecial = []string{"sub_admin_access", "devices_add_access", "devices_access", "accounting_access", "balance_visibility"}

// LKUser — псевдопользователь мока веб-ЛК.
type LKUser struct {
	ID       int64
	Login    string
	Password string
	Email    string
	Comments string
	GroupID  int64
	Special  map[string]bool
	// Perms — права на камеры: id камеры ЛК → {"live", "archive"}.
	Perms map[int64]map[string]bool
}

// LKGroup — группа псевдопользователей.
type LKGroup struct {
	ID      int64
	Name    string
	Special map[string]bool
	// Perms — права группы на камеры (id камеры ЛК).
	Perms map[int64]bool
}

// LKDevice — камера: id ЛК, devcode (как в API) и группа устройств.
type LKDevice struct {
	ID      int64
	Devcode string
	Group   int64
}

// LKServer — мок веб-ЛК.
type LKServer struct {
	*httptest.Server
	t *testing.T

	mu      sync.Mutex
	Users   []*LKUser
	Groups  []LKGroup
	Devices []LKDevice
	// Captcha — вход требует капчу.
	Captcha bool
	// Calls — число запросов по route (для мастера — "route step").
	Calls map[string]int
	// Bodies — тела запросов мастера (proc_sub_user_add/edit) в порядке прихода.
	Bodies []url.Values
	// FailAfter — "route step" → [статус, n]: запрос выполняется, ответ — статус.
	FailAfter map[string][2]int
	// PageSize — сколько строк отдаёт таблица за раз (0 — сколько просят).
	PageSize int
	// Taken — логины, занятые в других кабинетах IPEYE (в списке их нет).
	Taken map[string]bool
	// ForceSpecial — при создании включить это специальное право (сбой ЛК).
	ForceSpecial string
	sessions     map[string]bool
	seq          int64
}

// NewLK запускает мок веб-ЛК.
func NewLK(t *testing.T) *LKServer {
	s := &LKServer{t: t, Calls: map[string]int{}, FailAfter: map[string][2]int{}, sessions: map[string]bool{}, seq: 9000}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// URL — адрес для LKOptions.URL.
func (s *LKServer) URL() string { return s.Server.URL + "/ipeye_service/index.php" }

// AddUser добавляет псевдопользователя и возвращает его.
func (s *LKServer) AddUser(login string, group int64) *LKUser {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	u := &LKUser{ID: s.seq, Login: login, GroupID: group, Special: map[string]bool{}, Perms: map[int64]map[string]bool{}}
	s.Users = append(s.Users, u)
	return u
}

// User — псевдопользователь по логину (nil — нет).
func (s *LKServer) User(login string) *LKUser {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.Users {
		if u.Login == login {
			return u
		}
	}
	return nil
}

// ExpireSessions — все сессии истекли.
func (s *LKServer) ExpireSessions() {
	s.mu.Lock()
	s.sessions = map[string]bool{}
	s.mu.Unlock()
}

const lkLoginPage = `<script>var service_name = 'IPEYE';</script><form id="loginform" class="service-form"><input name="login"></form>`

var lkLogin = regexp.MustCompile(`^[A-Za-z0-9_-]{3,30}$`)

func (s *LKServer) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	route := r.URL.Query().Get("route")
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", 400)
		return
	}
	form := r.PostForm
	key := route
	if st := form.Get("step"); st != "" {
		key += " " + st
	}
	s.Calls[key]++

	if r.Method == http.MethodGet && route == "page_login" {
		s.seq++
		http.SetCookie(w, &http.Cookie{Name: "PHPSESSID", Value: fmt.Sprintf("sess%d", s.seq), Path: "/"})
		fmt.Fprint(w, lkLoginPage)
		return
	}
	if route == "proc_login" {
		c, err := r.Cookie("PHPSESSID")
		switch {
		case s.Captcha:
			writeJSON(w, map[string]any{"success": "", "danger": "Слишком много попыток", "captcha": "1"})
		case err != nil || form.Get("login") != Login || form.Get("pass") != Password:
			writeJSON(w, map[string]any{"success": "", "danger": "Неправильный логин или пароль", "captcha": ""})
		default:
			s.sessions[c.Value] = true
			writeJSON(w, map[string]any{"success": "ok", "danger": "", "captcha": "", "token": nil})
		}
		return
	}
	if c, err := r.Cookie("PHPSESSID"); err != nil || !s.sessions[c.Value] {
		fmt.Fprint(w, lkLoginPage)
		return
	}
	switch route {
	case "proc_sub_users_list":
		rows := make([]any, 0, len(s.Users))
		for _, u := range s.Users {
			row := map[string]any{"id": strconv.FormatInt(u.ID, 10), "login": u.Login, "email": u.Email, "comments": u.Comments,
				"group_id": strconv.FormatInt(u.GroupID, 10), "devices_arch_del_access": 0, "devices_del_access": 0}
			for _, f := range LKSpecial {
				row[f] = flag(u.Special[f])
			}
			rows = append(rows, row)
		}
		s.table(w, form, rows)
	case "proc_sub_users_groups_table":
		rows := make([]any, 0, len(s.Groups))
		for _, g := range s.Groups {
			row := map[string]any{"id": strconv.FormatInt(g.ID, 10), "name": g.Name, "sub_users_count": "0",
				"devices_arch_del_access": "0", "devices_del_access": "0"}
			for _, f := range LKSpecial {
				row[f] = flag(g.Special[f])
			}
			rows = append(rows, row)
		}
		s.table(w, form, rows)
	case "proc_sub_user_group_permissions_table":
		gid, _ := strconv.ParseInt(r.URL.Query().Get("sub_user_group"), 10, 64)
		var group *LKGroup
		for i := range s.Groups {
			if s.Groups[i].ID == gid {
				group = &s.Groups[i]
			}
		}
		if group == nil {
			writeJSON(w, map[string]any{"data": []any{}, "recordsTotal": 0})
			return
		}
		rows := make([]any, 0, len(s.Devices))
		for _, d := range s.Devices {
			rows = append(rows, map[string]any{"id": strconv.FormatInt(d.ID, 10), "devcode": d.Devcode,
				"group_id": strconv.FormatInt(d.Group, 10), "online_play": flag(group.Perms[d.ID]), "arch_map": 0})
		}
		s.table(w, form, rows)
	case "proc_sub_user_add", "proc_sub_user_edit_multi":
		s.Bodies = append(s.Bodies, cloneValues(form))
		res := s.wizard(route, form)
		if f, ok := s.FailAfter[key]; ok && f[1] > 0 {
			s.FailAfter[key] = [2]int{f[0], f[1] - 1}
			http.Error(w, "fail", f[0])
			return
		}
		writeJSON(w, res)
	default:
		http.Error(w, "unknown route", 404)
	}
}

// wizard — шаг мастера; возвращает ответ.
func (s *LKServer) wizard(route string, form url.Values) map[string]any {
	edit := route == "proc_sub_user_edit_multi"
	var u *LKUser
	if edit {
		id, _ := strconv.ParseInt(form.Get("sub_user"), 10, 64)
		for _, x := range s.Users {
			if x.ID == id {
				u = x
			}
		}
		if u == nil {
			return map[string]any{"danger": []string{"Нет пользователя"}, "success": ""}
		}
	}
	login := form.Get("login")
	errs := map[string]string{}
	if !lkLogin.MatchString(login) {
		errs["login"] = "Логин должен содержать от 3х до 30ти символов"
	}
	if s.Taken[strings.ToLower(login)] {
		errs["login"] = "К сожалению, указанный Вами Логин уже используется. Укажите другой."
	}
	for _, x := range s.Users {
		if strings.EqualFold(x.Login, login) && x != u {
			errs["login"] = "К сожалению, указанный Вами Логин уже используется. Укажите другой."
		}
	}
	if p, ok := form["pass"]; (!edit || ok) && (!edit || p[0] != "") {
		if pw := form.Get("pass"); len(pw) < 3 || len(pw) > 16 {
			errs["pass"] = "Введите корректный пароль."
		}
	}
	if len(errs) > 0 {
		var danger []string
		for _, v := range errs {
			danger = append(danger, v)
		}
		return map[string]any{"danger": danger, "success": "", "errorMessageArray": errs}
	}
	if form.Get("step") != "step-3" {
		return map[string]any{"danger": "", "success": ""}
	}
	if !edit {
		s.seq++
		u = &LKUser{ID: s.seq, Login: login, Password: form.Get("pass"), Special: map[string]bool{}, Perms: map[int64]map[string]bool{}}
		s.Users = append(s.Users, u)
	}
	if _, ok := form["group_id"]; ok {
		u.GroupID, _ = strconv.ParseInt(form.Get("group_id"), 10, 64)
	}
	if v, ok := form["email"]; ok {
		u.Email = v[0]
	}
	if v, ok := form["comments"]; ok {
		u.Comments = v[0]
	}
	if v, ok := form["pass"]; ok && v[0] != "" {
		u.Password = v[0]
	}
	for _, f := range LKSpecial {
		_, present := form[f] // как у живого ЛК: важно наличие поля, не значение
		u.Special[f] = present
	}
	for _, d := range form["devices[]"] {
		id, _ := strconv.ParseInt(d, 10, 64)
		p := map[string]bool{}
		if _, ok := form["permissions[online_play][online_play]"]; ok {
			p["live"] = true
		}
		if _, ok := form["permissions[archive_alarms][archive_alarms]"]; ok {
			p["archive"] = true
		}
		u.Perms[id] = p
	}
	if edit {
		return map[string]any{"danger": "", "success": ""}
	}
	if s.ForceSpecial != "" {
		u.Special[s.ForceSpecial] = true
	}
	return map[string]any{"danger": "", "success": u.ID}
}

func (s *LKServer) table(w http.ResponseWriter, form url.Values, rows []any) {
	start, _ := strconv.Atoi(form.Get("start"))
	length, _ := strconv.Atoi(form.Get("length"))
	if s.PageSize > 0 && (length <= 0 || length > s.PageSize) {
		length = s.PageSize
	}
	end := len(rows)
	if length > 0 && start+length < end {
		end = start + length
	}
	if start > len(rows) {
		start = len(rows)
	}
	writeJSON(w, map[string]any{"data": rows[start:end], "recordsTotal": len(rows), "recordsFiltered": len(rows), "draw": form.Get("draw")})
}

func flag(on bool) any {
	if on {
		return "1"
	}
	return 0
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "text/html; charset=UTF-8") // как у живого ЛК
	_ = json.NewEncoder(w).Encode(v)
}

func cloneValues(v url.Values) url.Values {
	out := url.Values{}
	for k, x := range v {
		out[k] = append([]string(nil), x...)
	}
	return out
}
