package domain

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"errors"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// Пределы разбора книги Excel: книга приходит от пользователя, поэтому размер распакованных частей и число ячеек
// ограничены (защита от «бомбы» в архиве).
const (
	maxXLSXPartBytes = 8 << 20
	maxXLSXCells     = 200000
	maxXLSXRows      = 20000
)

var (
	xlsxSignature = []byte("PK\x03\x04")
	oleSignature  = []byte("\xd0\xcf\x11\xe0")
	cellRefRe     = regexp.MustCompile(`^([A-Z]+)([0-9]+)$`)
)

// IsXLSX — тело похоже на книгу Excel (.xlsx — это zip-архив).
func IsXLSX(data []byte) bool { return bytes.HasPrefix(data, xlsxSignature) }

// xlsxToCSV превращает первый лист книги Excel в CSV с разделителем «;». Номера строк CSV совпадают с номерами строк
// листа (пустые строки пишутся пустыми), поэтому номера строк в отчёте импорта — те же, что видит человек в Excel.
// Значения ячеек в ошибки не попадают.
func xlsxToCSV(data []byte) ([]byte, error) {
	bad := func(reason string) error { return &FieldError{Field: "body", Reason: reason} }
	if bytes.HasPrefix(data, oleSignature) {
		return nil, bad("формат .xls не поддерживается: сохраните книгу как .xlsx или CSV")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, bad("файл Excel не разобран")
	}
	parts := map[string]*zip.File{}
	for _, f := range zr.File {
		parts[f.Name] = f
	}
	readPart := func(name string) ([]byte, error) {
		f, ok := parts[name]
		if !ok {
			return nil, errors.New("нет части")
		}
		if f.UncompressedSize64 > maxXLSXPartBytes {
			return nil, bad("книга Excel слишком большая")
		}
		rc, err := f.Open()
		if err != nil {
			return nil, bad("файл Excel не разобран")
		}
		defer rc.Close()
		b, err := io.ReadAll(io.LimitReader(rc, maxXLSXPartBytes+1))
		if err != nil || len(b) > maxXLSXPartBytes {
			return nil, bad("книга Excel слишком большая")
		}
		return b, nil
	}

	sheetPath := firstSheetPath(parts, readPart)
	sheetXML, err := readPart(sheetPath)
	if err != nil {
		var fe *FieldError
		if errors.As(err, &fe) {
			return nil, err
		}
		return nil, bad("в книге Excel не найден лист")
	}
	var shared []string
	if b, err := readPart("xl/sharedStrings.xml"); err == nil {
		if shared, err = parseSharedStrings(b); err != nil {
			return nil, bad("файл Excel не разобран")
		}
	} else {
		var fe *FieldError
		if errors.As(err, &fe) {
			return nil, err
		}
	}
	rows, err := parseSheetRows(sheetXML, shared)
	if err != nil {
		var fe *FieldError
		if errors.As(err, &fe) {
			return nil, err
		}
		return nil, bad("лист Excel не разобран")
	}

	var out bytes.Buffer
	w := csv.NewWriter(&out)
	w.Comma = ';'
	next := 1
	for _, r := range rows {
		for ; next < r.num; next++ {
			out.WriteByte('\n') // пустая строка листа
		}
		if err := w.Write(r.cells); err != nil {
			return nil, bad("лист Excel не разобран")
		}
		w.Flush()
		next = r.num + 1
	}
	w.Flush()
	return out.Bytes(), nil
}

