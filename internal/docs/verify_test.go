package docs

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// Все ФИО и адреса в тестах выдуманы.

func passport(last, first, middle string) []PassportResult {
	return []PassportResult{{Person: Person{last, first, middle}, DocType: "INTPASSPORT_2011"}}
}

func TestCheckPassIPEYE(t *testing.T) {
	r := Check(CheckInput{
		Passports:    passport("Пробная", "Анна", "Сергеевна"),
		EGRN:         ParseEGRN(egrnModern),
		ContactName:  "Анна",
		CheckContact: true,
	}, DefaultCheckConfig())
	if r.Verdict != VerdictPass {
		t.Fatalf("ожидался PASS, причины: %q", r.Reasons)
	}
	if r.OwnerMatch != NameFull || r.ContactMatch != NamePartial {
		t.Fatalf("сверка: %+v", r)
	}
}

func TestCheckPassWithAddress(t *testing.T) {
	r := Check(CheckInput{
		Passports:    passport("ПРОБНЫЙ", "ОЛЕГ", "ПЕТРОВИЧ"),
		EGRN:         ParseEGRN(egrnModern),
		ContactName:  "Пробный Олег Петрович",
		CheckContact: true,
		DealAddress:  AddressFromParts("Тестоград", "Вымышленная", "12к1", "45"),
	}, DefaultCheckConfig())
	if r.Verdict != VerdictPass || !r.AddressChecked || !r.Address.Matched() {
		t.Fatalf("ожидался PASS со сверкой адреса: %q %+v", r.Reasons, r.Address)
	}
}

func TestCheckReviewReasons(t *testing.T) {
	cfg := DefaultCheckConfig()
	cases := []struct {
		name string
		in   CheckInput
		want string
	}{
		{"чужой паспорт, подтверждён контактом", CheckInput{Passports: passport("Посторонний", "Иван", "Иванович"), EGRN: ParseEGRN(egrnModern),
			CheckContact: true, ContactName: "Посторонний Иван Иванович"}, ReasonOwnerMismatch},
		{"чужой паспорт без подтверждения", CheckInput{Passports: passport("Посторонний", "Иван", "Иванович"), EGRN: ParseEGRN(egrnModern)}, ReasonOwnerUncertain},
		{"паспорт не распознан", CheckInput{Passports: []PassportResult{{DocType: "NONE"}}, EGRN: ParseEGRN(egrnModern)}, ReasonPassportNotFound},
		{"паспорт неподдерживаемый", CheckInput{PassportProblem: ReasonPassportUnsupported, EGRN: ParseEGRN(egrnModern)}, ReasonPassportUnsupported},
		{"ФИО скрыто", CheckInput{Passports: passport("Пробная", "Анна", "Сергеевна"), EGRN: ParseEGRN(egrnHidden)}, ReasonOwnersHidden},
		{"не выписка", CheckInput{Passports: passport("Пробная", "Анна", "Сергеевна"), EGRN: ParseEGRN("Справка о составе семьи")}, ReasonEGRNNotRecognized},
		{"контакт другой", CheckInput{Passports: passport("Пробная", "Анна", "Сергеевна"), EGRN: ParseEGRN(egrnModern), CheckContact: true, ContactName: "Петров Пётр"}, ReasonContactMismatch},
		{"адрес другой", CheckInput{Passports: passport("Пробная", "Анна", "Сергеевна"), EGRN: ParseEGRN(egrnModern),
			DealAddress: AddressFromParts("Тестоград", "Вымышленная", "12к1", "46")}, ReasonAddressMismatch},
		{"адрес без квартиры в заявке", CheckInput{Passports: passport("Пробная", "Анна", "Сергеевна"), EGRN: ParseEGRN(egrnModern),
			DealAddress: AddressFromParts("Тестоград", "Вымышленная", "12к1", "")}, ReasonAddressIncomplete},
		{"инициалы", CheckInput{Passports: passport("Пробная", "Анна", "Сергеевна"),
			EGRN: ParseEGRN("Выписка из ЕГРН. Местоположение: г. Тестоград, ул. Вымышленная, д. 1, кв. 2. Площадь 40. Правообладатель (правообладатели): 1.1. Пробная А. С. Вид, номер")}, ReasonOwnerInitials},
	}
	for _, c := range cases {
		r := Check(c.in, cfg)
		if r.Verdict != VerdictReview || !slices.Contains(r.Reasons, c.want) {
			t.Errorf("%s: вердикт %s, причины %q, ожидалась причина %q", c.name, r.Verdict, r.Reasons, c.want)
		}
	}
}

