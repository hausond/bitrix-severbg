package docs

import "testing"

// Все ФИО в тесте выдуманы.

func TestCompareOwners(t *testing.T) {
	applicant := Person{"Пробная", "Анна", "Сергеевна"}
	cases := []struct {
		name      string
		owners    []string
		close     int
		different bool
		certain   bool
	}{
		{"другой человек", []string{"Посторонний Пётр Ильич"}, 0, true, true},
		{"муж: та же фамилия", []string{"Пробный Олег Петрович"}, 1, true, true},
		{"опечатка OCR в имени", []string{"Пробная Алла Сергеевна"}, 3, false, false},
		{"две буквы в фамилии, ё в отчестве", []string{"Прабнае Анна Сергеёвна"}, 3, false, false},
		{"имя и фамилия переставлены", []string{"Анна Пробная Сергеевна"}, 3, false, false},
		{"смена фамилии: имя и отчество те же", []string{"Девичья Анна Сергеевна"}, 2, false, false},
		{"родственник с тем же именем", []string{"Пробная Анна Олеговна"}, 2, false, false},
		{"совладельцы: достаточно похожести одного", []string{"Посторонний Пётр Ильич", "Пробная Ана Сергевна"}, 3, false, false},
		{"мусор OCR вместо ФИО", []string{"Кадастровый номер"}, 0, true, false},
		{"нет отчества у правообладателя", []string{"Посторонний Пётр"}, 0, true, false},
	}
	for _, c := range cases {
		s := CompareOwners([]Person{applicant}, c.owners, true)
		if s.CloseParts != c.close || s.ClearlyDifferent() != c.different || s.Certain() != c.certain {
			t.Errorf("%s: близких частей %d (ожидалось %d), явно разные %v, уверенно %v; %+v",
				c.name, s.CloseParts, c.close, s.ClearlyDifferent(), s.Certain(), s)
		}
	}
	if s := CompareOwners([]Person{applicant}, []string{"Посторонний Пётр Ильич"}, false); s.Certain() {
		t.Error("паспорт не подтверждён MRZ/контактом — несовпадение не должно считаться уверенным")
	}
	s := CompareOwners([]Person{applicant}, []string{"Посторонний Пётр Ильич"}, true)
	if s.PassportInitial != "П" || s.OwnerInitial != "П" || s.Score >= 0.5 || s.Dist[0] < 3 {
		t.Errorf("диагностика: %+v", s)
	}
}

func TestCheckOwnerMismatchNeedsConfidentPassport(t *testing.T) {
	cfg := DefaultCheckConfig()
	mrz := []PassportResult{{Person: Person{"Посторонний", "Иван", "Иванович"}, MRZ: Person{"ПОСТОРОННИЙ", "ИВАН", "ИВАНОВИЧ"}, DocType: "INTPASSPORT_2011"}}
	r := Check(CheckInput{Passports: mrz, EGRN: ParseEGRN(egrnModern)}, cfg)
	if !contains(r.Reasons, ReasonOwnerMismatch) || !r.OwnerSimilarity.Certain() {
		t.Fatalf("MRZ подтверждает паспорт — owner_mismatch: %q %+v", r.Reasons, r.OwnerSimilarity)
	}
	typo := []PassportResult{{Person: Person{"Пробная", "Алла", "Сергеевна"}, MRZ: Person{"ПРОБНАЯ", "АЛЛА", "СЕРГЕЕВНА"}, DocType: "INTPASSPORT_2011"}}
	r = Check(CheckInput{Passports: typo, EGRN: ParseEGRN(egrnModern)}, cfg)
	if !contains(r.Reasons, ReasonOwnerUncertain) || contains(r.Reasons, ReasonOwnerMismatch) {
		t.Fatalf("похожее ФИО — owner_uncertain: %q", r.Reasons)
	}
}
