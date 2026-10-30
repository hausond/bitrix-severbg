package docs

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Все ФИО, адреса и номера в тестах выдуманы.

const contractRent = `ДОГОВОР
социального найма жилого помещения № 123
г. Тестоград                                              01 марта 2015 г.
Администрация Тестограда, именуемая в дальнейшем «Наймодатель», с одной стороны,
и гражданин Пробный Олег Петрович, именуемый в дальнейшем «Наниматель», с другой стороны,
заключили настоящий договор о нижеследующем:
1. Предмет договора
1.1. Наймодатель передает Нанимателю в бессрочное владение и пользование жилое помещение,
расположенное по адресу: г. Тестоград, ул. Вымышленная, д. 3, кв. 7.`

const contractSale = `ДОГОВОР КУПЛИ - ПРОДАЖИ КВАРТИРЫ
г. Тестоград, первое апреля две тысячи двадцатого года
Мы, Пробная Анна Сергеевна, именуемая в дальнейшем «Продавец», и Тестов Иван Иванович,
именуемый в дальнейшем «Покупатель», заключили настоящий договор:
1. Продавец продал, а Покупатель купил квартиру с кадастровым номером 99:01:0000000:1,
право собственности на которую подтверждается выпиской из Единого государственного реестра недвижимости.`

const egrnPersonRights = `Выписка из Единого государственного реестра недвижимости
о правах отдельного лица на имевшиеся (имеющиеся) у него объекты недвижимости
На основании запроса от 01.02.2024 г. сообщаем, что
Правообладатель: Пробная Анна Сергеевна, 01.01.1980
1. Вид объекта недвижимости: Помещение
Кадастровый номер: 99:01:0000000:1234
Местоположение: Тестовая обл., г. Тестоград, ул. Вымышленная, д. 12, кв. 45`

const egrnTransfer = `ВЫПИСКА ИЗ ЕДИНОГО ГОСУДАРСТВЕННОГО РЕЕСТРА НЕДВИЖИМОСТИ
О ПЕРЕХОДЕ ПРАВ НА ОБЪЕКТ НЕДВИЖИМОСТИ
Кадастровый номер: 99:01:0000000:1234
1. Правообладатель: Пробный Олег Петрович`

const egrnNoHeaderPage2 = `Лист 2
Раздел 2
Сведения о зарегистрированных правах
1. Правообладатель (правообладатели): 1.1. Пробная Анна Сергеевна
2. Вид, номер, дата и время государственной регистрации права: 2.1. Собственность
3. Документы-основания: 3.1. Договор купли-продажи квартиры от 01.04.2020`

const passportText = `РОССИЙСКАЯ ФЕДЕРАЦИЯ
Паспорт выдан ГУ МВД России по Тестовой области
Дата выдачи 01.01.2020 Код подразделения 000-000
Фамилия Пробная Имя Анна Отчество Сергеевна
Место рождения гор. Тестоград
PNRUSPROBNAIA<<ANNA<SERGEEVNA<<<<<<<<<<<<<<<<<<<<<`

func TestClassifyDocument(t *testing.T) {
	cases := []struct {
		name string
		text string
		want DocKind
	}{
		{"основные характеристики", egrnModern, KindEGRNMain},
		{"об объекте", egrnHidden, KindEGRNObject},
		{"ЕГРП", egrnOld, KindEGRP},
		{"свидетельство", egrnCertificate, KindCertificate},
		{"о правах отдельного лица", egrnPersonRights, KindEGRNPersonRights},
		{"о переходе прав", egrnTransfer, KindEGRNTransfer},
		{"страница 2 без шапки, основание — договор", egrnNoHeaderPage2, KindEGRN},
		{"договор социального найма", contractRent, KindContractRent},
		{"договор купли-продажи со ссылкой на выписку", contractSale, KindContractSale},
		{"паспорт", passportText, KindPassport},
		{"сведения из ЕГРН (новая форма)", egrnSvedenia, KindEGRNSvedenia},
		{"мусор OCR", "|| — ., ~~ ## ..\n ;; ии оо", KindUnknown},
		{"шапка разорвана OCR", "ВЫПИС-\nКА ИЗ ЕДИНО ГО ГОСУДАРСТВЕННОГО\nРЕЕСТРА НЕДВИЖИМОСТИ об объ екте недвижимости\n" + egrnHidden[100:], KindEGRNObject},
	}
	for _, c := range cases {
		if got := ClassifyDocument(c.text); got != c.want {
			t.Errorf("%s: %s, ожидался %s", c.name, got, c.want)
		}
	}
}

func TestParseEGRNFilesWrongDocument(t *testing.T) {
	e := ParseEGRNFiles([]string{contractRent})
	if !e.WrongDocument || e.IsEGRN || e.Kind != KindContractRent {
		t.Fatalf("договор найма: wrong=%v egrn=%v kind=%s", e.WrongDocument, e.IsEGRN, e.Kind)
	}
	r := Check(CheckInput{EGRN: e}, DefaultCheckConfig())
	for _, reason := range r.Reasons {
		if reason == ReasonAddressNotFound || reason == ReasonOwnersNotFound {
			t.Fatalf("для не той бумаги не нужны причины разбора: %q", r.Reasons)
		}
	}
	if !contains(r.Reasons, ReasonEGRNWrongDocument) {
		t.Fatalf("нет причины «не тот документ»: %q", r.Reasons)
	}
}

