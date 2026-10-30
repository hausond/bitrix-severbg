package docs

import "testing"

func TestFormAddress(t *testing.T) {
	districtCities := []string{"г. Тестоград"}
	cases := []struct {
		name string
		p    FormParts
		want string // HouseKey
	}{
		{"улица", FormParts{City: "пгт Учебный", Streets: []string{"", "Вымышленная"}, House: "10"}, "учебныи|вымышленна|10"},
		{"микрорайон без улицы", FormParts{City: "г. Пробный", Districts: []string{"17"}, House: "1/2"}, "пробныи|17|1к2"},
		{"второй список микрорайонов", FormParts{City: "г. Пробный", Districts: []string{"", "11B"}, House: "5"}, "пробныи|11в|5"},
		{"заглушки списков", FormParts{City: "г. Пробный", Streets: []string{"новая"}, Districts: []string{"17"}, House: "1/1"}, "пробныи|17|1к1"},
		{"город микрорайонов: улица выбрана случайно", FormParts{City: "г. Тестоград", Streets: []string{"Вымышленная"}, Districts: []string{"17"}, House: "1/1"}, "тестоград|17|1к1"},
		{"другой город: микрорайон выбран случайно", FormParts{City: "пгт Учебный", Streets: []string{"Вымышленная"}, Districts: []string{"7"}, House: "10"}, "учебныи|вымышленна|10"},
		{"заглушка микрорайона", FormParts{City: "пгт Учебный", Streets: []string{"Вымышленная"}, Districts: []string{"новый"}, House: "2"}, "учебныи|вымышленна|2"},
		{"заглушка города", FormParts{City: "новый", Streets: []string{"Вымышленная"}, House: "4"}, "|вымышленна|4"},
	}
	for _, c := range cases {
		if got := HouseKey(FormAddress(c.p, districtCities, 2)); got != c.want {
			t.Errorf("%s: HouseKey = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestHouseKeyVariants(t *testing.T) {
	ref := HouseKey(AddressFromParts("г. Пробный", "мкр 17", "1/2", ""))
	for _, s := range []string{
		"г. Пробный, мкр. 17-й, д. 1к2",
		"г. Пробный, микрорайон 17-ый, дом 1, корпус 2",
		"г. Пробный, мкр. 17, д. 1/2",
	} {
		if got := HouseKey(ParseAddress(s)); got != ref {
			t.Errorf("%q: HouseKey = %q, want %q", s, got, ref)
		}
	}
	for _, h := range []string{`1\2`, "1-2", "1 корпус 2", "1, корп 2"} {
		if got := HouseKey(AddressFromParts("г. Пробный", "мкр 17", h, "")); got != ref {
			t.Errorf("дом %q: HouseKey = %q, want %q", h, got, ref)
		}
	}
	// Буква в номере микрорайона — часть названия.
	if a, b := HouseKey(ParseAddress("г. Пробный, мкр. 11Б, д. 5")), HouseKey(ParseAddress("г. Пробный, мкр. 11, д. 5")); a == b {
		t.Errorf("мкр 11Б и мкр 11 не должны совпадать: %q", a)
	}
}

func TestCyrillicNumber(t *testing.T) {
	for in, want := range map[string]string{
		"мкр 11B": "мкр 11В", "1A": "1А", "14/2": "14/2", "12 корп. 1a": "12 корп. 1а", "Box 5": "Box 5",
	} {
		if got := CyrillicNumber(in); got != want {
			t.Errorf("CyrillicNumber(%q) = %q, want %q", in, got, want)
		}
	}
}
