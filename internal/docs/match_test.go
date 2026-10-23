package docs

import (
	"strings"
	"testing"
)

// Все ФИО и адреса в тестах выдуманы.

func TestLevenshtein(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"", "", 0}, {"абв", "", 3}, {"иванов", "иванов", 0}, {"иванов", "иваное", 1},
		{"петров", "петрова", 1}, {"сергеевна", "сергевна", 1}, {"kitten", "sitting", 3},
	}
	for _, c := range cases {
		if got := Levenshtein(c.a, c.b); got != c.want {
			t.Errorf("Levenshtein(%q, %q) = %d, ожидалось %d", c.a, c.b, got, c.want)
		}
	}
}

func TestNormalizeWord(t *testing.T) {
	// ё→е, й→и, латинские двойники → кириллица, регистр, пунктуация.
	if got := NormalizeWord("СЕМЁНОВ"); got != "семенов" {
		t.Errorf("ё: %q", got)
	}
	if got := NormalizeWord("Андрeй"); got != "андреи" { // латинская e
		t.Errorf("латиница/й: %q", got)
	}
	if got := NormalizeWord("«Мария»,"); got != "мария" {
		t.Errorf("пунктуация: %q", got)
	}
}

func TestMatchPerson(t *testing.T) {
	ref := Person{Last: "Пробнёва", First: "Ксения", Middle: "Алексеевна"}
	cases := []struct {
		other string
		want  NameMatch
	}{
		{"Пробнева Ксения Алексеевна", NameFull},
		{"ПРОБНЕВА КСЕНИЯ АЛЕКСЕЕВНА", NameFull},
		{"Ксения Алексеевна Пробнева", NameFull},   // другой порядок
		{"Пробнева Ксения Алексевна", NameFull},    // ошибка OCR: пропущена буква
		{"Пробнвеа Ксения Алексеевна", NameFull},   // 2 правки в длинном слове
		{"Пробнева Ксения", NamePartial},           // нет отчества
		{"Ксения", NamePartial},                    // контакт с одним именем
		{"Пробнева К. А.", NameInitials},           // инициалы
		{"Пробнева Ксения Игоревна", NameMismatch}, // другое отчество
		{"Пробнев Олег Петрович", NameMismatch},    // другой человек
		{"", NameMismatch},
		{"Пробнева Ксения Алексеевна Лишняя", NameMismatch},
	}
	for _, c := range cases {
		if got := MatchPerson(ref, c.other, 2); got != c.want {
			t.Errorf("MatchPerson(%q) = %v, ожидалось %v", c.other, got, c.want)
		}
	}
}

func TestMatchPersonShortNamesAreStrict(t *testing.T) {
	// Для коротких имён допуск — не больше четверти длины: «Яна» ≠ «Ява».
	ref := Person{Last: "Ким", First: "Яна", Middle: ""}
	if got := MatchPerson(ref, "Ким Ява", 2); got != NameMismatch {
		t.Fatalf("короткие имена должны совпадать точно: %v", got)
	}
	if got := MatchPerson(ref, "Ким Яна", 2); got != NameFull {
		t.Fatalf("без отчества у обоих — полное совпадение: %v", got)
	}
}

func TestMatchPersonZeroDistance(t *testing.T) {
	ref := Person{Last: "Пробнев", First: "Олег", Middle: "Петрович"}
	if got := MatchPerson(ref, "Пробнев Олег Петровч", 0); got != NameMismatch {
		t.Fatalf("при допуске 0 опечатка — несовпадение: %v", got)
	}
}

func TestPersonFromMRZ(t *testing.T) {
	// Кодирование внутреннего паспорта: Ч→3, Я→8, Ё→2, Й→Q.
	p, ok := PersonFromMRZ("PNRUSPROBNEVA<<KSENI8<ALEKSEEVNA<<<<<<<<<<<<<<<<\n0000000000RUS0000000F0000000<0000000000000<00")
	if !ok || p.Last != "ПРОБНЕВА" || p.First != "КСЕНИЯ" || p.Middle != "АЛЕКСЕЕВНА" {
		t.Fatalf("MRZ: %+v ok=%v", p, ok)
	}
	p, ok = PersonFromMRZ("PNRUSSEM2NOV<<ANDREQ<PETROVI3<<<<<<<<<<<<<<<<<<")
	if !ok || p.Last != "СЕМЁНОВ" || p.First != "АНДРЕЙ" || p.Middle != "ПЕТРОВИЧ" {
		t.Fatalf("MRZ с цифрами: %+v", p)
	}
	if _, ok := PersonFromMRZ("P<RUSIVANOV<<IVAN"); ok {
		t.Fatal("загранпаспорт (P<) не должен разбираться как внутренний")
	}
}