func TestParseEGRNFilesIgnoresContractNextToEGRN(t *testing.T) {
	// Договор рядом с выпиской: его ФИО и адрес не должны попасть в разбор.
	e := ParseEGRNFiles([]string{contractRent, egrnModern})
	if e.WrongDocument || !e.IsEGRN || e.Kind != KindEGRNMain {
		t.Fatalf("wrong=%v egrn=%v kind=%s", e.WrongDocument, e.IsEGRN, e.Kind)
	}
	if len(e.Kinds) != 2 || e.Address.House != "12к1" || len(e.Owners) != 2 {
		t.Fatalf("kinds=%v адрес=%+v правообладатели=%d", e.Kinds, e.Address, len(e.Owners))
	}
}

func TestParseEGRNFilesSplitPages(t *testing.T) {
	// Выписка на двух фото: на первом адрес, на втором правообладатели.
	page1 := egrnModern[:strings.Index(egrnModern, "Раздел 2")]
	e := ParseEGRNFiles([]string{page1, egrnNoHeaderPage2})
	if !e.AddressFound || e.Address.Flat != "45" || len(e.Owners) != 1 {
		t.Fatalf("адрес=%+v правообладатели=%d", e.Address, len(e.Owners))
	}
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func TestClassifyContractMentionDeepInText(t *testing.T) {
	// Испорченный текстовый слой PDF (мусор) + ссылка на договор в глубине —
	// это не договор; заголовок выписки нашёлся дальше (текст OCR).
	garbage := strings.Repeat("ѓЃ‚ќ ўЎ ЉЊ ЋЏ ђѓ ", 60)
	text := garbage + "\nДокументы-основания: договор купли-продажи\n" + egrnModern
	if got := ClassifyDocument(text); !got.IsEGRN() {
		t.Fatalf("вид %s, ожидалась выписка", got)
	}
	other := "Выписка из Единого государственного реестра налогоплательщиков в отношении физического лица\n" +
		"Фамилия, имя, отчество: Пробная Анна Сергеевна\nИНН 000000000000\nДата постановки на учёт 01.01.2000"
	if got := ClassifyDocument(other); got != KindOther {
		t.Fatalf("выписка из ЕГРН налогоплательщиков: %s", got)
	}
}

type fakePDF struct{ pages []string }

func (f fakePDF) ExtractPDFText(context.Context, []byte) ([]string, error) { return f.pages, nil }

type fakeOCR struct {
	name  string
	text  string
	calls int
}

func (f *fakeOCR) Name() string { return f.name }
func (f *fakeOCR) RecognizeText(context.Context, []byte) ([]string, error) {
	f.calls++
	return []string{f.text}, nil
}

func TestExtractEGRNTextOCRForBrokenPDFLayer(t *testing.T) {
	pdf := []byte("%PDF-1.7 fake body")
	ocr := &fakeOCR{name: "tesseract", text: egrnModern}
	// Текстовый слой — мусор из кириллицы: разбор не находит ничего, нужен OCR.
	p := &Processor{PDF: fakePDF{[]string{strings.Repeat("ѓЃ‚ќ ўЎ ЉЊ ЋЏ ђѓ ", 20)}}, OCR: ocr}
	r, err := p.ExtractEGRNText(context.Background(), pdf)
	if err != nil || r.Source != SourcePDFText || ocr.calls != 1 {
		t.Fatalf("err=%v source=%s ocr=%d", err, r.Source, ocr.calls)
	}
	if e := ParseEGRN(r.Text); !e.AddressFound || len(e.Owners) != 2 {
		t.Fatalf("после OCR: адрес %v, правообладателей %d", e.AddressFound, len(e.Owners))
	}
	// Хороший текстовый слой — OCR не нужен.
	ocr.calls = 0
	p.PDF = fakePDF{[]string{egrnModern}}
	if _, err := p.ExtractEGRNText(context.Background(), pdf); err != nil || ocr.calls != 0 {
		t.Fatalf("err=%v ocr=%d", err, ocr.calls)
	}
}

func TestFallbackDecidedOnMergedFiles(t *testing.T) {
	jpeg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10, 'J', 'F', 'I', 'F', 0, 1, 2, 3}
	page1 := egrnModern[:strings.Index(egrnModern, "Раздел 2")]
	// Два фото: на первом адрес, на втором правообладатели — по отдельности
	// каждому чего-то не хватает, вместе — всё есть: запасной OCR не нужен.
	if NeedsFallback(ParseEGRN(page1)) == false || NeedsFallback(ParseEGRNFiles([]string{page1, egrnNoHeaderPage2})) {
		t.Fatal("решение о запасном OCR — по объединённому разбору")
	}
	// Основной OCR не прочитал правообладателей — запасной добавляет текст.
	fb := &fakeOCR{name: "paddle", text: egrnNoHeaderPage2}
	p := &Processor{OCR: &fakeOCR{name: "tesseract", text: page1}, Fallback: fb}
	r, err := p.ExtractEGRNText(context.Background(), jpeg)
	if err != nil || !r.UsesOCR() {
		t.Fatalf("err=%v source=%s", err, r.Source)
	}
	e := ParseEGRNFiles([]string{r.Text})
	if !NeedsFallback(e) {
		t.Fatal("без правообладателей нужен запасной OCR")
	}
	text, err := p.FallbackText(context.Background(), jpeg)
	if err != nil || fb.calls != 1 {
		t.Fatalf("err=%v calls=%d", err, fb.calls)
	}
	if e = ParseEGRNFiles([]string{r.Text, text}); NeedsFallback(e) || len(e.Owners) != 1 {
		t.Fatalf("после запасного OCR: правообладателей %d", len(e.Owners))
	}
	// Договор запасным OCR не перечитывается.
	if NeedsFallback(ParseEGRNFiles([]string{contractRent})) {
		t.Fatal("договор не должен уходить в запасной OCR")
	}
	// Без настроенного запасного OCR — ошибка «недоступен».
	if _, err := (&Processor{}).FallbackText(context.Background(), jpeg); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("err=%v", err)
	}
}
