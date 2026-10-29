package domain

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParseWriteMode(t *testing.T) {
	cases := map[string]struct {
		in   string
		want WriteMode
		bad  bool
	}{
		"empty_is_off": {in: "", want: WriteOff},
		"off":          {in: "off", want: WriteOff},
		"test_logins":  {in: " Test_Logins ", want: WriteTestLogins},
		"all":          {in: "all", want: WriteAll},
		"unknown":      {in: "live", bad: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ParseWriteMode(c.in)
			if (err != nil) != c.bad || got != c.want {
				t.Errorf("ParseWriteMode(%q) = %q, %v", c.in, got, err)
			}
		})
	}
}

func TestNewGuard_Validation(t *testing.T) {
	if _, err := NewGuard(WriteTestLogins, nil); err == nil {
		t.Error("test_logins без логинов: ожидалась ошибка")
	}
	if _, err := NewGuard(WriteTestLogins, []string{" ", ""}); err == nil {
		t.Error("test_logins с пустыми логинами: ожидалась ошибка")
	}
	if _, err := NewGuard(WriteOff, []string{"TEST bad login"}); err == nil || strings.Contains(err.Error(), "TEST bad") {
		t.Errorf("неверный тестовый логин: %v (значение в ошибку не попадает)", err)
	}
	if _, err := NewGuard("live", nil); err == nil {
		t.Error("неизвестный режим: ожидалась ошибка")
	}
	g, err := NewGuard(WriteTestLogins, []string{" TEST_s10_9 ", "TEST_s10_8"})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.TestLogins()) != 2 || !g.IsTestLogin("TEST_s10_9") || g.IsTestLogin("test_s10_9") {
		t.Errorf("тестовые логины: %v", g.TestLogins())
	}
}

func TestGuard_AllowWrite(t *testing.T) {
	off, _ := NewGuard(WriteOff, []string{"TEST_s10_9"})
	test, _ := NewGuard(WriteTestLogins, []string{"TEST_s10_9"})
	all, _ := NewGuard(WriteAll, nil)
	var zero Guard
	cases := map[string]struct {
		g     Guard
		login string
		ok    bool
	}{
		"off_test_login":        {g: off, login: "TEST_s10_9"},
		"zero_value_is_off":     {g: zero, login: "TEST_s10_9"},
		"test_logins_allowed":   {g: test, login: "TEST_s10_9", ok: true},
		"test_logins_other":     {g: test, login: "TEST_kv1"},
		"test_logins_case_diff": {g: test, login: "test_s10_9"},
		"all":                   {g: all, login: "TEST_kv1", ok: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := c.g.AllowWrite(c.login)
			var ge *GuardError
			if c.ok != (err == nil) || (err != nil && !errors.As(err, &ge)) {
				t.Fatalf("AllowWrite = %v", err)
			}
			if err != nil && strings.Contains(err.Error(), c.login) {
				t.Errorf("логин в тексте ошибки: %v", err)
			}
		})
	}
	if zero.Mode() != WriteOff || test.Mode() != WriteTestLogins {
		t.Error("Mode()")
	}
}

func TestCheckFields(t *testing.T) {
	pw := func(s string) *string { return &s }
	id := func(n int64) *int64 { return &n }
	long := strings.Repeat("я", MaxCommentLen+1)
	many := make([]string, MaxDevcodes+1)
	for i := range many {
		many[i] = fmt.Sprintf("c%d", i)
	}
	cases := map[string]struct {
		err   error
		field string
	}{
		"login_ok":           {err: CheckLogin("login", "TEST_s10_9")},
		"login_short":        {err: CheckLogin("login", "ab"), field: "login"},
		"login_cyrillic":     {err: CheckLogin("login", "ТЕСТ_1"), field: "login"},
		"password_ok":        {err: CheckPassword(pw("abc-example_1"))},
		"password_missing":   {field: "password", err: CheckPassword(nil)},
		"password_long":      {err: CheckPassword(pw(strings.Repeat("a", 17))), field: "password"},
		"devcodes_ok":        {err: CheckDevcodes([]string{"c1", "c2"})},
		"devcodes_empty":     {err: CheckDevcodes(nil), field: "devcodes"},
		"devcodes_too_many":  {err: CheckDevcodes(many), field: "devcodes"},
		"devcodes_duplicate": {err: CheckDevcodes([]string{"c1", "c1"}), field: "devcodes[1]"},
		"devcodes_blank":     {err: CheckDevcodes([]string{" c1"}), field: "devcodes[0]"},
		"devcodes_too_long":  {err: CheckDevcodes([]string{strings.Repeat("c", MaxDevcodeLen+1)}), field: "devcodes[0]"},
		"comment_nil":        {err: CheckComment(nil)},
		"comment_ok":         {err: CheckComment(pw("сделка 1"))},
		"comment_long":       {err: CheckComment(&long), field: "comment"},
		"group_nil":          {err: CheckUserGroup(nil)},
		"group_ok":           {err: CheckUserGroup(id(3343))},
		"group_zero":         {err: CheckUserGroup(id(0)), field: "user_group_id"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var fe *FieldError
			switch {
			case c.field == "" && c.err != nil:
				t.Fatalf("ошибка не ожидалась: %v", c.err)
			case c.field != "" && (!errors.As(c.err, &fe) || fe.Field != c.field):
				t.Fatalf("ожидалась ошибка поля %s, получено %v", c.field, c.err)
			case c.field != "" && !strings.HasPrefix(c.err.Error(), c.field+": "):
				t.Fatalf("текст ошибки: %v", c.err)
			}
		})
	}
}

