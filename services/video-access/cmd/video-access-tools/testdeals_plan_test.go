package main

import (
	"strings"
	"testing"

	"bitrix-auto/services/video-access/internal/domain/requests"
)

func TestFormTitleBase(t *testing.T) {
	base, ok := formTitleBase(`Заполнение CRM-формы "Заявка на тест" возврат Иванов`)
	if !ok || base != `Заполнение CRM-формы "Заявка на тест"` {
		t.Errorf("base = %q, %v", base, ok)
	}
	if _, ok := formTitleBase("Другая сделка"); ok {
		t.Error("не форма — не должно разбираться")
	}
	if got := testDealTitle(base); !strings.HasSuffix(got, "[ТЕСТ ipeye-access]") || !strings.HasPrefix(got, base) {
		t.Errorf("title = %q", got)
	}
}

func TestTestDealTitles_AcceptedByFormMatchers(t *testing.T) {
	epd := requests.NewTitleMatcher([]string{"Заполнение CRM-формы", "IPEYE"})
	frag := requests.NewTitleMatcher([]string{"Заполнение CRM-формы", "фрагмента видеозаписи"})
	a := testDealTitle(`Заполнение CRM-формы "Заявка ... через приложение IPEYE"`)
	b := testDealTitle(`Заполнение CRM-формы "Заявка на подготовку фрагмента видеозаписи"`)
	if !epd.Match(a) || frag.Match(a) {
		t.Errorf("ЕПД-форма с меткой теста распознана неверно: %q", a)
	}
	if !frag.Match(b) || epd.Match(b) {
		t.Errorf("форма фрагмента с меткой теста распознана неверно: %q", b)
	}
}

func TestCheckTestLogins(t *testing.T) {
	plans := testDealPlans([3]string{"test_s8_1", "test_s8_2", "test_s8_3"})
	if err := checkTestLogins(plans, []string{"test_s8_1", "TEST_S8_2", "test_s8_3"}); err != nil {
		t.Errorf("ожидался успех: %v", err)
	}
	if err := checkTestLogins(plans, []string{"test_s8_1", "test_s8_2"}); err == nil {
		t.Error("логина нет в test_logins — ожидалась ошибка")
	}
	bad := testDealPlans([3]string{"a", "test_s8_2", "test_s8_3"})
	if err := checkTestLogins(bad, []string{"a", "test_s8_2", "test_s8_3"}); err == nil {
		t.Error("слишком короткий логин — ожидалась ошибка")
	}
}

func TestTestDealPlans_Composition(t *testing.T) {
	p := testDealPlans([3]string{"l1", "l2", "l3"})
	if len(p) != 4 || p[0].Login != p[1].Login || p[2].Login == p[0].Login || p[3].Login == p[2].Login {
		t.Fatalf("логины A–D: %+v", p)
	}
	if p[2].EGRN != "" || p[3].EGRN != "s2" || p[3].Address != "s2" || p[1].Form != "video_fragment" {
		t.Errorf("состав: %+v", p)
	}
}

func TestFileExt(t *testing.T) {
	cases := map[[2]string]string{
		{"Иванов.PDF", ""}: ".pdf", {"", "application/pdf"}: ".pdf", {"x", "image/png; q=1"}: ".png", {"", ""}: ".jpg",
	}
	for in, want := range cases {
		if got := fileExt(in[0], in[1]); got != want {
			t.Errorf("fileExt(%q,%q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}

func TestTestEmail(t *testing.T) {
	if got := testEmail("user@example.test", "A"); got != "user+s8a@example.test" {
		t.Errorf("got %q", got)
	}
	if got := testEmail("user+x@example.test", "D"); got != "user+s8d@example.test" {
		t.Errorf("got %q", got)
	}
}
