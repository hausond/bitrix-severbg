package requests

import "testing"

const ipeyeTitle = `Заполнение CRM-формы "Заявка на включение ежемесячной платы в ЕПД за постоянный доступ к архиву видеозаписей глубиной до 7-ми суток с камер, установленных на объектах, согласно перечню, через приложение IPEYE (видеопоток онлайн предоставляется бесплатно)"`

func TestTitleMatcher(t *testing.T) {
	cases := []struct {
		name   string
		needle []string
		title  string
		want   bool
	}{
		{"подстрока в другом регистре", []string{"ipeye"}, ipeyeTitle, true},
		{"кириллица без учёта регистра", []string{"ЗАЯВКА НА ВКЛЮЧЕНИЕ"}, ipeyeTitle, true},
		{"все подстроки есть", []string{"IPEYE", "архиву видеозаписей"}, ipeyeTitle, true},
		{"одной подстроки нет", []string{"IPEYE", "домофон"}, ipeyeTitle, false},
		{"ёлочки в фильтре, прямые в названии", []string{`Заполнение CRM-формы «Заявка на включение`}, ipeyeTitle, true},
		{"прямые в фильтре, ёлочки в названии", []string{`формы "Ключи"`}, `Заполнение CRM-формы «Ключи»`, true},
		{"лапки “” равны прямым", []string{`“Ключи”`}, `Заполнение CRM-формы "Ключи"`, true},
		{"неразрывный пробел и двойные пробелы", []string{"CRM-формы  «Ключи»"}, "Заполнение CRM-формы \"Ключи\"", true},
		{"другая форма", []string{"IPEYE"}, `Заполнение CRM-формы "Заявка на изготовление ключа"`, false},
		{"без подстрок — подходит всё", nil, "что угодно", true},
		{"пустые подстроки игнорируются", []string{"", "  "}, "что угодно", true},
		{"пустое название", []string{"IPEYE"}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NewTitleMatcher(tc.needle).Match(tc.title); got != tc.want {
				t.Fatalf("Match(%q) с %q = %v, ожидалось %v", tc.title, tc.needle, got, tc.want)
			}
		})
	}
}

func TestNormalizeTitle(t *testing.T) {
	got := NormalizeTitle("  Форма\t«ВИДЕО»\n IPEYE  ")
	want := `форма "видео" ipeye`
	if got != want {
		t.Fatalf("NormalizeTitle = %q, ожидалось %q", got, want)
	}
}

func TestTitleMatcher_TestTag(t *testing.T) {
	const frag = `Заполнение CRM-формы "Заявка на фрагмента видеозаписи" [ТЕСТ ipeye-access]`
	const epd = `Заполнение CRM-формы "Заявка ... через приложение IPEYE" [ТЕСТ ipeye-access]`
	ipeye := NewTitleMatcher([]string{"Заполнение CRM-формы", "IPEYE"})
	fragment := NewTitleMatcher([]string{"Заполнение CRM-формы", "фрагмента видеозаписи"})
	if ipeye.Match(frag) {
		t.Error("метка теста не должна превращать форму фрагмента в IPEYE-форму")
	}
	if !fragment.Match(frag) || !ipeye.Match(epd) {
		t.Error("формы с меткой теста должны распознаваться по названию формы")
	}
	if !HasTestTag(frag) || HasTestTag(`Заполнение CRM-формы "IPEYE"`) {
		t.Error("HasTestTag")
	}
}
