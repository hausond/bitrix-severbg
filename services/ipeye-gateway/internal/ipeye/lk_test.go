package ipeye_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/ipeye-gateway/internal/ipeye"
	"bitrix-auto/services/ipeye-gateway/internal/ipeye/ipeyetest"
)

// Все логины, названия и номера в тестах выдуманы.

func lkFixture(t *testing.T) *ipeyetest.LKServer {
	srv := ipeyetest.NewLK(t)
	srv.Groups = []ipeyetest.LKGroup{
		{ID: 501, Name: "Archive"},
		{ID: 502, Name: "users"},
		{ID: 503, Name: "Стрим", Special: map[string]bool{"balance_visibility": true}},
	}
	srv.Devices = []ipeyetest.LKDevice{
		{ID: 7001, Devcode: "c1", Group: 100},
		{ID: 7002, Devcode: "c2", Group: 100},
		{ID: 7003, Devcode: "c3", Group: 200},
	}
	return srv
}

func newLK(t *testing.T, srv *ipeyetest.LKServer, opts ipeye.LKOptions) (*ipeye.LK, *strings.Builder) {
	t.Helper()
	logs := &strings.Builder{}
	opts.URL = srv.URL()
	if opts.Login == "" {
		opts.Login, opts.Password = ipeyetest.Login, ipeyetest.Password
	}
	if opts.UserGroup == "" {
		opts.UserGroup = "users"
	}
	if opts.TestLogins == nil {
		opts.TestLogins = []string{"TEST_auto_7", "TEST_auto_8"}
	}
	opts.RateLimitRPS, opts.RateLimitBurst = 1000, 1000
	opts.RetryBaseDelay = time.Millisecond
	opts.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, err := ipeye.NewLK(opts)
	if err != nil {
		t.Fatal(err)
	}
	return c, logs
}

// noSpecialFields — ни в одном теле мастера нет полей специальных прав и email.
func noSpecialFields(t *testing.T, srv *ipeyetest.LKServer) {
	t.Helper()
	for i, b := range srv.Bodies {
		for _, f := range append(ipeyetest.LKSpecial, "email", "pass_change", "pass_email_recover") {
			if _, ok := b[f]; ok {
				t.Fatalf("тело %d несёт поле %q: %v", i, f, b)
			}
		}
	}
}

func TestLKCreateUser(t *testing.T) {
	srv := lkFixture(t)
	srv.AddUser("TEST10_kv9001", 502)
	lk, logs := newLK(t, srv, ipeye.LKOptions{})
	ctx := context.Background()

	id, err := lk.CreateUser(ctx, ipeye.NewUser{Login: "TEST_auto_7", Password: "Pwexample1", Devcodes: []string{"c1", "c3"}, Comment: "сделка 1"})
	if err != nil {
		t.Fatal(err)
	}
	u := srv.User("TEST_auto_7")
	if u == nil || u.ID != id || u.GroupID != 502 || u.Password != "Pwexample1" || u.Comments != "сделка 1" {
		t.Fatalf("пользователь: %+v, id %d", u, id)
	}
	for _, f := range ipeyetest.LKSpecial {
		if u.Special[f] {
			t.Fatalf("включено %s", f)
		}
	}
	want := map[int64]bool{7001: true, 7003: true}
	if len(u.Perms) != 2 {
		t.Fatalf("права: %v", u.Perms)
	}
	for dev, p := range u.Perms {
		if !want[dev] || !p["live"] || !p["archive"] {
			t.Fatalf("права на %d: %v", dev, p)
		}
	}
	if srv.Calls["proc_sub_user_add step-1"] != 1 || srv.Calls["proc_sub_user_add step-2"] != 1 || srv.Calls["proc_sub_user_add step-3"] != 1 {
		t.Fatalf("шаги: %v", srv.Calls)
	}
	noSpecialFields(t, srv)
	if strings.Contains(logs.String(), "Pwexample1") || strings.Contains(logs.String(), ipeyetest.Password) {
		t.Fatal("пароль в логе")
	}

	// Уже есть — не создаётся второй раз.
	again, err := lk.CreateUser(ctx, ipeye.NewUser{Login: "TEST_AUTO_7", Password: "Pwexample1", Devcodes: []string{"c1"}})
	if err == nil {
		// TEST_AUTO_7 не тестовый логин — должен быть отказ до запросов.
		t.Fatalf("не тестовый логин принят: %d", again)
	}
	again, err = lk.CreateUser(ctx, ipeye.NewUser{Login: "TEST_auto_7", Password: "Pwexample1", Devcodes: []string{"c1"}})
	if err != nil || again != id || srv.Calls["proc_sub_user_add step-3"] != 1 {
		t.Fatalf("повтор: %d, %v, %v", again, err, srv.Calls)
	}
}

