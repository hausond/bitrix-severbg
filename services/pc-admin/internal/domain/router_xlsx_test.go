package domain

import (
	"archive/zip"
	"bytes"
	"strconv"
	"strings"
	"testing"
)

// buildXLSX собирает минимальную книгу Excel из частей {имя: содержимое}.
func buildXLSX(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range parts {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const xlsxMain = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"`

func sheetXML(rows string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><worksheet ` + xlsxMain + `><sheetData>` + rows + `</sheetData></worksheet>`
}

// Синтетическая книга: заголовок «Адрес», «ip», «Пароль» (колонка C), общие строки, число в пароле, ячейка с
// форматированным текстом, пустая строка 4 и колонка D с лишним значением.
func sampleXLSX(t *testing.T) []byte {
	shared := `<?xml version="1.0" encoding="UTF-8"?><sst ` + xlsxMain + `>` +
		`<si><t>Адрес</t></si>` + // 0
		`<si><t>ip</t></si>` + // 1
		`<si><t>Пароль</t></si>` + // 2
		`<si><t>Объект 1</t></si>` + // 3
		`<si><t>198.51.100.10:52122</t></si>` + // 4
		`<si><r><t>Объект </t></r><r><t>2</t></r><rPh sb="0" eb="1"><t>игнор</t></rPh></si>` + // 5
		`<si><t>198.51.100.11</t></si>` + // 6
		`<si><t>pass;word"example</t></si>` + // 7
		`</sst>`
	rows := `<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c><c r="C1" t="s"><v>2</v></c></row>` +
		`<row r="2"><c r="A2" t="s"><v>3</v></c><c r="B2" t="s"><v>4</v></c><c r="C2"><v>12345678</v></c></row>` +
		`<row r="3"><c r="A3" t="s"><v>5</v></c><c r="B3" t="s"><v>6</v></c><c r="C3" t="s"><v>7</v></c></row>` +
		`<row r="5"><c r="A5" t="inlineStr"><is><t>Объект 3</t></is></c><c r="B5" t="inlineStr"><is><t>198.51.100.12:2222</t></is></c></row>`
	return buildXLSX(t, map[string]string{
		"xl/worksheets/sheet1.xml": sheetXML(rows),
		"xl/sharedStrings.xml":     shared,
	})
}

func TestParseRoutersXLSX(t *testing.T) {
	rows, issues, total, err := ParseRoutersCSV(sampleXLSX(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 0 || total != 3 || len(rows) != 3 {
		t.Fatalf("rows=%d issues=%v total=%d", len(rows), issues, total)
	}
	r0, r1, r2 := rows[0], rows[1], rows[2]
	if r0.Name != "Объект 1" || r0.Host != "198.51.100.10" || r0.Port != ImportRouterPort || r0.Password.Reveal() != "12345678" || r0.Line != 2 {
		t.Errorf("строка 2: %+v", r0)
	}
	if r1.Name != "Объект 2" || r1.Host != "198.51.100.11" || r1.Port != ImportRouterPort || r1.Password.Reveal() != `pass;word"example` || r1.Line != 3 {
		t.Errorf("строка 3: %+v", r1)
	}
	// Пустая строка 4 пропущена, но номера строк остаются листовыми.
	if r2.Name != "Объект 3" || r2.Port != ImportRouterPort || r2.Password.Reveal() != "" || r2.Line != 5 {
		t.Errorf("строка 5: %+v", r2)
	}
}

func TestParseRoutersXLSXColumnGapAndOrder(t *testing.T) {
	// Колонки: B — «ip», D — «Адрес», F — «Пароль»; A, C, E пусты.
	rows := `<row r="1"><c r="B1" t="inlineStr"><is><t>ip</t></is></c><c r="D1" t="inlineStr"><is><t>Адрес</t></is></c><c r="F1" t="inlineStr"><is><t>Пароль</t></is></c></row>` +
		`<row r="2"><c r="B2" t="inlineStr"><is><t>198.51.100.20:2200</t></is></c><c r="D2" t="inlineStr"><is><t>Объект</t></is></c><c r="F2" t="inlineStr"><is><t>secret-example</t></is></c></row>`
	data := buildXLSX(t, map[string]string{"xl/worksheets/sheet1.xml": sheetXML(rows)})
	got, issues, _, err := ParseRoutersCSV(data)
	if err != nil || len(issues) != 0 || len(got) != 1 {
		t.Fatalf("err=%v issues=%v rows=%d", err, issues, len(got))
	}
	if got[0].Host != "198.51.100.20" || got[0].Port != ImportRouterPort || got[0].Password.Reveal() != "secret-example" {
		t.Errorf("%+v", got[0])
	}
}

func TestParseRoutersXLSXFirstSheetByWorkbook(t *testing.T) {
	// В workbook.xml первым стоит лист, лежащий в sheet2.xml.
	wb := `<?xml version="1.0"?><workbook ` + xlsxMain + ` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>` +
		`<sheet name="Первый" sheetId="1" r:id="rId9"/><sheet name="Второй" sheetId="2" r:id="rId1"/></sheets></workbook>`
	rels := `<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId9" Type="x" Target="worksheets/sheet2.xml"/><Relationship Id="rId1" Type="x" Target="worksheets/sheet1.xml"/></Relationships>`
	good := `<row r="1"><c r="A1" t="inlineStr"><is><t>Адрес</t></is></c><c r="B1" t="inlineStr"><is><t>ip</t></is></c></row>` +
		`<row r="2"><c r="A2" t="inlineStr"><is><t>Верный</t></is></c><c r="B2" t="inlineStr"><is><t>198.51.100.30</t></is></c></row>`
	other := `<row r="1"><c r="A1" t="inlineStr"><is><t>Чужое</t></is></c></row>`
	data := buildXLSX(t, map[string]string{
		"xl/workbook.xml":            wb,
		"xl/_rels/workbook.xml.rels": rels,
		"xl/worksheets/sheet1.xml":   sheetXML(other),
		"xl/worksheets/sheet2.xml":   sheetXML(good),
	})
	got, _, _, err := ParseRoutersCSV(data)
	if err != nil || len(got) != 1 || got[0].Name != "Верный" {
		t.Fatalf("err=%v rows=%+v", err, got)
	}
}

func TestParseRoutersXLSXErrors(t *testing.T) {
	cases := map[string][]byte{
		"xls (старый формат)": append([]byte("\xd0\xcf\x11\xe0"), make([]byte, 64)...),
		"битый архив":         []byte("PK\x03\x04 это не архив"),
		"нет листа":           buildXLSX(t, map[string]string{"xl/sharedStrings.xml": `<sst ` + xlsxMain + `/>`}),
		"нет колонок":         buildXLSX(t, map[string]string{"xl/worksheets/sheet1.xml": sheetXML(`<row r="1"><c r="A1" t="inlineStr"><is><t>Что-то</t></is></c></row>`)}),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, _, err := ParseRoutersCSV(data)
			var fe *FieldError
			if err == nil || !asFieldError(err, &fe) || fe.Field != "body" {
				t.Fatalf("ожидалась ошибка тела, получено %v", err)
			}
			if strings.Contains(fe.Reason, "Что-то") {
				t.Error("значение ячейки попало в текст ошибки")
			}
		})
	}
}

func TestParseRoutersXLSXRowLimit(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<row r="1"><c r="A1" t="inlineStr"><is><t>Адрес</t></is></c><c r="B1" t="inlineStr"><is><t>ip</t></is></c></row>`)
	for i := 2; i <= MaxRouterImportRows+3; i++ {
		n := strconv.Itoa(i)
		sb.WriteString(`<row r="` + n + `"><c r="A` + n + `" t="inlineStr"><is><t>Объект ` + n + `</t></is></c><c r="B` + n +
			`" t="inlineStr"><is><t>198.51.` + strconv.Itoa(i/250) + `.` + strconv.Itoa(i%250+1) + `</t></is></c></row>`)
	}
	data := buildXLSX(t, map[string]string{"xl/worksheets/sheet1.xml": sheetXML(sb.String())})
	if len(data) > MaxRouterImportBytes {
		t.Skip("синтетическая книга больше предела размера")
	}
	if _, _, _, err := ParseRoutersCSV(data); err == nil {
		t.Fatal("ожидалась ошибка о числе строк")
	}
}

func asFieldError(err error, target **FieldError) bool {
	fe, ok := err.(*FieldError)
	if ok {
		*target = fe
	}
	return ok
}