func TestCheckUsesMRZSpelling(t *testing.T) {
	// Напечатанное ФИО прочиталось с грубой ошибкой, MRZ — верно.
	docs := []PassportResult{{
		Person:  Person{"Прбнн", "Анна", "Сергеевна"},
		MRZ:     Person{"ПРОБНАЯ", "АННА", "СЕРГЕЕВНА"},
		DocType: "INTPASSPORT_2011",
	}}
	r := Check(CheckInput{Passports: docs, EGRN: ParseEGRN(egrnModern)}, DefaultCheckConfig())
	if r.OwnerMatch != NameFull || r.MRZConfirms {
		t.Fatalf("ожидалось совпадение через MRZ без подтверждения напечатанного: %+v", r)
	}
}

// fakeEngines — тестовые реализации интерфейсов распознавания.
type fakeEngines struct {
	pdfPages []string
	ocrPages []string
	ocrCalls int
}

func (f *fakeEngines) RecognizePassport(context.Context, []byte) ([]PassportResult, error) {
	return passport("Пробная", "Анна", "Сергеевна"), nil
}
func (f *fakeEngines) ExtractPDFText(context.Context, []byte) ([]string, error) {
	return f.pdfPages, nil
}
func (f *fakeEngines) RecognizeText(context.Context, []byte) ([]string, error) {
	f.ocrCalls++
	return f.ocrPages, nil
}
func (f *fakeEngines) Name() string { return "fake" }

func TestProcessorPrefersPDFTextLayer(t *testing.T) {
	f := &fakeEngines{pdfPages: []string{egrnModern}, ocrPages: []string{"ocr"}}
	p := &Processor{Passport: f, PDF: f, OCR: f}
	r, err := p.ExtractEGRNText(context.Background(), []byte("%PDF-1.7 ......."))
	if err != nil || r.Source != SourcePDFText || f.ocrCalls != 0 {
		t.Fatalf("PDF с текстом должен читаться без OCR: %v %s ocr=%d", err, r.Source, f.ocrCalls)
	}
	// Пустой текстовый слой (скан) — OCR.
	f.pdfPages = []string{"  \n "}
	r, err = p.ExtractEGRNText(context.Background(), []byte("%PDF-1.7 ......."))
	if err != nil || r.Source != SourcePDFScan || f.ocrCalls != 1 {
		t.Fatalf("скан PDF должен уйти в OCR: %v %s ocr=%d", err, r.Source, f.ocrCalls)
	}
	// Фото.
	r, err = p.ExtractEGRNText(context.Background(), []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0, 0, 0, 0, 0, 0, 0})
	if err != nil || r.Source != SourcePhoto {
		t.Fatalf("фото: %v %s", err, r.Source)
	}
	// DOCX — не поддерживается.
	_, err = p.ExtractEGRNText(context.Background(), []byte("PK\x03\x04\x14\x00\x06\x00\x08\x00\x00\x00"))
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("DOCX: %v", err)
	}
}

func TestOCRServiceOnlyLocalhost(t *testing.T) {
	if _, err := NewOCRService("http://ocr.example.com:8010", "tesseract", 0); err == nil {
		t.Fatal("внешний адрес сервиса распознавания должен отклоняться")
	}
	if _, err := NewOCRService("http://127.0.0.1:8010", "tesseract", 0); err != nil {
		t.Fatal(err)
	}
}
