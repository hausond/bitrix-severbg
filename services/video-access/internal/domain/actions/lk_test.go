package actions

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/video-access/internal/domain/ipeye"
	"bitrix-auto/services/video-access/internal/domain/messages"
)

// Логины в тестах выдуманы.

type fakeLK struct {
	created []ipeye.NewUser
	granted map[string][]string
	err     error
}

func (f *fakeLK) CreateUser(_ context.Context, u ipeye.NewUser) (int64, error) {
	if f.err != nil {
		return 0, f.err
	}
	f.created = append(f.created, u)
	return 1, nil
}

func (f *fakeLK) GrantWatch(_ context.Context, login string, devcodes []string) error {
	if f.err != nil {
		return f.err
	}
	if f.granted == nil {
		f.granted = map[string][]string{}
	}
	f.granted[login] = devcodes
	return nil
}

func lkProvisioner(t *testing.T, lk *fakeLK, shadow bool) (LKProvisioner, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	tmpl, err := messages.Load(os.DirFS(filepath.Join("..", "..", "..", "templates")))
	if err != nil {
		t.Fatal(err)
	}
	fb := TodoProvisioner{CRM: ShadowCRM{Log: log}, Users: ShadowUsers{Log: log}, Templates: tmpl, Deadline: time.Hour, MaskLogin: true}
	return LKProvisioner{LK: lk, Fallback: fb, NewPassword: func() (string, error) { return "Init234Pw", nil }, Shadow: shadow, Log: log}, &buf
}

func TestLKProvisioner(t *testing.T) {
	ctx := context.Background()
	lk := &fakeLK{}
	p, buf := lkProvisioner(t, lk, false)
	create := UserRequest{Kind: RequestCreate, DealID: 7, Login: "TEST10_kv5", Group: "МКД Тестовая 10", Cameras: []string{"c1", "c2"}}

	res, err := p.RequestUser(ctx, create)
	if err != nil || !res.Created || res.Ref != "" || len(lk.created) != 1 {
		t.Fatalf("создание: %+v %v", res, err)
	}
	if u := lk.created[0]; u.Login != "TEST10_kv5" || u.Password != "Init234Pw" || len(u.Devcodes) != 2 || !strings.Contains(u.Comment, "сделка 7") {
		t.Fatalf("создано: %+v", u)
	}
	fix := UserRequest{Kind: RequestFixRights, DealID: 7, Login: "TEST10_kv5", Cameras: []string{"c3"}}
	if res, err := p.RequestUser(ctx, fix); err != nil || !res.Created || len(lk.granted["TEST10_kv5"]) != 1 {
		t.Fatalf("права: %+v %v", res, err)
	}

	// Ручные случаи — дело сотруднику (в тесте — теневой CRM, ссылка todo:0).
	for name, r := range map[string]UserRequest{
		"manual_extra":    {Kind: RequestCreate, DealID: 8, Login: "TEST10_kv6", Cameras: []string{"c1"}, ManualExtra: true},
		"unfixable":       {Kind: RequestFixRights, DealID: 8, Login: "TEST10_kv6", Cameras: []string{"c1"}, Unfixable: true},
		"без камер":       {Kind: RequestCreate, DealID: 8, Login: "TEST10_kv6"},
		"логин не для ЛК": {Kind: RequestCreate, DealID: 8, Login: "Тест/6", Cameras: []string{"c1"}},
	} {
		res, err := p.RequestUser(ctx, r)
		if err != nil || res.Created || res.Ref != "todo:0" {
			t.Fatalf("%s: %+v %v", name, res, err)
		}
	}
	if len(lk.created) != 1 {
		t.Fatalf("ручные случаи ушли в ЛК: %d", len(lk.created))
	}

	// Логин занят, пользователь со спецправами — дело; отказ до запроса — ErrNotApplied;
	// неоднозначная ошибка — как есть.
	for name, c := range map[string]struct {
		err        error
		todo       bool
		notApplied bool
	}{
		"занят":       {&ipeye.Error{Kind: ipeye.KindLoginTaken, NotApplied: true}, true, false},
		"спецправа":   {&ipeye.Error{Kind: ipeye.KindSpecialAccess, NotApplied: true}, true, false},
		"проверка":    {&ipeye.Error{Kind: ipeye.KindValidation, NotApplied: true}, false, true},
		"не тестовый": {&ipeye.Error{Kind: ipeye.KindMutationNotAllowed}, false, true},
		"сеть":        {&ipeye.Error{Kind: ipeye.KindTransport}, false, false},
		"спецправа включились": {&ipeye.Error{Kind: ipeye.KindSpecialAccess}, false, false},
	} {
		lk.err = c.err
		res, err := p.RequestUser(ctx, create)
		switch {
		case c.todo && (err != nil || res.Ref != "todo:0"):
			t.Fatalf("%s: ожидалось дело: %+v %v", name, res, err)
		case !c.todo && err == nil:
			t.Fatalf("%s: ожидалась ошибка", name)
		case !c.todo && errors.Is(err, ErrNotApplied) != c.notApplied:
			t.Fatalf("%s: ErrNotApplied=%v: %v", name, errors.Is(err, ErrNotApplied), err)
		}
	}
	if strings.Contains(buf.String(), "Init234Pw") {
		t.Fatal("пароль в логе")
	}
}

func TestLKProvisionerShadow(t *testing.T) {
	lk := &fakeLK{}
	p, buf := lkProvisioner(t, lk, true)
	res, err := p.RequestUser(context.Background(), UserRequest{Kind: RequestCreate, DealID: 7, Login: "TEST10_kv5", Cameras: []string{"c1"}})
	if err != nil || res.Created || res.Ref != "" || len(lk.created) != 0 {
		t.Fatalf("тень: %+v %v %d", res, err, len(lk.created))
	}
	if out := buf.String(); !strings.Contains(out, "shadow: IPEYE веб-ЛК") || strings.Contains(out, "TEST10_kv5") {
		t.Fatalf("лог: %s", out)
	}
}
