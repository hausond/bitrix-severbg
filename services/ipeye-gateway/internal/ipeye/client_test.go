package ipeye_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/ipeye-gateway/internal/ipeye"
	"bitrix-auto/services/ipeye-gateway/internal/ipeye/ipeyetest"
)

// Все логины и названия в тестах выдуманы.

func newClient(t *testing.T, srv *ipeyetest.Server, opts ipeye.Options) (*ipeye.Client, *strings.Builder) {
	t.Helper()
	logs := &strings.Builder{}
	opts.BaseURL = srv.BaseURL()
	if opts.Login == "" {
		opts.Login, opts.Password = ipeyetest.Login, ipeyetest.Password
	}
	opts.RateLimitRPS, opts.RateLimitBurst = 1000, 1000
	opts.RetryBaseDelay = time.Millisecond
	opts.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, err := ipeye.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return c, logs
}

func fixture(t *testing.T) *ipeyetest.Server {
	srv := ipeyetest.New(t)
	srv.Groups = []ipeyetest.Group{
		{ID: 100, Name: "МКД Тестовая 1"},
		{ID: 200, Name: "МКД Пробная 2"},
		{ID: 300, Name: "Двор", Parent: 0},
		{ID: 310, Name: "Двор — подъезд 1", Parent: 300},
	}
	srv.Devices = []ipeyetest.Device{
		{Devcode: "c1", Name: "Подъезд 1", Group: 100},
		{Devcode: "c2", Name: "Подъезд 2", Group: 100},
		{Devcode: "c3", Name: "Вход", Group: 200},
		{Devcode: "c4", Name: "Двор", Group: 310},
	}
	return srv
}

func TestReadsAndAuth(t *testing.T) {
	srv := fixture(t)
	anna := srv.AddUser("ls12345")
	srv.AddUser("Petrov_PP")
	srv.Grant(anna, ipeyetest.Watch(), "c1", "c2")
	c, logs := newClient(t, srv, ipeye.Options{})
	ctx := context.Background()

	users, err := c.ListPseudoUsers(ctx)
	if err != nil || len(users) != 2 || users[0].Login != "ls12345" || users[0].ID != anna {
		t.Fatalf("псевдопользователи: %+v %v", users, err)
	}
	devs, err := c.ListDevices(ctx)
	if err != nil || len(devs) != 4 || devs[0].GroupID != 100 || !devs[0].Permissions[anna].Watch() || devs[2].Permissions != nil {
		t.Fatalf("камеры: %+v %v", devs, err)
	}
	acc, err := c.GetPseudoUserAccess(ctx, "LS12345") // без учёта регистра — единственный
	if err != nil || acc.User.ID != anna || len(acc.Cameras) != 2 {
		t.Fatalf("права: %+v %v", acc, err)
	}
	if _, err := c.GetPseudoUserAccess(ctx, "nobody"); !errors.Is(err, ipeye.ErrUserNotFound) || strings.Contains(err.Error(), "nobody") {
		t.Fatalf("неизвестный логин: %v", err)
	}
	if srv.Count("POST /users/login") != 1 {
		t.Fatalf("вход должен быть один, было %d", srv.Count("POST /users/login"))
	}
	// Токен отозван на сервере: клиент обновляет его и повторяет запрос.
	srv.ExpireTokens()
	if _, err := c.ListPseudoUsers(ctx); err != nil {
		t.Fatal(err)
	}
	if srv.Count("POST /users/refresh") != 1 {
		t.Fatalf("refresh: %d", srv.Count("POST /users/refresh"))
	}
	for _, secret := range []string{ipeyetest.Password, ipeyetest.Login, "tok0001"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("секрет в логе: %q", secret)
		}
	}
}

func TestWrongPasswordIsTypedAndRedacted(t *testing.T) {
	srv := fixture(t)
	c, _ := newClient(t, srv, ipeye.Options{Login: ipeyetest.Login, Password: "wrong-example-123"})
	_, err := c.ListPseudoUsers(context.Background())
	if !errors.Is(err, ipeye.ErrUnauthorized) || !ipeye.IsTemporary(err) {
		t.Fatalf("ожидалась ErrUnauthorized: %v", err)
	}
	if strings.Contains(err.Error(), "wrong-example-123") || strings.Contains(err.Error(), ipeyetest.Login) {
		t.Fatalf("секрет в тексте ошибки: %v", err)
	}
}

func TestRetriesServerErrorsForReads(t *testing.T) {
	srv := fixture(t)
	srv.Fail["GET /groups"] = [2]int{503, 2}
	c, _ := newClient(t, srv, ipeye.Options{})
	gs, err := c.ListGroups(context.Background())
	if err != nil || len(gs) != 4 || srv.Count("GET /groups") != 3 {
		t.Fatalf("группы: %d %v, вызовов %d", len(gs), err, srv.Count("GET /groups"))
	}
}