func TestParseAddressVariants(t *testing.T) {
	cases := []struct {
		in                        string
		city, street, house, flat string
	}{
		{"Тестовая обл., г. Тестоград, ул. Вымышленная, д. 12, кв. 45", "тестоград", "вымышленная", "12", "45"},
		{"620000, Тестовая область, город Тестоград, улица Вымышленная, дом 12 корпус 2, квартира 7", "тестоград", "вымышленная", "12к2", "7"},
		{"г Тестоград, Вымышленная ул, д.5/1, кв.9", "тестоград", "вымышленная", "5/1", "9"},
		{"г. Тестоград ул. Вымышленная д. 3 кв. 10", "тестоград", "вымышленная", "3", "10"}, // без запятых (OCR)
		{"Тестовая обл, пгт Пробный, мкр. Учебный, д. 1А, кв. 2", "пробный", "учебный", "1а", "2"},
		{"г.Тестоград, пр.Учебный, д.8-а, кв.11", "тестоград", "учебный", "8-а", "11"},
		{"Российская Федерация, Тестовая область, городской округ Тестоград, г. Тестоград, ул. Вымышленная, зд. 4, пом. 12", "тестоград", "вымышленная", "4", "12"},
	}
	for _, c := range cases {
		a := ParseAddress(c.in)
		if a.City != c.city || a.Street != c.street || a.House != c.house || a.Flat != c.flat {
			t.Errorf("ParseAddress(%q) = {%q %q %q %q}, ожидалось {%q %q %q %q}",
				c.in, a.City, a.Street, a.House, a.Flat, c.city, c.street, c.house, c.flat)
		}
	}
}

func TestAddressFromParts(t *testing.T) {
	a := AddressFromParts("г. Тестоград", "ул. Вымышленная", "12 корп. 1", "кв. 45")
	if a.City != "тестоград" || a.Street != "вымышленная" || a.House != "12к1" || a.Flat != "45" {
		t.Fatalf("%+v", a)
	}
	if !AddressFromParts("", "", "", "").IsZero() {
		t.Fatal("пустой адрес должен быть нулевым")
	}
}

func TestCompareAddress(t *testing.T) {
	doc := ParseAddress("Тестовая обл., г. Тестоград, ул. Вымышленная, д. 12, корп. 1, кв. 45")

	ok := CompareAddress(doc, AddressFromParts("Тестоград", "Вымышленная", "12/1", "45"), 2)
	if !ok.Matched() || len(ok.Problems()) > 0 {
		t.Fatalf("адрес должен совпасть: %+v", ok)
	}
	// Ошибка OCR в названии улицы допустима.
	typo := CompareAddress(ParseAddress("г. Тестоград, ул. Вымышлнная, д. 12к1, кв. 45"), AddressFromParts("Тестоград", "Вымышленная", "12к1", "45"), 2)
	if !typo.Matched() {
		t.Fatalf("опечатка OCR в улице: %+v", typo)
	}
	// Другая квартира — несовпадение; номера сравниваются точно.
	flat := CompareAddress(doc, AddressFromParts("Тестоград", "Вымышленная", "12к1", "46"), 2)
	if flat.Matched() || flat.Flat != CompMismatch {
		t.Fatalf("другая квартира: %+v", flat)
	}
	// Другой дом.
	house := CompareAddress(doc, AddressFromParts("Тестоград", "Вымышленная", "12", "45"), 2)
	if house.House != CompMismatch {
		t.Fatalf("12 и 12к1 — разные дома: %+v", house)
	}
	// В документе нет квартиры.
	noFlat := CompareAddress(ParseAddress("г. Тестоград, ул. Вымышленная, д. 12к1"), AddressFromParts("Тестоград", "Вымышленная", "12к1", "45"), 2)
	if noFlat.Flat != CompMissing || noFlat.Matched() {
		t.Fatalf("нет квартиры в документе: %+v", noFlat)
	}
	// В заявке нет квартиры — не полностью сверено.
	partial := CompareAddress(doc, AddressFromParts("Тестоград", "Вымышленная", "12к1", ""), 2)
	if partial.Matched() || len(partial.Problems()) > 0 {
		t.Fatalf("неполная заявка: %+v", partial)
	}
	// Порядок слов в названии улицы не важен.
	order := CompareAddress(ParseAddress("г. Тестоград, ул. Карла Пробного, д. 1, кв. 1"), AddressFromParts("Тестоград", "Пробного Карла", "1", "1"), 2)
	if !order.Matched() {
		t.Fatalf("порядок слов: %+v", order)
	}
}

