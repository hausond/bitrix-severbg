package docs

import "testing"

// Адреса выдуманы.

// Все записи корпуса приводятся к одному виду: ключ дома «1к1».
func TestHouseCorpusVariants(t *testing.T) {
	for _, s := range []string{
		"г. Тестоград, мкр 17, д. 1 корп. 1, кв. 5",
		"г. Тестоград, мкр 17, д. 1 к. 1, кв. 5",
		"г. Тестоград, мкр 17, д. 1к1, кв. 5",
		"г. Тестоград, мкр 17, д. 1, корпус 1, кв. 5",
		"г. Тестоград, мкр 17, д. 1/1, кв. 5",
		"г. Тестоград, мкр 17, д. 1, к. 1, кв. 5",
		"г. Тестоград, мкр 17, д.1к.1, кв. 5",
		"г. Тестоград, мкр 17, д. 1 К 1",
	} {
		a := ParseAddress(s)
		if got := houseKey(a.House); got != "1к1" {
			t.Errorf("%q: ключ дома %q (дом %q), ждали 1к1", s, got, a.House)
		}
		if HouseCorpusLost(a.House) {
			t.Errorf("%q: корпус не потерян, а помечен потерянным", s)
		}
	}
}

func TestHouseBuildingVariants(t *testing.T) {
	for _, s := range []string{"г. Тестоград, ул. Пробная, д. 4 стр. 2", "г. Тестоград, ул. Пробная, д. 4 строение 2", "г. Тестоград, ул. Пробная, д. 4с2"} {
		if got := houseKey(ParseAddress(s).House); got != "4с2" {
			t.Errorf("%q: ключ %q, ждали 4с2", s, got)
		}
	}
}

func TestHouseFormFieldVariants(t *testing.T) {
	for _, h := range []string{"1 корп. 1", "1к1", "1/1", `1\1`, "1-1", "д. 1 корпус 1"} {
		a := AddressFromParts("Тестоград", "мкр 17", h, "")
		if got := houseKey(a.House); got != "1к1" {
			t.Errorf("поле дома %q: ключ %q, ждали 1к1", h, got)
		}
	}
}

func TestHouseCorpusLost(t *testing.T) {
	for _, s := range []string{
		"г. Тестоград, мкр 17, д. 1к",
		"г. Тестоград, мкр 17, д. 1к, кв. 5",
		"г. Тестоград, мкр 17, д. 1 корп.",
		"г. Тестоград, мкр 17, д. 1, корп.",
		"г. Тестоград, мкр 17, д. 1 к",
		"г. Тестоград, мкр 17, д. 1/",
		"г. Тестоград, мкр 17, д. 1 стр.",
	} {
		a := ParseAddress(s)
		if !HouseCorpusLost(a.House) {
			t.Errorf("%q: корпус потерян, но не распознан (дом %q)", s, a.House)
		}
		if HouseBase(a.House) != "1" {
			t.Errorf("%q: основа номера %q, ждали 1", s, HouseBase(a.House))
		}
	}
	for _, s := range []string{"г. Тестоград, мкр 17, д. 1", "г. Тестоград, мкр 17, д. 12а, кв. 5", "г. Тестоград, мкр 17, д. 1/2"} {
		if a := ParseAddress(s); HouseCorpusLost(a.House) {
			t.Errorf("%q: корпус ошибочно помечен потерянным (дом %q)", s, a.House)
		}
	}
}

func TestHouseBase(t *testing.T) {
	for in, want := range map[string]string{"1к2": "1", "1/2": "1", "12а": "12а", "12ак3": "12а", "7": "7", "4с2": "4"} {
		if got := HouseBase(in); got != want {
			t.Errorf("HouseBase(%q) = %q, ждали %q", in, got, want)
		}
	}
}
