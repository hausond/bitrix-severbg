// Package ipeyetest — фейк ЛК IPEYE в памяти для тестов автомата: псевдопользователи,
// камеры с группами и правами, группы, смена пароля и удаление. Отдаёт то же, что
// адаптер ipeye-gateway: снимок ЛК (*ipeye.Snapshot) и ошибки *ipeye.Error. Вызовы
// считаются по операциям API IPEYE («GET /users/members»), как их делает шлюз.
package ipeyetest

import (
	"context"
	"encoding/json"
	"fmt"

	"sync"
	"testing"

	"bitrix-auto/services/video-access/internal/domain/ipeye"
)

// User — псевдопользователь фейка.
type User struct {
	ID       int64
	Login    string
	Password string
	Comments string
}

// Device — камера фейка.
type Device struct {
	Devcode string
	Name    string
	Group   int64
	// Perms — права: id псевдопользователя → права как в API (online_play, arch_map, …).
	Perms map[int64]map[string]bool
}

// Group — группа камер.
type Group struct {
	ID     int64
	Name   string
	Parent int64
}

// Watch — права «эфир и архив», как выдаёт сотрудник.
func Watch() map[string]bool {
	return map[string]bool{"online_play": true, "arch_map": true, "archive_alarms": true}
}

// Server — фейк ЛК.
type Server struct {
	mu      sync.Mutex
	Users   []User
	Devices []Device
	Groups  []Group
	Calls   map[string]int   // "GET /users/members" → число вызовов
	Patches []map[string]any // смены пароля: {"id": float64, "password": …}, как тело PATCH /users/members
	Deletes []int64
	// Fail — следующие n обращений к op завершатся ошибкой с этим HTTP-статусом: op → [статус, n].
	Fail map[string][2]int
}

// New создаёт фейк.
func New(t *testing.T) *Server {
	t.Helper()
	return &Server{Calls: map[string]int{}, Fail: map[string][2]int{}}
}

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

// call считает вызов op и возвращает ошибку из Fail, если она задана.
func (s *Server) call(op string, write bool) error {
	s.Calls[op]++
	f, ok := s.Fail[op]
	if !ok || f[1] <= 0 {
		return nil
	}
	f[1]--
	s.Fail[op] = f
	e := &ipeye.Error{Op: op, Kind: kindOf(f[0]), HTTPStatus: f[0], Message: fmt.Sprintf("HTTP %d", f[0])}
	// Отказ до выполнения (4xx) — изменение точно не выполнено, как у шлюза.
	e.NotApplied = write && f[0] < 500
	return e
}

func kindOf(status int) ipeye.Kind {
	switch {
	case status == 400:
		return ipeye.KindBadRequest
	case status == 401:
		return ipeye.KindUnauthorized
	case status == 403:
		return ipeye.KindForbidden
	case status == 404:
		return ipeye.KindNotFound
	case status == 429:
		return ipeye.KindRateLimited
	case status >= 500:
		return ipeye.KindServer
	}
	return ipeye.KindUnknown
}

// Snapshot — снимок ЛК: псевдопользователи, камеры с правами и группы (три
// чтения API, как у шлюза).
func (s *Server) Snapshot(context.Context) (*ipeye.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, op := range []string{"GET /users/members", "GET /devices", "GET /groups"} {
		if err := s.call(op, false); err != nil {
			return nil, err
		}
	}
	snap := &ipeye.Snapshot{}
	for _, u := range s.Users {
		snap.Users = append(snap.Users, ipeye.PseudoUser{ID: u.ID, Login: u.Login})
	}
	for _, d := range s.Devices {
		dev := ipeye.Device{Devcode: d.Devcode, Name: d.Name, GroupID: d.Group, Online: true}
		for id, perms := range d.Perms {
			raw, err := json.Marshal(perms)
			if err != nil {
				return nil, err
			}
			var r ipeye.Rights
			if err := json.Unmarshal(raw, &r); err != nil {
				return nil, err
			}
			if dev.Permissions == nil {
				dev.Permissions = map[int64]ipeye.Rights{}
			}
			dev.Permissions[id] = r
		}
		snap.Devices = append(snap.Devices, dev)
	}
	for _, g := range s.Groups {
		grp := ipeye.Group{Name: g.Name, ParentID: g.Parent, ID: g.ID, IDBy: "names"}
		for _, d := range s.Devices {
			if d.Group == g.ID {
				grp.Cameras = append(grp.Cameras, d.Devcode)
			}
		}
		snap.Groups = append(snap.Groups, grp)
	}
	return snap, nil
}

// ChangePassword меняет пароль псевдопользователя по логину.
func (s *Server) ChangePassword(_ context.Context, login, password string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	const op = "PATCH /users/members"
	i, ok := s.find(login)
	if !ok {
		return &ipeye.Error{Op: op, Kind: ipeye.KindUserNotFound, NotApplied: true}
	}
	if err := s.call(op, true); err != nil {
		return err
	}
	s.Patches = append(s.Patches, map[string]any{"id": float64(s.Users[i].ID), "password": password})
	s.Users[i].Password = password
	return nil
}

// DeletePseudoUser удаляет псевдопользователя по логину.
func (s *Server) DeletePseudoUser(_ context.Context, login string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	const op = "DELETE /users/members"
	i, ok := s.find(login)
	if !ok {
		return &ipeye.Error{Op: op, Kind: ipeye.KindUserNotFound, NotApplied: true}
	}
	if err := s.call(op, true); err != nil {
		return err
	}
	s.Deletes = append(s.Deletes, s.Users[i].ID)
	s.Users = append(s.Users[:i], s.Users[i+1:]...)
	return nil
}

// find — индекс пользователя: точное совпадение логина, иначе единственное без
// учёта регистра (как Snapshot.FindUser).
func (s *Server) find(login string) (int, bool) {
	users := make([]ipeye.PseudoUser, len(s.Users))
	for i, u := range s.Users {
		users[i] = ipeye.PseudoUser{ID: u.ID, Login: u.Login}
	}
	u, ok := (&ipeye.Snapshot{Users: users}).FindUser(login)
	if !ok {
		return 0, false
	}
	for i := range s.Users {
		if s.Users[i].ID == u.ID {
			return i, true
		}
	}
	return 0, false
}