func TestLKCreateRefusals(t *testing.T) {
	srv := lkFixture(t)
	lk, _ := newLK(t, srv, ipeye.LKOptions{})
	ctx := context.Background()

	// Не тестовый логин вне боевого режима — отказ без единого запроса.
	_, err := lk.CreateUser(ctx, ipeye.NewUser{Login: "TEST10_kv9005", Password: "example-pass-123", Devcodes: []string{"c1"}})
	if !errors.Is(err, ipeye.ErrMutationNotAllowed) || !ipeye.IsNotApplied(err) || len(srv.Calls) != 0 {
		t.Fatalf("не тестовый: %v, %v", err, srv.Calls)
	}
	// Неизвестная камера, плохой пароль — до мастера.
	if _, err := lk.CreateUser(ctx, ipeye.NewUser{Login: "TEST_auto_7", Password: "Pwexample1", Devcodes: []string{"nope"}}); !errors.Is(err, ipeye.ErrValidation) || !ipeye.IsNotApplied(err) {
		t.Fatalf("неизвестная камера: %v", err)
	}
	if _, err := lk.CreateUser(ctx, ipeye.NewUser{Login: "TEST_auto_7", Password: "пароль_example", Devcodes: []string{"c1"}}); !errors.Is(err, ipeye.ErrValidation) {
		t.Fatalf("пароль — %v", err)
	}
	if srv.Calls["proc_sub_user_add step-1"] != 0 {
		t.Fatalf("мастер вызван: %v", srv.Calls)
	}
	// Логин занят в другом кабинете — ErrLoginTaken на step-1.
	srv.Taken = map[string]bool{strings.ToLower("TEST_auto_7"): true}
	_, err = lk.CreateUser(ctx, ipeye.NewUser{Login: "TEST_auto_7", Password: "Pwexample1", Devcodes: []string{"c1"}})
	if !errors.Is(err, ipeye.ErrLoginTaken) || !ipeye.IsNotApplied(err) || srv.Calls["proc_sub_user_add step-3"] != 0 {
		t.Fatalf("занят: %v, %v", err, srv.Calls)
	}
	if strings.Contains(err.Error(), "TEST_auto_7") {
		t.Fatalf("логин в ошибке: %v", err)
	}
	srv.Taken = nil
	// Группа со специальными правами — не назначается.
	lk2, _ := newLK(t, srv, ipeye.LKOptions{UserGroup: "Стрим"})
	if _, err := lk2.CreateUser(ctx, ipeye.NewUser{Login: "TEST_auto_7", Password: "Pwexample1", Devcodes: []string{"c1"}}); !errors.Is(err, ipeye.ErrSpecialAccess) {
		t.Fatalf("группа со спецправами: %v", err)
	}
	// Группа с правами на камеры — тоже.
	srv.Groups[0].Perms = map[int64]bool{7002: true}
	lk3, _ := newLK(t, srv, ipeye.LKOptions{UserGroup: "Archive"})
	if _, err := lk3.CreateUser(ctx, ipeye.NewUser{Login: "TEST_auto_7", Password: "Pwexample1", Devcodes: []string{"c1"}}); !errors.Is(err, ipeye.ErrSpecialAccess) {
		t.Fatalf("группа с камерами: %v", err)
	}
	if srv.User("TEST_auto_7") != nil {
		t.Fatal("пользователь создан")
	}
}

func TestLKCreateLostResponse(t *testing.T) {
	srv := lkFixture(t)
	srv.FailAfter["proc_sub_user_add step-3"] = [2]int{502, 1}
	lk, logs := newLK(t, srv, ipeye.LKOptions{})
	id, err := lk.CreateUser(context.Background(), ipeye.NewUser{Login: "TEST_auto_7", Password: "Pwexample1", Devcodes: []string{"c1"}})
	if err != nil || id == 0 || srv.Calls["proc_sub_user_add step-3"] != 1 {
		t.Fatalf("потерянный ответ: %d, %v, %v", id, err, srv.Calls)
	}
	if !strings.Contains(logs.String(), "создание выполнено") {
		t.Fatalf("лог: %s", logs)
	}
}