func TestMutationGuard(t *testing.T) {
	srv := fixture(t)
	test := srv.AddUser("TEST_auto_1")
	resident := srv.AddUser("ls55555")
	c, _ := newClient(t, srv, ipeye.Options{TestLogins: []string{"TEST_auto_1"}})
	ctx := context.Background()

	// Не тестовый логин вне боевого режима — отказ до любых запросов.
	before := srv.Count("GET /users/members")
	err := c.ChangePassword(ctx, "ls55555", "NewPass-123")
	if !errors.Is(err, ipeye.ErrMutationNotAllowed) || srv.Count("GET /users/members") != before {
		t.Fatalf("ожидался отказ без запросов: %v", err)
	}
	if strings.Contains(err.Error(), "55555") {
		t.Fatalf("логин жильца в ошибке: %v", err)
	}
	if err := c.DeletePseudoUser(ctx, "ls55555"); !errors.Is(err, ipeye.ErrMutationNotAllowed) {
		t.Fatalf("удаление: %v", err)
	}
	// Тестовый логин: пароль меняется, повторная смена — тоже успешна.
	for i := 0; i < 2; i++ {
		if err := c.ChangePassword(ctx, "TEST_auto_1", "example-777"); err != nil {
			t.Fatal(err)
		}
	}
	if len(srv.Patches) != 2 || srv.Patches[0]["id"] != float64(test) || srv.Patches[0]["password"] != "example-777" {
		t.Fatalf("PATCH: %+v", srv.Patches)
	}
	if _, ok := srv.Patches[0]["login"]; ok {
		t.Fatal("в PATCH не должно быть логина — меняется только пароль")
	}
	// Тестового логина нет в ЛК — ErrUserNotFound.
	srv.Users = srv.Users[1:]
	if err := c.ChangePassword(ctx, "TEST_auto_1", "x"); !errors.Is(err, ipeye.ErrUserNotFound) {
		t.Fatalf("нет пользователя: %v", err)
	}
	if len(srv.Deletes) != 0 || resident == 0 {
		t.Fatal("удалений не было")
	}
}

func TestLiveAllowsAnyLoginAndDeleteVerifies(t *testing.T) {
	srv := fixture(t)
	srv.AddUser("ls55555")
	c, _ := newClient(t, srv, ipeye.Options{Live: true})
	ctx := context.Background()
	if err := c.ChangePassword(ctx, "ls55555", "Pw-1"); err != nil {
		t.Fatal(err)
	}
	// Ответ на удаление — 502, пользователь остался: ошибка, без повтора DELETE.
	srv.Fail["DELETE /users/members"] = [2]int{502, 1}
	if err := c.DeletePseudoUser(ctx, "ls55555"); err == nil || srv.Count("DELETE /users/members") != 1 {
		t.Fatalf("неоднозначная ошибка: %v, DELETE %d", err, srv.Count("DELETE /users/members"))
	}
	// Удаление выполнено, но ответ потерян (502): пользователя больше нет — успех.
	id := srv.Users[0].ID
	srv.FailAfter["DELETE /users/members"] = [2]int{502, 1}
	if err := c.DeletePseudoUser(ctx, "ls55555"); err != nil || len(srv.Deletes) != 1 || srv.Deletes[0] != id {
		t.Fatalf("удаление: %v %v", err, srv.Deletes)
	}
	if srv.Count("DELETE /users/members") != 2 {
		t.Fatalf("DELETE: %d", srv.Count("DELETE /users/members"))
	}
}