// firstSheetPath — путь к первому листу книги: по workbook.xml и его связям, иначе xl/worksheets/sheet1.xml.
func firstSheetPath(parts map[string]*zip.File, read func(string) ([]byte, error)) string {
	const fallback = "xl/worksheets/sheet1.xml"
	wb, err := read("xl/workbook.xml")
	if err != nil {
		return fallback
	}
	var book struct {
		Sheets []struct {
			RID string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
		} `xml:"sheets>sheet"`
	}
	if xml.Unmarshal(wb, &book) != nil || len(book.Sheets) == 0 || book.Sheets[0].RID == "" {
		return fallback
	}
	rels, err := read("xl/_rels/workbook.xml.rels")
	if err != nil {
		return fallback
	}
	var rl struct {
		Rels []struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	if xml.Unmarshal(rels, &rl) != nil {
		return fallback
	}
	for _, r := range rl.Rels {
		if r.ID != book.Sheets[0].RID {
			continue
		}
		t := r.Target
		if strings.HasPrefix(t, "/") {
			t = strings.TrimPrefix(t, "/")
		} else {
			t = path.Join("xl", t)
		}
		if _, ok := parts[t]; ok {
			return t
		}
	}
	return fallback
}

// parseSharedStrings читает таблицу общих строк; в форматированном тексте склеиваются фрагменты <r><t>, подсказки
// произношения (<rPh>) пропускаются.
func parseSharedStrings(b []byte) ([]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(b))
	var (
		out     []string
		cur     strings.Builder
		inSI    bool
		inT     bool
		phDepth int
	)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI = true
				cur.Reset()
			case "rPh":
				phDepth++
			case "t":
				inT = inSI && phDepth == 0
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "si":
				out = append(out, cur.String())
				inSI = false
			case "rPh":
				phDepth--
			case "t":
				inT = false
			}
		case xml.CharData:
			if inT {
				cur.Write(t)
			}
		}
	}
}

type sheetRow struct {
	num   int
	cells []string
}

// parseSheetRows читает строки листа: ячейки раскладываются по колонкам из ссылок вида «B7», пропуски — пустые строки.
func parseSheetRows(b []byte, shared []string) ([]sheetRow, error) {
	dec := xml.NewDecoder(bytes.NewReader(b))
	var (
		rows    []sheetRow
		cur     *sheetRow
		cells   int
		inV     bool
		inIS    bool
		inT     bool
		cellTyp string
		cellCol = -1
		val     strings.Builder
		inCell  bool
		rowNum  int
	)
	finishCell := func() {
		if !inCell || cur == nil || cellCol < 0 {
			inCell = false
			return
		}
		v := val.String()
		switch cellTyp {
		case "s":
			if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && i >= 0 && i < len(shared) {
				v = shared[i]
			} else {
				v = ""
			}
		case "e":
			v = ""
		}
		for len(cur.cells) <= cellCol {
			cur.cells = append(cur.cells, "")
		}
		cur.cells[cellCol] = v
		inCell = false
	}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				rowNum++
				for _, a := range t.Attr {
					if a.Name.Local == "r" {
						if n, err := strconv.Atoi(a.Value); err == nil && n > 0 {
							rowNum = n
						}
					}
				}
				if rowNum > maxXLSXRows {
					return nil, &FieldError{Field: "body", Reason: "в листе Excel слишком много строк"}
				}
				rows = append(rows, sheetRow{num: rowNum})
				cur = &rows[len(rows)-1]
			case "c":
				if cells++; cells > maxXLSXCells {
					return nil, &FieldError{Field: "body", Reason: "в листе Excel слишком много ячеек"}
				}
				inCell, cellTyp, cellCol = true, "", -1
				val.Reset()
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "t":
						cellTyp = a.Value
					case "r":
						if m := cellRefRe.FindStringSubmatch(a.Value); m != nil {
							cellCol = colIndex(m[1])
						}
					}
				}
				if cellCol < 0 && cur != nil {
					cellCol = len(cur.cells)
				}
			case "v":
				inV = inCell
			case "is":
				inIS = inCell
			case "t":
				inT = inIS
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "c":
				finishCell()
			case "v":
				inV = false
			case "is":
				inIS = false
			case "t":
				inT = false
			case "row":
				cur = nil
			}
		case xml.CharData:
			if inV || inT {
				val.Write(t)
			}
		}
	}
	return rows, nil
}

// colIndex переводит имя колонки Excel («A», «AB») в индекс с нуля; слишком далёкие колонки отбрасываются.
func colIndex(s string) int {
	n := 0
	for _, r := range s {
		n = n*26 + int(r-'A'+1)
		if n > 1000 {
			return -1
		}
	}
	return n - 1
}