func TestLKCreateForcedSpecialIsRemoved(t *testing.T) {
	srv := lkFixture(t)
	srv.ForceSpecial = "devices_access"
	lk, _ := newLK(t, srv, ipeye.LKOptions{})
	_, err := lk.CreateUser(context.Background(), ipeye.NewUser{Login: "TEST_auto_7", Password: "Pwexample1", Devcodes: []string{"c1"}})
	if !errors.Is(err, ipeye.ErrSpecialAccess) || ipeye.IsNotApplied(err) {
		t.Fatalf("ожидалась ошибка спецправ: %v", err)
	}
	if u := srv.User("TEST_auto_7"); u == nil || u.Special["devices_access"] {
		t.Fatalf("спецправо не снято: %+v", u)
	}
	noSpecialFields(t, srv)
}

func TestLKGrantWatch(t *testing.T) {
	srv := lkFixture(t)
	u := srv.AddUser("TEST_auto_8", 502)
	u.Email, u.Comments = "x@example.com", "заметка"
	u.Perms[7002] = map[string]bool{"live": true}
	lk, _ := newLK(t, srv, ipeye.LKOptions{})
	ctx := context.Background()

	if err := lk.GrantWatch(ctx, "TEST_auto_8", []string{"c1", "c3"}); err != nil {
		t.Fatal(err)
	}
	if !u.Perms[7001]["archive"] || !u.Perms[7003]["live"] || !u.Perms[7002]["live"] || u.Perms[7002]["archive"] {
		t.Fatalf("права: %v", u.Perms)
	}
	if u.Email != "x@example.com" || u.Comments != "заметка" || u.GroupID != 502 {
		t.Fatalf("правка задела прочие поля: %+v", u)
	}
	noSpecialFields(t, srv)
	for _, b := range srv.Bodies {
		if _, ok := b["group_id"]; ok {
			t.Fatalf("правка несёт group_id: %v", b)
		}
		if _, ok := b["pass"]; ok {
			t.Fatalf("правка несёт pass: %v", b)
		}
	}

	// Пользователь со специальными правами (сотрудник) — не меняется.
	staff := srv.AddUser("TEST_auto_7", 502)
	staff.Special["sub_admin_access"] = true
	calls := srv.Calls["proc_sub_user_edit_multi step-3"]
	err := lk.GrantWatch(ctx, "TEST_auto_7", []string{"c1"})
	if !errors.Is(err, ipeye.ErrSpecialAccess) || !ipeye.IsNotApplied(err) || srv.Calls["proc_sub_user_edit_multi step-3"] != calls || !staff.Special["sub_admin_access"] {
		t.Fatalf("сотрудник: %v", err)
	}
	// Не тестовый логин — отказ без запросов; нет пользователя — ErrUserNotFound.
	before := len(srv.Bodies)
	if err := lk.GrantWatch(ctx, "TEST10_kv9001", []string{"c1"}); !errors.Is(err, ipeye.ErrMutationNotAllowed) || len(srv.Bodies) != before {
		t.Fatalf("не тестовый: %v", err)
	}
	if err := lk.GrantWatch(ctx, "TEST_auto_9", []string{"c1"}); !errors.Is(err, ipeye.ErrMutationNotAllowed) {
		t.Fatalf("TEST_auto_9 вне списка: %v", err)
	}
	lkLive, _ := newLK(t, srv, ipeye.LKOptions{Live: true})
	if err := lkLive.GrantWatch(ctx, "TESTnobody_kv1", []string{"c1"}); !errors.Is(err, ipeye.ErrUserNotFound) {
		t.Fatalf("нет пользователя: %v", err)
	}
}

func TestLKSessionAndLogin(t *testing.T) {
	srv := lkFixture(t)
	for i := 0; i < 5; i++ {
		srv.AddUser("user_kv"+string(rune('1'+i)), 502)
	}
	srv.PageSize = 2
	lk, _ := newLK(t, srv, ipeye.LKOptions{})
	ctx := context.Background()

	users, err := lk.ListUsers(ctx)
	if err != nil || len(users) != 5 || srv.Calls["proc_login"] != 1 {
		t.Fatalf("список постранично: %d, %v, %v", len(users), err, srv.Calls)
	}
	// Сессия истекла — вход заново и повтор.
	srv.ExpireSessions()
	if _, err := lk.ListUserGroups(ctx); err != nil || srv.Calls["proc_login"] != 2 {
		t.Fatalf("повторный вход: %v, %v", err, srv.Calls)
	}

	// Неверный пароль — отказ и пауза: второй вызов не пытается войти.
	bad, _ := newLK(t, srv, ipeye.LKOptions{Password: "wrong-example", Login: ipeyetest.Login})
	_, err = bad.ListUsers(ctx)
	if !errors.Is(err, ipeye.ErrUnauthorized) || strings.Contains(err.Error(), "wrong-example") {
		t.Fatalf("неверный пароль — %v", err)
	}
	logins := srv.Calls["proc_login"]
	if _, err := bad.ListUsers(ctx); !errors.Is(err, ipeye.ErrUnauthorized) || srv.Calls["proc_login"] != logins {
		t.Fatalf("пауза после отказа: %v, %v", err, srv.Calls)
	}

	// Капча — не обходится, ошибка временная.
	srv.Captcha = true
	cap, _ := newLK(t, srv, ipeye.LKOptions{})
	_, err = cap.ListUsers(ctx)
	if !errors.Is(err, ipeye.ErrCaptcha) || !ipeye.IsTemporary(err) {
		t.Fatalf("капча: %v", err)
	}
}

