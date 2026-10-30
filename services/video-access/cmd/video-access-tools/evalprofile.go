package main

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/workflow"
)

// Замеры времени по этапам (скачивание, паспорт, текст PDF, Tesseract,
// Paddle) — с разбивкой по формату файла и размеру изображения. Без ПДн:
// в консоль — агрегаты, в out/timing-*.csv и out/summary-*.csv — только ID
// сделок, форматы, размеры, время, флаги и коды причин (эти файлы можно читать).

type profileCell struct {
	files, pages, cached int
	failed               int
	srcMPix, mpix        float64
	elapsed, server      time.Duration
	load                 time.Duration
}

func (c *profileCell) add(st docs.OCRStat) {
	if st.Cached {
		c.cached++
		return
	}
	if st.Failed {
		// Время неудачных запросов — в итог этапа; размеры не известны.
		c.failed++
		c.elapsed += st.Elapsed
		return
	}
	c.files++
	c.pages += st.Pages
	c.srcMPix += st.SrcMPix
	c.mpix += st.MPix
	c.elapsed += st.Elapsed
	c.server += time.Duration(st.ServerMS) * time.Millisecond
	c.load += time.Duration(st.LoadMS) * time.Millisecond
}

type profile struct {
	byFormat map[string]*profileCell // op|format
	bySize   map[string]*profileCell // op|корзина Мп
	byOp     map[string]*profileCell
	deals    int
	total    time.Duration
}

func newProfile() *profile {
	return &profile{byFormat: map[string]*profileCell{}, bySize: map[string]*profileCell{}, byOp: map[string]*profileCell{}}
}

// mpixBucket — корзина по самой большой странице файла (исходный размер).
func mpixBucket(mp float64) string {
	switch {
	case mp <= 0:
		return "—"
	case mp < 2:
		return "<2 Мп"
	case mp < 5:
		return "2–5 Мп"
	case mp < 9:
		return "5–9 Мп"
	case mp < 13:
		return "9–13 Мп"
	}
	return "≥13 Мп"
}

func cell(m map[string]*profileCell, key string) *profileCell {
	if m[key] == nil {
		m[key] = &profileCell{}
	}
	return m[key]
}

func (p *profile) add(row evalRow) {
	p.deals++
	p.total += row.total
	for _, st := range row.stats {
		cell(p.byOp, st.Op).add(st)
		cell(p.byFormat, st.Op+"|"+string(st.Format)).add(st)
		if st.Op != docs.OpDownload && st.Op != docs.OpPDFText {
			cell(p.bySize, st.Op+"|"+mpixBucket(st.MaxSrcMPix)).add(st)
		}
	}
}

var profileOps = []string{docs.OpDownload, docs.OpPassport, docs.OpPDFText, docs.OpTesseract, docs.OpPaddle}

func opLabel(op string) string {
	switch op {
	case docs.OpDownload:
		return "скачивание"
	case docs.OpPassport:
		return "паспорт"
	case docs.OpPDFText:
		return "текст PDF"
	}
	return op
}

func secs(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) }

func avgSecs(d time.Duration, n int) string {
	if n == 0 {
		return "—"
	}
	return secs(d / time.Duration(n))
}

func avgMP(v float64, n int) string {
	if n == 0 {
		return "—"
	}
	return strconv.FormatFloat(v/float64(n), 'f', 1, 64)
}

func (p *profile) print(w io.Writer) {
	if p.deals == 0 {
		return
	}
	fmt.Fprintf(w, "\n== Время по этапам: %d сделок, всего %s с (среднее %s с на сделку) ==\n", p.deals, secs(p.total), avgSecs(p.total, p.deals))
	tw := newTable(w)
	fmt.Fprintln(tw, "  этап\tформат\tфайлов\tиз кэша\tошибок\tстраниц\tМп на файл (исх → OCR)\tвсего, с\tна файл, с\tна сделку, с\tдоля\tиз них чтение/растр., с")
	for _, op := range profileOps {
		var keys []string
		for k := range p.byFormat {
			if strings.HasPrefix(k, op+"|") {
				keys = append(keys, k)
			}
		}
		if len(keys) == 0 {
			continue
		}
		sort.Strings(keys)
		rows := append([]string{""}, keys...) // "" — итог по этапу
		for _, k := range rows {
			c, format := p.byOp[op], "все"
			if k != "" {
				c, format = p.byFormat[k], strings.TrimPrefix(k, op+"|")
				if len(keys) == 1 {
					continue // одна строка формата повторяла бы итог
				}
			}
			share := "—"
			if p.total > 0 {
				share = fmt.Sprintf("%.0f%%", 100*c.elapsed.Seconds()/p.total.Seconds())
			}
			label := "  " + opLabel(op)
			if k != "" {
				label = "    "
			} else if len(keys) == 1 {
				format = strings.TrimPrefix(keys[0], op+"|")
			}
			fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%d\t%s → %s\t%s\t%s\t%s\t%s\t%s\n", label, format, c.files, c.cached, c.failed, c.pages,
				avgMP(c.srcMPix, c.files), avgMP(c.mpix, c.files), secs(c.elapsed), avgSecs(c.elapsed, c.files),
				avgSecs(c.elapsed, p.deals), share, secs(c.load))
		}
	}
	tw.Flush()

	fmt.Fprintln(w, "\nПо размеру изображения (самая большая страница файла, исходный размер):")
	tw = newTable(w)
	fmt.Fprintln(tw, "  этап\tразмер\tфайлов\tстраниц\tМп на файл (исх → OCR)\tна файл, с\tна страницу, с")
	buckets := []string{"<2 Мп", "2–5 Мп", "5–9 Мп", "9–13 Мп", "≥13 Мп"}
	for _, op := range []string{docs.OpPassport, docs.OpTesseract, docs.OpPaddle} {
		for _, b := range buckets {
			c := p.bySize[op+"|"+b]
			if c == nil || c.files == 0 {
				continue
			}
			fmt.Fprintf(tw, "  %s\t%s\t%d\t%d\t%s → %s\t%s\t%s\n", opLabel(op), b, c.files, c.pages,
				avgMP(c.srcMPix, c.files), avgMP(c.mpix, c.files), avgSecs(c.elapsed, c.files), avgSecs(c.elapsed, c.pages))
		}
	}
	tw.Flush()
}