// Транспорт не выпускает изменяющие запросы в обход методов клиента.
func TestTransportGuard(t *testing.T) {
	srv := fixture(t)
	srv.AddUser("TEST_auto_1")
	var sent []string
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		sent = append(sent, r.Method+" "+r.URL.Path)
		return http.DefaultTransport.RoundTrip(r)
	})
	c, _ := newClient(t, srv, ipeye.Options{Transport: rt, TestLogins: []string{"TEST_auto_1"}})
	if err := c.ChangePassword(context.Background(), "TEST_auto_1", "Pw-2"); err != nil {
		t.Fatal(err)
	}
	for _, s := range sent {
		if strings.HasPrefix(s, "PUT") || strings.HasPrefix(s, "POST /api/rest/alarms") {
			t.Fatalf("лишний запрос: %s", s)
		}
	}
	// Прямой PATCH без пометки контекста — не уходит.
	req, _ := http.NewRequest(http.MethodPatch, srv.BaseURL()+"/users/members", strings.NewReader(`{"id":1001,"password":"x"}`))
	if _, err := ipeye.GuardRoundTrip(rt, req); !errors.Is(err, ipeye.ErrMutationNotAllowed) {
		t.Fatalf("PATCH без разрешения: %v", err)
	}
	req, _ = http.NewRequest(http.MethodPut, srv.BaseURL()+"/favorites", strings.NewReader(`{}`))
	if _, err := ipeye.GuardRoundTrip(rt, req); !errors.Is(err, ipeye.ErrMutationNotAllowed) {
		t.Fatalf("PUT: %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAssignGroupIDs(t *testing.T) {
	groups := []ipeye.Group{{Name: "A"}, {Name: "B"}, {Name: "C", ParentID: 30}, {Name: "D", ParentID: 30}}
	devs := []ipeye.Device{{Devcode: "x", GroupID: 10}, {Devcode: "y", GroupID: 20}, {Devcode: "z", GroupID: 40}}
	ipeye.AssignGroupIDs(groups, devs)
	// Известны 10, 20, 30, 40 — ровно по числу групп: однозначно.
	if groups[0].ID != 10 || groups[1].ID != 20 || groups[2].ID != 30 || groups[3].ID != 40 || len(groups[3].Cameras) != 1 {
		t.Fatalf("однозначно: %+v", groups)
	}
	// Одна группа пустая и не родитель — однозначности нет, у каждой кандидаты.
	groups = append(groups, ipeye.Group{Name: "E"})
	ipeye.AssignGroupIDs(groups, devs)
	if groups[0].ID != 0 || len(groups[0].Candidates) != 1 || groups[0].Candidates[0] != 10 ||
		len(groups[4].Candidates) != 1 || groups[4].Candidates[0] != 40 || len(groups[2].Candidates) != 2 {
		t.Fatalf("неоднозначно: %+v", groups)
	}
	if !ipeye.GroupIDConsistent(groups, 1, 20) || ipeye.GroupIDConsistent(groups, 0, 40) {
		t.Fatal("проверка согласованности id и позиции")
	}

	// Якоря по названиям камер: пустая группа в начале, дальше — однозначно.
	groups = []ipeye.Group{{Name: "Пустая"}, {Name: "МКД Сайма 1"}, {Name: "МКД Кубанская 10"}, {Name: "Двор"}}
	devs = []ipeye.Device{
		{Devcode: "c1", GroupID: 10, Name: "Сайма 1 подъезд 2"}, {Devcode: "c2", GroupID: 10, Name: "Сайма 1 вход"},
		{Devcode: "c3", GroupID: 20, Name: "Кубанская 10 двор"},
		{Devcode: "c4", GroupID: 30, Name: "УК камера 7"},
	}
	ipeye.AssignGroupIDs(groups, devs)
	if groups[0].ID != 0 || len(groups[0].Candidates) != 0 ||
		groups[1].ID != 10 || groups[1].IDBy != "names" || len(groups[1].Cameras) != 2 ||
		groups[2].ID != 20 || groups[2].IDBy != "names" ||
		groups[3].ID != 30 || groups[3].IDBy != "order" {
		t.Fatalf("якоря: %+v", groups)
	}
	// Названия без подсказок — якорей нет, всё неоднозначно.
	for i := range devs {
		devs[i].Name = "камера"
	}
	ipeye.AssignGroupIDs(groups, devs)
	for _, g := range groups {
		if g.ID != 0 {
			t.Fatalf("без якорей id не определяется: %+v", groups)
		}
	}
}

func TestCheckAccess(t *testing.T) {
	watch := ipeye.Rights{OnlinePlay: true, ArchMap: true, ArchiveAlarms: true}
	user := map[string]ipeye.Rights{"c1": watch, "c2": watch}
	if a := ipeye.CheckAccess(user, []string{"c1", "c2"}); !a.Match() || a.Signature() != "" {
		t.Fatalf("совпадение: %+v", a)
	}
	a := ipeye.CheckAccess(map[string]ipeye.Rights{
		"c1": {OnlinePlay: true},                              // без архива
		"c3": watch,                                           // лишняя
		"c2": {OnlinePlay: true, ArchMap: true, DevDel: true}, // администратор
	}, []string{"c1", "c2", "c4"})
	if a.Match() || len(a.NoArchive) != 1 || len(a.Extra) != 1 || len(a.Admin) != 1 || len(a.Missing) != 1 ||
		a.Signature() != "missing=1,no_archive=1,extra=1,admin=1" {
		t.Fatalf("расхождения: %+v", a)
	}
	if ipeye.CheckAccess(nil, nil).Match() {
		t.Fatal("пустая группа не может совпасть")
	}
	// Камеры подъезда/этажа (allowed) сверх обязательных — не лишние; чужие — лишние.
	user = map[string]ipeye.Rights{"c1": watch, "c2": watch, "p1": watch}
	if a := ipeye.CheckAccessWith(user, []string{"c1", "c2"}, map[string]bool{"p1": true}); !a.Match() {
		t.Fatalf("с подъездом: %+v", a)
	}
	user["z9"] = watch
	if a := ipeye.CheckAccessWith(user, []string{"c1", "c2"}, map[string]bool{"p1": true}); a.Match() || len(a.Extra) != 1 {
		t.Fatalf("чужая камера: %+v", a)
	}
}

func TestMaskLogin(t *testing.T) {
	for in, want := range map[string]string{
		"ls12345":         "ls#####",
		"Ivanov_II":       "I********",
		"ivan1990":        "i***####",
		"anna@example.ru": "a**************",
		"":                "—",
	} {
		if got := ipeye.MaskLogin(in); got != want {
			t.Errorf("MaskLogin(%q) = %q, want %q", in, got, want)
		}
	}
}
