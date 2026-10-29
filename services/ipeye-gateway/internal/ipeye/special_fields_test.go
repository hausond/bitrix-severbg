package ipeye_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"bitrix-auto/services/ipeye-gateway/internal/ipeye"
	"bitrix-auto/services/ipeye-gateway/internal/ipeye/ipeyetest"
)

// TestLKGuard_SpecialFieldsNeverSent — защита шлюза в транспорте: ни одно поле
// специальных прав не уходит в веб-ЛК ни при создании, ни при правке, с любым
// значением (ЛК включает право самим наличием поля, даже «=0» или пустого).
func TestLKGuard_SpecialFieldsNeverSent(t *testing.T) {
	add := &ipeye.LKMutationForTest{Route: "proc_sub_user_add", Login: "TEST_auto_8", GroupID: "502"}
	edit := &ipeye.LKMutationForTest{Route: "proc_sub_user_edit_multi", Login: "TEST_auto_8", SubUser: "42"}
	bodies := map[string]struct {
		route string
		body  url.Values
		mut   *ipeye.LKMutationForTest
	}{
		"add": {"proc_sub_user_add", url.Values{"step": {"step-3"}, "sub_user": {""}, "group_id": {"502"},
			"login": {"TEST_auto_8"}, "pass": {"x1y2z3"}, "devices[]": {"1"}}, add},
		"edit": {"proc_sub_user_edit_multi", url.Values{"step": {"step-3"}, "sub_user": {"42"},
			"login": {"TEST_auto_8"}, "devices[]": {"1"}}, edit},
	}
	for name, b := range bodies {
		if err := guardReq(t, b.route, b.body, b.mut); err != nil {
			t.Fatalf("%s без специальных прав должен пройти: %v", name, err)
		}
		for _, field := range ipeyetest.LKSpecial {
			for _, value := range []string{"0", "1", "", "off"} {
				body := url.Values{}
				for k, v := range b.body {
					body[k] = v
				}
				body.Set(field, value)
				if err := guardReq(t, b.route, body, b.mut); !errors.Is(err, ipeye.ErrMutationNotAllowed) {
					t.Errorf("%s: поле %s=%q пропущено транспортом (%v)", name, field, value, err)
				}
			}
		}
	}
}

// TestObserver_CalledWithoutLogins — наблюдатель обращений получает каждую
// операцию; в op нет логинов (только метод, путь API или route веб-ЛК и шаг).
func TestObserver_CalledWithoutLogins(t *testing.T) {
	var ops []string
	obs := func(op string, _ error) { ops = append(ops, op) }

	srv := fixture(t)
	srv.AddUser("TEST_auto_1")
	c, _ := newClient(t, srv, ipeye.Options{TestLogins: []string{"TEST_auto_1"}, Observer: obs})
	if err := c.ChangePassword(context.Background(), "TEST_auto_1", "example-1"); err != nil {
		t.Fatal(err)
	}
	lksrv := lkFixture(t)
	lk, _ := newLK(t, lksrv, ipeye.LKOptions{Observer: obs})
	if _, _, err := lk.Create(context.Background(), ipeye.NewUser{Login: "TEST_auto_7", Password: "Pwexample1", Devcodes: []string{"c1"}}); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(ops, "\n")
	for _, want := range []string{"POST /users/login", "GET /users/members", "PATCH /users/members",
		"POST proc_login", "POST proc_sub_users_list", "POST proc_sub_user_add step-3"} {
		if !strings.Contains(joined, want) {
			t.Errorf("нет операции %q в %v", want, ops)
		}
	}
	if strings.Contains(joined, "TEST_auto") {
		t.Errorf("логин в операциях наблюдателя: %v", ops)
	}
}

// TestLKCreate_CreatedFlagAndExplicitGroup — признак created и явная группа.
func TestLKCreate_CreatedFlagAndExplicitGroup(t *testing.T) {
	srv := lkFixture(t)
	lk, _ := newLK(t, srv, ipeye.LKOptions{})
	ctx := context.Background()
	id, created, err := lk.Create(ctx, ipeye.NewUser{Login: "TEST_auto_7", Password: "Pwexample1", Devcodes: []string{"c1"}, GroupID: 501})
	if err != nil || !created || id == 0 {
		t.Fatalf("создание: %d %v %v", id, created, err)
	}
	if u := srv.User("TEST_auto_7"); u.GroupID != 501 {
		t.Fatalf("группа %d, ожидалась явная 501", u.GroupID)
	}
	again, created, err := lk.Create(ctx, ipeye.NewUser{Login: "TEST_auto_7", Password: "Pwexample1", Devcodes: []string{"c1"}})
	if err != nil || created || again != id {
		t.Fatalf("повтор: %d %v %v", again, created, err)
	}
	_, _, err = lk.Create(ctx, ipeye.NewUser{Login: "TEST_auto_8", Password: "Pwexample1", Devcodes: []string{"c1"}, GroupID: 503})
	if !errors.Is(err, ipeye.ErrSpecialAccess) || !ipeye.IsNotApplied(err) {
		t.Fatalf("группа со специальными правами: %v", err)
	}
	_, _, err = lk.Create(ctx, ipeye.NewUser{Login: "TEST_auto_8", Password: "Pwexample1", Devcodes: []string{"c1"}, GroupID: 999})
	if !errors.Is(err, ipeye.ErrValidation) || !ipeye.IsNotApplied(err) {
		t.Fatalf("нет группы: %v", err)
	}
	u, found, err := lk.FindUser(ctx, "test_auto_7")
	if err != nil || !found || u.ID != id {
		t.Fatalf("FindUser без учёта регистра: %+v %v %v", u, found, err)
	}
	if blocked, _ := lk.LoginBlocked(); blocked {
		t.Fatal("вход не должен быть приостановлен")
	}
}
