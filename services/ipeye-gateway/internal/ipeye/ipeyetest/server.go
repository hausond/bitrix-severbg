// Package ipeyetest — мок API IPEYE на httptest для тестов: вход по логину и
// паролю ЛК, псевдопользователи, камеры с группами и правами, группы, смена
// пароля и удаление. Формат ответов — как у живого API (проверено 2026-10-26):
// конверт {status, message, statusCode}, id групп у камер и parent_id — строками,
// пустые права — [], у групп нет id.
package ipeyetest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Учётная запись ЛК мока.
const (
	Login    = "TEST-uk-account"
	Password = "uk-example-password"
)

// User — псевдопользователь мока.
type User struct {
	ID       int64
	Login    string
	Password string
	Comments string
}

// Device — камера мока.
type Device struct {
	Devcode string
	Name    string
	Group   int64
	// Perms — права псевдопользователей: id → права (ключи как в API: online_play, arch_map, …).
	Perms map[int64]map[string]bool
}

// Group — группа устройств мока (id в ответ не попадает, как у живого API).
type Group struct {
	ID     int64
	Name   string
	Parent int64
}

// Watch — права «эфир и архив», как выдаёт сотрудник.
func Watch() map[string]bool {
	return map[string]bool{"online_play": true, "arch_map": true, "archive_alarms": true}
}

// Server — мок API.
type Server struct {
	*httptest.Server
	t *testing.T

	mu      sync.Mutex
	Users   []User
	Devices []Device
	Groups  []Group
	Calls   map[string]int   // "GET /users/members" → число вызовов
	Patches []map[string]any // тела PATCH /users/members
	Deletes []int64
	// Fail — следующие n ответов на op будут с этим HTTP-статусом: op → [статус, n].
	Fail map[string][2]int
	// FailAfter — то же, но запрос сначала выполняется (ответ «потерян»).
	FailAfter map[string][2]int
	// AccountResponse подменяет JSON-ответ чтения аккаунта.
	AccountResponse json.RawMessage
	tokens          map[string]bool
	seq             int
}

// New запускает мок.
func New(t *testing.T) *Server {
	s := &Server{t: t, Calls: map[string]int{}, Fail: map[string][2]int{}, FailAfter: map[string][2]int{}, tokens: map[string]bool{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// BaseURL — адрес API мока.
func (s *Server) BaseURL() string { return s.URL + "/api/rest" }

// Count — число вызовов op.
func (s *Server) Count(op string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Calls[op]
}

// AddUser добавляет псевдопользователя и возвращает его id.
func (s *Server) AddUser(login string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := int64(1000 + len(s.Users) + 1)
	s.Users = append(s.Users, User{ID: id, Login: login})
	return id
}

// Grant выдаёт пользователю права на камеры.
func (s *Server) Grant(userID int64, rights map[string]bool, devcodes ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.Devices {
		for _, d := range devcodes {
			if s.Devices[i].Devcode == d {
				if s.Devices[i].Perms == nil {
					s.Devices[i].Perms = map[int64]map[string]bool{}
				}
				s.Devices[i].Perms[userID] = rights
			}
		}
	}
}

// Revoke снимает все права пользователя.
func (s *Server) Revoke(userID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.Devices {
		delete(s.Devices[i].Perms, userID)
	}
}

// UserByLogin — псевдопользователь по логину.
func (s *Server) UserByLogin(login string) (User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.Users {
		if u.Login == login {
			return u, true
		}
	}
	return User{}, false
}

func (s *Server) reply(w http.ResponseWriter, status int, msg any) {
	w.Header().Set("Content-Type", "application/json")
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"status": status < 300, "message": msg, "statusCode": status})
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(strings.TrimSuffix(r.URL.Path, "/"), "/api/rest")
	op := r.Method + " " + path
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.Calls[op]++
	if f, ok := s.Fail[op]; ok && f[1] > 0 {
		f[1]--
		s.Fail[op] = f
		s.reply(w, f[0], http.StatusText(f[0]))
		return
	}

	switch op {
	case "POST /users/login":
		if body["login"] != Login || body["password"] != Password {
			s.reply(w, 401, "Unauthorized")
			return
		}
		s.issue(w)
		return
	case "POST /users/refresh":
		s.issue(w)
		return
	}
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !s.tokens[auth] {
		s.reply(w, 401, "Unauthorized")
		return
	}
	switch op {
	case "GET /users/account":
		if s.AccountResponse != nil {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(s.AccountResponse)
			return
		}
		s.reply(w, http.StatusOK, map[string]any{"login": Login, "balance": json.Number("0.00")})
	case "GET /users/members":
		rows := []map[string]any{}
		for _, u := range s.Users {
			rows = append(rows, map[string]any{"id": u.ID, "login": u.Login, "full_name": "", "email": "", "comments": u.Comments})
		}
		s.reply(w, 200, rows)
	case "PATCH /users/members", "DELETE /users/members":
		id := int64(0)
		if v, ok := body["id"].(float64); ok {
			id = int64(v)
		}
		for i, u := range s.Users {
			if u.ID != id {
				continue
			}
			if f, ok := s.FailAfter[op]; ok && f[1] > 0 {
				f[1]--
				s.FailAfter[op] = f
				defer s.reply(w, f[0], http.StatusText(f[0]))
				w = discardWriter{}
			}
			if r.Method == http.MethodDelete {
				s.Deletes = append(s.Deletes, id)
				s.Users = append(s.Users[:i], s.Users[i+1:]...)
			} else {
				s.Patches = append(s.Patches, body)
				if p, ok := body["password"].(string); ok {
					s.Users[i].Password = p
				}
			}
			s.reply(w, 204, nil)
			return
		}
		s.reply(w, 404, "Not found")
	case "GET /devices":
		rows := []map[string]any{}
		for _, d := range s.Devices {
			row := map[string]any{"devcode": d.Devcode, "name": d.Name, "status": true, "dvr": true}
			if body["groups"] == true {
				if d.Group != 0 {
					row["group"] = strconv.FormatInt(d.Group, 10)
				} else {
					row["group"] = nil
				}
			}
			if body["permissions"] == true {
				if len(d.Perms) == 0 {
					row["permissions"] = []any{}
				} else {
					p := map[string]any{}
					for id, rights := range d.Perms {
						p[strconv.FormatInt(id, 10)] = rights
					}
					row["permissions"] = p
				}
			}
			rows = append(rows, row)
		}
		s.reply(w, 200, rows)
	case "GET /groups":
		rows := []map[string]any{}
		for _, g := range s.Groups {
			rows = append(rows, map[string]any{"name": g.Name, "parent_id": strconv.FormatInt(g.Parent, 10), "comment": ""})
		}
		s.reply(w, 200, rows)
	default:
		s.reply(w, 404, "Wrong method use documentation")
	}
}

func (s *Server) issue(w http.ResponseWriter) {
	s.seq++
	tok := fmt.Sprintf("tok%04dabcdefghijklmnop", s.seq)
	s.tokens[tok] = true
	s.reply(w, 200, map[string]any{"access_token": tok, "refresh_token": "ref" + tok, "expire": 4102444800})
}

// ExpireTokens делает все выданные токены недействительными (как истечение на сервере).
func (s *Server) ExpireTokens() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens = map[string]bool{}
}

// discardWriter глотает ответ (для FailAfter: настоящий ответ — ошибка).
type discardWriter struct{}

func (discardWriter) Header() http.Header         { return http.Header{} }
func (discardWriter) Write(b []byte) (int, error) { return len(b), nil }
func (discardWriter) WriteHeader(int)             {}