// guardReq — запрос мимо клиента прямо в защитный транспорт.
func guardReq(t *testing.T, route string, body url.Values, mut *ipeye.LKMutationForTest) error {
	t.Helper()
	ctx := context.Background()
	if mut != nil {
		ctx = ipeye.WithLKMutation(ctx, *mut)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://lk.invalid/index.php?route="+route, strings.NewReader(body.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	ok := okTransport{}
	_, err = ipeye.LKGuardRoundTrip(ok, req)
	return err
}

type okTransport struct{}

func (okTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
}

func TestLKGuardTransport(t *testing.T) {
	edit := &ipeye.LKMutationForTest{Route: "proc_sub_user_edit_multi", Login: "TEST_auto_8", SubUser: "42"}
	add := &ipeye.LKMutationForTest{Route: "proc_sub_user_add", Login: "TEST_auto_8", GroupID: "502"}
	good := url.Values{"step": {"step-3"}, "sub_user": {"42"}, "login": {"TEST_auto_8"}, "devices[]": {"1", "2"},
		"permissions[online_play][online_play]": {"1"}, "permissions[archive_alarms][archive_alarms]": {"1"}}
	if err := guardReq(t, "proc_sub_user_edit_multi", good, edit); err != nil {
		t.Fatalf("разрешённая правка: %v", err)
	}
	newUser := url.Values{"step": {"step-1"}, "sub_user": {""}, "group_id": {"502"}, "login": {"TEST_auto_8"}, "pass": {"x1y2z3"}, "comments": {""}}
	if err := guardReq(t, "proc_sub_user_add", newUser, add); err != nil {
		t.Fatalf("разрешённое создание: %v", err)
	}
	if err := guardReq(t, "proc_sub_users_list", url.Values{"draw": {"1"}}, nil); err != nil {
		t.Fatalf("чтение: %v", err)
	}
	with := func(base url.Values, k, v string) url.Values {
		out := url.Values{}
		for kk, vv := range base {
			out[kk] = vv
		}
		out.Set(k, v)
		return out
	}
	bad := map[string]struct {
		route string
		body  url.Values
		mut   *ipeye.LKMutationForTest
	}{
		"без метки":                 {"proc_sub_user_edit_multi", good, nil},
		"sub_admin_access=0":        {"proc_sub_user_edit_multi", with(good, "sub_admin_access", "0"), edit},
		"devices_access":            {"proc_sub_user_edit_multi", with(good, "devices_access", "1"), edit},
		"balance_visibility":        {"proc_sub_user_edit_multi", with(good, "balance_visibility", ""), edit},
		"email":                     {"proc_sub_user_edit_multi", with(good, "email", ""), edit},
		"другое право":              {"proc_sub_user_edit_multi", with(good, "permissions[dev_edit][dev_edit]", "1"), edit},
		"право не 1":                {"proc_sub_user_edit_multi", with(good, "permissions[online_play][online_play]", "0"), edit},
		"чужой логин":               {"proc_sub_user_edit_multi", with(good, "login", "TEST10_kv9001"), edit},
		"чужой sub_user":            {"proc_sub_user_edit_multi", with(good, "sub_user", "43"), edit},
		"правка с group_id":         {"proc_sub_user_edit_multi", with(good, "group_id", "502"), edit},
		"чужая группа":              {"proc_sub_user_add", with(newUser, "group_id", "501"), add},
		"метка другого маршрута":    {"proc_sub_user_add", newUser, edit},
		"удаление группы":           {"proc_sub_user_group_del", url.Values{"id": {"502"}}, nil},
		"выход":                     {"proc_logout", url.Values{}, nil},
		"правка группы псевдопольз": {"proc_sub_user_group_edit", url.Values{"id": {"502"}}, nil},
	}
	for name, c := range bad {
		if err := guardReq(t, c.route, c.body, c.mut); !errors.Is(err, ipeye.ErrMutationNotAllowed) {
			t.Errorf("%s: пропущено (%v)", name, err)
		}
	}
}