// ---------- CSV без ПДн ----------

type plainCSV struct {
	f *os.File
	w *csv.Writer
}

func newPlainCSV(path string, header []string) (*plainCSV, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	w := csv.NewWriter(f)
	w.Comma = ';'
	if err := w.Write(header); err != nil {
		f.Close()
		return nil, err
	}
	return &plainCSV{f: f, w: w}, nil
}

func (c *plainCSV) write(rec []string) error {
	if err := c.w.Write(rec); err != nil {
		return err
	}
	c.w.Flush()
	return c.w.Error()
}

func (c *plainCSV) Close() error {
	if c.f == nil {
		return nil
	}
	c.w.Flush()
	err := c.f.Close()
	c.f = nil
	return err
}

var timingHeader = []string{"deal_id", "op", "format", "bytes", "pages", "src_mpix", "mpix", "elapsed_ms", "server_ms", "load_ms", "cached", "failed", "retries"}

func writeTiming(c *plainCSV, row evalRow) error {
	for _, st := range row.stats {
		if err := c.write([]string{
			strconv.FormatInt(row.deal.ID, 10), st.Op, string(st.Format), strconv.Itoa(st.Bytes), strconv.Itoa(st.Pages),
			strconv.FormatFloat(st.SrcMPix, 'f', 2, 64), strconv.FormatFloat(st.MPix, 'f', 2, 64),
			strconv.FormatInt(st.Elapsed.Milliseconds(), 10), strconv.Itoa(st.ServerMS), strconv.Itoa(st.LoadMS),
			strconv.FormatBool(st.Cached), strconv.FormatBool(st.Failed), strconv.Itoa(st.Retries),
		}); err != nil {
			return err
		}
	}
	return nil
}

var summaryHeader = []string{"deal_id", "kind", "egrn_source", "passport", "address_found", "owners_found", "owner_match",
	"address_match", "house", "verdict", "codes", "fallback_files", "errors", "total_ms", "passport_ms", "egrn_ms", "download_ms"}

// writeSummary — итог сделки для сравнения прогонов: флаги и коды причин, без ПДн.
func writeSummary(c *plainCSV, row evalRow, hc *houseCheck) error {
	res := row.result
	kind := "keys"
	if row.ipeye {
		kind = "ipeye"
	}
	addrMatch := "-"
	if res.AddressChecked {
		addrMatch = strconv.FormatBool(res.Address.Matched())
	}
	house := "-"
	if hc != nil {
		h, r := hc.decideHouse(row)
		house = map[houses.Result]string{houses.Found: "found", houses.Ambiguous: "ambiguous", houses.CorpusUnknown: "corpus_unknown", houses.NotFound: "not_found"}[r]
		if r == houses.Found {
			house += ":" + h.ID
		}
	}
	var codes []string
	for _, r := range res.Reasons {
		codes = append(codes, workflow.ReasonCode(r))
	}
	sort.Strings(codes)
	return c.write([]string{
		strconv.FormatInt(row.deal.ID, 10), kind, string(row.egrnSource), strconv.FormatBool(res.PassportRecognized),
		strconv.FormatBool(row.egrn.AddressFound && row.egrn.Address.House != ""), strconv.FormatBool(res.OwnersFound),
		res.OwnerMatch.String(), addrMatch, house, string(res.Verdict), strings.Join(codes, ","),
		strconv.Itoa(row.fallbackFiles), strconv.Itoa(len(row.errors)), strconv.FormatInt(row.total.Milliseconds(), 10),
		strconv.FormatInt(row.passportTime.Milliseconds(), 10), strconv.FormatInt(row.egrnTime.Milliseconds(), 10),
		strconv.FormatInt(row.downloadTime.Milliseconds(), 10),
	})
}