func TestIdempotency(t *testing.T) {
	for key, want := range map[string]bool{
		"video-access:deal:9001:set-password:1":    true,
		"video-access:pseudo-user:create":          true,
		"ab":                                       false,
		"Video-Access:deal:1":                      false,
		"video-access:deal 1":                      false,
		"video-access:" + strings.Repeat("x", 200): false,
	} {
		if got := ValidIdempotencyKey(key); got != want {
			t.Errorf("ValidIdempotencyKey(%q) = %v", key, got)
		}
	}
	secret := []byte("example-secret")
	a := RequestFingerprint(secret, OpSetPseudoUserPassword, "TEST_s10_9", []byte(`{"password":"example1"}`))
	if a != RequestFingerprint(secret, OpSetPseudoUserPassword, "TEST_s10_9", []byte(`{"password":"example1"}`)) {
		t.Error("отпечаток не детерминирован")
	}
	for name, other := range map[string]string{
		"body":   RequestFingerprint(secret, OpSetPseudoUserPassword, "TEST_s10_9", []byte(`{"password":"example2"}`)),
		"target": RequestFingerprint(secret, OpSetPseudoUserPassword, "TEST_s10_8", []byte(`{"password":"example1"}`)),
		"op":     RequestFingerprint(secret, OpDeletePseudoUser, "TEST_s10_9", []byte(`{"password":"example1"}`)),
		"secret": RequestFingerprint([]byte("example-other"), OpSetPseudoUserPassword, "TEST_s10_9", []byte(`{"password":"example1"}`)),
	} {
		if other == a {
			t.Errorf("отпечаток не зависит от %s", name)
		}
	}
	if strings.Contains(a, "example1") || len(a) != 64 {
		t.Errorf("отпечаток: %q", a)
	}
	for status, want := range map[int]bool{200: true, 201: true, 204: true, 504: true, 400: false, 403: false, 409: false, 429: false, 502: false, 500: false} {
		if IsStorableResult(status) != want {
			t.Errorf("IsStorableResult(%d)", status)
		}
	}
	if MinIdempotencyTTL != 24*time.Hour {
		t.Error("MinIdempotencyTTL")
	}
}

func TestOperation_IsWrite(t *testing.T) {
	for op, want := range map[Operation]bool{
		OpGetSnapshot: false, OpGetPseudoUser: false, OpCreatePseudoUser: true,
		OpGrantPseudoUserWatch: true, OpSetPseudoUserPassword: true, OpDeletePseudoUser: true,
	} {
		if op.IsWrite() != want {
			t.Errorf("%s.IsWrite() != %v", op, want)
		}
	}
}

func TestLogPath(t *testing.T) {
	isTest := func(l string) bool { return l == "TEST_s10_9" }
	mask := func(l string) string { return l[:1] + strings.Repeat("*", len(l)-1) }
	// Пути — по строке на поле: так ни одна строка не держит «…/password» рядом с «:».
	cases := []struct{ in, want string }{
		{
			in:   "/v1/snapshot",
			want: "/v1/snapshot",
		},
		{
			in:   "/v1/pseudo-users",
			want: "/v1/pseudo-users",
		},
		{
			in:   "/v1/pseudo-users/",
			want: "/v1/pseudo-users/",
		},
		{
			in:   "/v1/pseudo-users/TEST_kv45",
			want: "/v1/pseudo-users/T********",
		},
		{
			in:   "/v1/pseudo-users/TEST_kv45/grants",
			want: "/v1/pseudo-users/T********/grants",
		},
		{
			in:   "/v1/pseudo-users/TEST_kv45/password",
			want: "/v1/pseudo-users/T********/password",
		},
		{
			in:   "/v1/pseudo-users/TEST_kv45/",
			want: "/v1/pseudo-users/T********/",
		},
		{
			in:   "/v1/pseudo-users/TEST%5Fkv45/grants",
			want: "/v1/pseudo-users/T********/grants",
		},
		{
			in:   "/v1/pseudo-users/TEST_kv45/TEST_kv46",
			want: "/v1/pseudo-users/T********/…",
		},
		{
			in:   "/v1/pseudo-users/TEST_s10_9/grants",
			want: "/v1/pseudo-users/TEST_s10_9/grants",
		},
		{
			in:   "/v1/pseudo-users/TEST%zz/password",
			want: "/v1/pseudo-users/T******/password",
		},
	}
	for _, c := range cases {
		if got := LogPath(c.in, isTest, mask); got != c.want {
			t.Errorf("LogPath(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
