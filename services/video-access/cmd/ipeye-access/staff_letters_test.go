package main

import (
	"strings"
	"testing"
)

// Все ФИО, адреса, телефоны и email в тесте выдуманы.

func TestLetterAnonymizer(t *testing.T) {
	body := `<html><head><style>p{}</style></head><body><p>Здравствуйте, Анна Сергеевна!</p>
<p>По заявке № 1234 по адресу: г. Тестоград, ул. Вымышленная, д. 12, кв. 45 не хватает выписки.</p>
<p>Паспорт 1234 567890 получен. Звоните: +7 (900) 123-45-67, пишите anna@example.test</p>
<p>С уважением, Пробнова И.И., диспетчер</p><p>тел. 8 (3462) 00-11-22, uk@uk.test</p>
<p>Ссылка: https://disk.example.test/secret/abc?token=1</p>
<p>Логин: vym12_kv45</p><p>Пароль: Xy7kQp2</p><p>данные: Abc9Def и сайт uk86.test</p>
<p>Иван Петрович написал:</p><p>&gt; мой текст</p></body></html>`
	lines := letterLines(body, 3)
	col := &letterCollection{names: []string{"Анна", "Сергеевна", "Пробная", "Ирина", "Пробнова"},
		contact: map[string]bool{contactKey("anna@example.test"): true, contactKey("+7 900 123-45-67"): true}}
	// Контакты УК и частые слова встречаются в письмах пяти сделок, логин и
	// пароль — только в одной (как в жизни).
	col.letters = append(col.letters, letter{deal: 1, lines: lines})
	var common []string
	for _, l := range lines {
		if !strings.Contains(l, "Логин") && !strings.Contains(l, "Пароль") && !strings.Contains(l, "Abc9Def") {
			common = append(common, l)
		}
	}
	for deal := int64(2); deal <= 5; deal++ {
		col.letters = append(col.letters, letter{deal: deal, lines: common})
	}
	an := newLetterAnonymizer(col)
	var out []string
	for _, l := range lines {
		out = append(out, an.mask(l, true))
	}
	text := strings.Join(out, "\n")
	for _, leak := range []string{"Анна", "Сергеевна", "Вымышленная", "Тестоград", "1234", "567890", "123-45-67",
		"anna@", "Пробнова", "И.И.", "secret", "token", "мой текст", "Петрович", "vym12", "kv45", "Xy7kQp2", "Abc9Def"} {
		if strings.Contains(text, leak) {
			t.Errorf("в обезличенном тексте осталось %q:\n%s", leak, text)
		}
	}
	for _, keep := range []string{"Здравствуйте", "<ФИО>", "<адрес>", "<телефон>", "<email>", "8 (3462) 00-11-22",
		"uk@uk.test", "<ссылка disk.example.test>", "[цитата скрыта]", "№ ####"} {
		if !strings.Contains(text, keep) {
			t.Errorf("нет %q:\n%s", keep, text)
		}
	}
}