func TestMaskName(t *testing.T) {
	if got := MaskName("Пробнева Ксения Алексеевна"); got != "П*** К. А." {
		t.Fatalf("%q", got)
	}
	if got := MaskName(""); got != "—" {
		t.Fatalf("%q", got)
	}
}

func TestMaskAddress(t *testing.T) {
	got := MaskAddress(ParseAddress("г. Тестоград, ул. Вымышленная, д. 12, кв. 45"))
	if got != "г. Т***, ул. В***, д. ##, кв. ##" {
		t.Fatalf("%q", got)
	}
}

func TestMaskTextHidesPersonalData(t *testing.T) {
	masked := MaskText(egrnModern)
	for _, secret := range []string{"Пробная", "Анна", "Сергеевна", "Тестоград", "Вымышленная", "1234", "45", "Олег"} {
		if strings.Contains(masked, secret) {
			t.Errorf("в маскированном тексте осталось %q", secret)
		}
	}
	for _, keep := range []string{"Правообладатель", "Местоположение", "Кадастровый", "ул.", "кв.", "Сведения", "зарегистрированных правах"} {
		if !strings.Contains(masked, keep) {
			t.Errorf("в маскированном тексте пропало ключевое слово %q", keep)
		}
	}
	// Инициалы маскируются, даже если совпадают с сокращением («П.» = «п.»).
	if got := MaskText("Пробнев О. П."); got != "******* *. *." {
		t.Errorf("инициалы: %q", got)
	}
}

func TestDetectFormat(t *testing.T) {
	cases := map[Format][]byte{
		FormatJPEG:    {0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10, 'J', 'F', 'I', 'F', 0, 1},
		FormatPNG:     []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0d"),
		FormatPDF:     []byte("%PDF-1.7\n%\xe2\xe3\xcf\xd3"),
		FormatHEIC:    []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00"),
		FormatZIP:     []byte("PK\x03\x04\x14\x00\x06\x00\x08\x00\x00\x00"),
		FormatUnknown: []byte("hello world, not a file"),
	}
	for want, data := range cases {
		if got := DetectFormat(data); got != want {
			t.Errorf("DetectFormat(%s) = %s", want, got)
		}
	}
	if FormatHEIC.Supported() != true || FormatZIP.Supported() {
		t.Error("Supported: HEIC — да (через pillow-heif), ZIP/DOCX — нет")
	}
}

func TestParseAddressSkipsSettlementLevel(t *testing.T) {
	a := ParseAddress("Российская Федерация, Тестовая область, Пробный м.р-н, г.п. Учебное, пгт Учебный, ул Вымышленная, д 3, кв 7")
	if a.City != "учебныи" && a.City != "учебный" {
		t.Fatalf("город — пгт, а не городское поселение: %+v", a)
	}
	if a.Street != "вымышленная" || a.House != "3" || a.Flat != "7" {
		t.Fatalf("%+v", a)
	}
}

func TestCityNameTails(t *testing.T) {
	cases := map[string]string{
		"Пробный автономный округ - Тестра, город Учебный г.о., г. Учебный, ул. Вымышленная, д. 1, кв. 2":                             "учебный",
		"Тестовая область, Пробный район, Учебное городское поселение, поселок городского типа Учебный, ул. Вымышленная, д. 1, кв. 2": "учебный",
	}
	for in, want := range cases {
		if a := ParseAddress(in); a.City != want || a.House != "1" || a.Flat != "2" {
			t.Errorf("ParseAddress(%q) = %+v, город ожидался %q", in, a, want)
		}
	}
	if got := AddressFromParts("пгт Учебный", "", "1", "2").City; got != "учебный" {
		t.Errorf("город заявки: %q", got)
	}
	// Обрывок без номера дома не считается адресом объекта.
	if e := ParseEGRN("Выписка из ЕГРН. Адрес (местоположение объекта недвижимости) данные отсутствуют. Площадь 10"); e.AddressFound {
		t.Errorf("обрывок принят за адрес: %+v", e.Address)
	}
}
