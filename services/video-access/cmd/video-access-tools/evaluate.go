package main

import (
	"context"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"bitrix-auto/services/video-access/internal/app"
	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/doccache"
	"bitrix-auto/services/video-access/internal/documentsgw"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/requests"
	"bitrix-auto/services/video-access/internal/domain/workflow"
)

// Персональные данные: в stdout/stderr — только агрегированные метрики и
// маскированные значения. Подробности по сделкам — только в CSV в out/.
// Скачанные файлы держатся в памяти и затираются после обработки.

func runEvaluate(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("evaluate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common      commonFlags
		limit       int
		kind        string
		outDir      string
		engine      string
		compareOCR  bool
		prep        string
		layout      string
		tag         string
		fallback    string
		debugMasked bool
		debugFilter string
		setPath     string
		makeSet     string
		useCache    bool
		ocrCache    bool
		prefetch    int
		tessMaxSide int
		padMaxSide  int
		passMaxSide int
		fbMode      string
		debugHouse  bool
	)
	common.register(fs)
	fs.IntVar(&limit, "limit", 5, "сколько сделок проверить (сначала новые)")
	fs.StringVar(&kind, "kind", "all", "какие заявки: all | ipeye | keys (ключи/домофон с адресом)")
	fs.StringVar(&outDir, "out", "out", "каталог для CSV-отчёта (с персональными данными; не коммитится)")
	fs.StringVar(&engine, "engine", "", "OCR для фото/сканов ЕГРН: tesseract | paddle (по умолчанию — из конфига)")
	fs.StringVar(&tag, "tag", "", "суффикс имени CSV-отчёта (evaluate-<дата>-<tag>.csv)")
	fs.StringVar(&layout, "layout", "", "раскладка текста Tesseract: auto | rows (по умолчанию — из конфига)")
	fs.StringVar(&prep, "prep", "", "предобработка фото/сканов для Tesseract: basic | norm | adaptive (по умолчанию — из конфига)")
	fs.StringVar(&fallback, "fallback", "", "запасной OCR, если основной не нашёл адрес/правообладателей: paddle | none (по умолчанию — из конфига)")
	fs.BoolVar(&compareOCR, "compare-ocr", false, "дополнительно прогнать фото/сканы ЕГРН вторым движком OCR и сравнить")
	fs.BoolVar(&debugMasked, "debug-masked", false, "печатать маскированный текст ЕГРН (буквы ФИО и адресов — *, цифры — #)")
	fs.StringVar(&debugFilter, "debug-filter", "", "с --debug-masked: печатать только сделки, где не найдено: address | owners | any; mismatch — адрес ЕГРН не совпал с заявкой")
	fs.StringVar(&setPath, "set", "", "файл с ID сделок (по одному в строке) — проверить ровно их вместо отбора")
	fs.StringVar(&makeSet, "make-set", "", "отобрать набор для замеров (все IPEYE + ключи/домофон с адресом до --limit) и записать ID в файл")
	fs.IntVar(&prefetch, "prefetch", 0, "с --cache: только скачать файлы набора в кэш в N потоков и выйти")
	fs.BoolVar(&useCache, "cache", false, "кэш скачанных файлов и контактов в <out>/cache (ПДн; удалить после работы)")
	fs.BoolVar(&ocrCache, "ocr-cache", false, "кэш результатов распознавания по хешу файла в <out>/cache (ПДн; включает --cache)")
	fs.IntVar(&tessMaxSide, "tesseract-max-side", -1, "длинная сторона страницы перед Tesseract, px (0 — без уменьшения; по умолчанию — из конфига)")
	fs.IntVar(&padMaxSide, "paddle-max-side", -1, "то же перед запасным PaddleOCR (по умолчанию — из конфига)")
	fs.IntVar(&passMaxSide, "passport-max-side", -1, "то же для паспорта (по умолчанию — из конфига)")
	fs.StringVar(&fbMode, "fallback-mode", "", "какие файлы перечитывать запасным OCR: needed | all (по умолчанию — из конфига)")
	fs.BoolVar(&debugHouse, "debug-house", false, "только адрес дома из ЕГРН (город, улица или мкр, дом — без квартиры) и ближайший дом справочника; отчёты и кэш не пишутся (нужен --set)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "video-access-tools evaluate — пробная проверка документов на архивных сделках (только чтение)")
		fs.PrintDefaults()
	}
	if err := app.ParseFlags(fs, args); err != nil {
		return err
	}
	if limit <= 0 {
		fmt.Fprintln(stderr, "--limit должен быть больше 0")
		return app.ErrUsage
	}
	switch kind {
	case "all", "ipeye", "keys":
	default:
		fmt.Fprintln(stderr, "--kind: all | ipeye | keys")
		return app.ErrUsage
	}
	switch debugFilter {
	case "", "address", "owners", "any", "mismatch":
	default:
		fmt.Fprintln(stderr, "--debug-filter: address | owners | any | mismatch")
		return app.ErrUsage
	}
	if debugHouse && (setPath == "" || useCache || ocrCache) {
		fmt.Fprintln(stderr, "--debug-house: нужен --set и нельзя --cache/--ocr-cache (ничего не сохраняется)")
		return app.ErrUsage
	}
	if setPath != "" && makeSet != "" {
		fmt.Fprintln(stderr, "--set и --make-set вместе не используются")
		return app.ErrUsage
	}
	a, err := common.setup(fs, stderr)
	if err != nil {
		return err
	}
	dc := a.cfg.Documents
	if engine == "" {
		engine = dc.EGRNEngine
	}
	if prep != "" {
		dc.OCRPrep = prep
	}
	if layout != "" {
		dc.OCRLayout = layout
	}
	switch fallback {
	case "":
	case "none":
		dc.EGRNFallbackEngine = ""
	case "paddle":
		dc.EGRNFallbackEngine = fallback
	default:
		fmt.Fprintln(stderr, "--fallback: paddle | none")
		return app.ErrUsage
	}
	switch fbMode {
	case "":
	case "needed", "all":
		dc.EGRNFallbackMode = fbMode
	default:
		fmt.Fprintln(stderr, "--fallback-mode: needed | all")
		return app.ErrUsage
	}
	if tessMaxSide >= 0 {
		dc.TesseractMaxSide = tessMaxSide
	}
	if padMaxSide >= 0 {
		dc.PaddleMaxSide = padMaxSide
	}
	if passMaxSide >= 0 {
		dc.PassportMaxSide = passMaxSide
	}

	var cache *doccache.Cache
	if useCache || ocrCache {
		if cache, err = doccache.New(filepath.Join(outDir, "cache")); err != nil {
			return err
		}
		cache.OCR = ocrCache
	}
	ev, err := newEvaluator(ctx, a, dc, engine, compareOCR, cache)
	if err != nil {
		return err
	}
	ev.debugMasked, ev.debugFilter, ev.stdout = debugMasked, debugFilter, stdout

	// Справочники.
	cats, err := a.client.ListCategories(ctx)
	if err != nil {
		return err
	}
	cat, err := a.resolveCategory(cats, common.category)
	if err != nil {
		return err
	}
	stageList, err := a.client.ListStages(ctx, cat.ID)
	if err != nil {
		return err
	}
	fields, err := a.client.DealFields(ctx)
	if err != nil {
		return err
	}
	ev.lk = requests.NewLookup(fields, stageList)

	// Отбор сделок: набор из файла (--set) или по правилам.
	catID := cat.ID
	var picked []candidate
	if setPath != "" {
		ids, err := readDealSet(setPath)
		if err != nil {
			return err
		}
		byID := map[int64]bitrix.Deal{}
		if err := a.client.ListDeals(ctx, bitrix.DealQuery{IDs: ids}, func(d bitrix.Deal) bool {
			byID[d.ID] = d
			return true
		}); err != nil {
			return err
		}
		for _, id := range ids {
			if d, ok := byID[id]; ok {
				picked = append(picked, ev.classify(d))
			}
		}
		a.log.Info("набор сделок", "файл", setPath, "в_наборе", len(ids), "найдено", len(picked))
	} else {
		// Оба файла есть; IPEYE — любые, ключи/домофон — с адресом.
		// --make-set: все IPEYE и ключи/домофон, пока всего не наберётся --limit.
		var keys []candidate
		scanned, skippedNoFiles, skippedNoAddr := 0, 0, 0
		err = a.client.ListDeals(ctx, bitrix.DealQuery{CategoryID: &catID, NewestFirst: true}, func(d bitrix.Deal) bool {
			scanned++
			c := ev.classify(d)
			switch {
			case len(c.passport) == 0 || len(c.egrn) == 0:
				skippedNoFiles++
			case !c.ipeye && c.address.IsZero():
				skippedNoAddr++
			case makeSet != "" && !c.ipeye:
				keys = append(keys, c)
			case kind == "ipeye" && !c.ipeye, kind == "keys" && c.ipeye:
			default:
				picked = append(picked, c)
			}
			return makeSet != "" || len(picked) < limit
		})
		if err != nil {
			return err
		}
		if makeSet != "" {
			ipeyeN := len(picked)
			for _, c := range keys {
				if len(picked) >= limit {
					break
				}
				picked = append(picked, c)
			}
			if err := writeDealSet(makeSet, picked); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Набор записан: %s — %d сделок (IPEYE %d, ключи/домофон %d); просмотрено %d, без обоих файлов %d, ключи без адреса %d\n",
				makeSet, len(picked), ipeyeN, len(picked)-ipeyeN, scanned, skippedNoFiles, skippedNoAddr)
			return nil
		}
		a.log.Info("отбор сделок", "воронка", cat.ID, "просмотрено", scanned, "отобрано", len(picked),
			"без_обоих_файлов", skippedNoFiles, "ключи_без_адреса", skippedNoAddr)
	}

	if prefetch > 0 {
		if ev.cache == nil {
			fmt.Fprintln(stderr, "--prefetch работает только с --cache")
			return app.ErrUsage
		}
		done, failed := ev.prefetch(ctx, picked, prefetch)
		fmt.Fprintf(stdout, "Скачано в кэш: %d файлов, ошибок %d\n", done, failed)
		return nil
	}

	if debugHouse {
		return debugHouses(ctx, ev, a, picked, stdout)
	}

	// CSV-отчёт.
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return err
	}
	name := "evaluate-" + time.Now().Format("2006-01-02")
	if tag != "" {
		name += "-" + tag
	}
	csvPath := filepath.Join(outDir, name+".csv")
	report, err := newCSVReport(csvPath)
	if err != nil {
		return err
	}
	defer report.Close()
	// Замеры и итоги по сделкам без ПДн — для сравнения прогонов.
	suffix := strings.TrimPrefix(name, "evaluate-")
	timing, err := newPlainCSV(filepath.Join(outDir, "timing-"+suffix+".csv"), timingHeader)
	if err != nil {
		return err
	}
	defer timing.Close()
	summary, err := newPlainCSV(filepath.Join(outDir, "summary-"+suffix+".csv"), summaryHeader)
	if err != nil {
		return err
	}
	defer summary.Close()
	prof := newProfile()

	// Справочник домов — если есть (без него сверка домов пропускается).
	var hc *houseCheck
	if dir, err := config.LoadHouses(a.cfg.Service.HousesFile); err == nil {
		hc = newHouseCheck(dir, dc.AddressMaxDistance)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	m := newMetrics()
	for i, c := range picked {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		row := ev.evaluate(ctx, c)
		row.hasAccount = strings.TrimSpace(ev.fieldText(c.deal, a.cfg.Service.AccountField)) != ""
		m.add(row)
		if hc != nil {
			hc.add(row)
		}
		if err := report.write(row); err != nil {
			return err
		}
		prof.add(row)
		if err := writeTiming(timing, row); err != nil {
			return err
		}
		if err := writeSummary(summary, row, hc); err != nil {
			return err
		}
		a.log.Info("сделка проверена", "n", i+1, "из", len(picked), "deal", c.deal.ID,
			"вердикт", row.result.Verdict, "мс", row.total.Milliseconds())
	}
	if err := report.Close(); err != nil {
		return err
	}

	m.print(stdout, engine, ev.compareEngine)
	fmt.Fprintf(stdout, "\nПараметры: max_side Tesseract %d, Paddle %d, паспорт %d, запасной OCR %q (%s)\n",
		dc.TesseractMaxSide, dc.PaddleMaxSide, dc.PassportMaxSide, dc.EGRNFallbackEngine, dc.EGRNFallbackMode)
	prof.print(stdout)
	if hc != nil {
		hc.print(stdout)
		aliasPath := filepath.Join(outDir, name+"-aliases.yaml")
		if n, err := hc.save(aliasPath); err != nil {
			return err
		} else if n > 0 {
			fmt.Fprintf(stdout, "Подсказки синонимов домов (%d адресов, без квартир): %s\n", n, aliasPath)
		}
	}
	fmt.Fprintf(stdout, "\nПодробный отчёт (с персональными данными): %s\nЗамеры и итоги по сделкам без ПДн: %s, %s\n",
		csvPath, timing.f.Name(), summary.f.Name())
	return nil
}

// candidate — отобранная сделка.
type candidate struct {
	deal     bitrix.Deal
	ipeye    bool
	passport []bitrix.FileRef
	egrn     []bitrix.FileRef
	address  docs.Address
}

type evaluator struct {
	a             *cli
	dc            config.Documents
	lk            requests.Lookup
	ipeyeTitle    requests.TitleMatcher
	proc          *docs.Processor
	compare       *docs.Processor // второй движок OCR (--compare-ocr)
	compareEngine string
	checkCfg      docs.CheckConfig
	people        *peopleCache
	maxBytes      int64
	debugMasked   bool
	debugFilter   string
	stdout        io.Writer
	cache         *doccache.Cache // nil — без кэша
}

// readDealSet читает набор сделок: по одному ID в строке, # — комментарий.
func readDealSet(path string) ([]int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ids []int64
	seen := map[int64]bool{}
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		id, err := strconv.ParseInt(line, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("%s, строка %d: ожидается ID сделки", path, i+1)
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("%s: нет ни одного ID сделки", path)
	}
	return ids, nil
}

// writeDealSet записывает только ID сделок (без ПДн).
func writeDealSet(path string, cs []candidate) error {
	var b strings.Builder
	b.WriteString("# Набор сделок для замеров evaluate --set (только ID)\n")
	for _, c := range cs {
		b.WriteString(strconv.FormatInt(c.deal.ID, 10) + "\n")
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

func newEvaluator(ctx context.Context, a *cli, dc config.Documents, engine string, compare bool, cache *doccache.Cache) (*evaluator, error) {
	// Распознавание — сервис documents: основной экземпляр и (если задан) PaddleOCR.
	if a.cfg.DocumentsURL == "" || a.cfg.DocumentsToken == "" {
		return nil, config.ErrNoDocuments
	}
	svc, err := documentsgw.New(documentsgw.Options{
		BaseURL: a.cfg.DocumentsURL, Token: a.cfg.DocumentsToken, Engine: "tesseract", Timeout: dc.OCRTimeout,
	})
	if err != nil {
		return nil, err
	}
	if _, err := svc.Health(ctx); err != nil {
		return nil, fmt.Errorf("%w; запустите сервис documents (README сервиса documents)", err)
	}
	var paddle *documentsgw.Client
	if a.cfg.DocumentsPaddleURL != "" {
		paddle, err = documentsgw.New(documentsgw.Options{
			BaseURL: a.cfg.DocumentsPaddleURL, Token: a.cfg.DocumentsToken, Engine: "paddle", Timeout: dc.OCRTimeout,
		})
		if err != nil {
			return nil, err
		}
	}
	engines := map[string]docs.TextRecognizer{"tesseract": svc.WithPrep(dc.OCRPrep).WithLayout(dc.OCRLayout).WithMaxSide(dc.TesseractMaxSide)}
	if paddle != nil {
		if _, err := paddle.Health(ctx); err != nil {
			a.log.Warn("PaddleOCR недоступен", "url", a.cfg.DocumentsPaddleURL, "err", err.Error())
		} else {
			engines["paddle"] = paddle.WithMaxSide(dc.PaddleMaxSide)
		}
	}
	passSvc := svc.WithPassportMaxSide(dc.PassportMaxSide)
	var (
		passRec docs.PassportRecognizer = passSvc
		pdfText docs.PDFTextExtractor   = svc
	)
	if cache != nil && cache.OCR {
		// Ключ паспорта — с размером: результат зависит от уменьшения.
		passRec = doccache.NewPassport(cache, passSvc, "passport"+doccache.MaxSideSuffix(dc.PassportMaxSide))
		pdfText = doccache.NewPDF(cache, svc)
		for name, e := range engines {
			engines[name] = doccache.NewText(cache, e)
		}
	}
	ocr, ok := engines[engine]
	if !ok {
		return nil, fmt.Errorf("движок OCR %q недоступен (для paddle задайте VIDEO_ACCESS_DOCUMENTS_PADDLE_URL и запустите экземпляр documents -Paddle)", engine)
	}
	ev := &evaluator{
		a:          a,
		dc:         dc,
		cache:      cache,
		ipeyeTitle: requests.NewTitleMatcher([]string{"IPEYE"}),
		proc:       &docs.Processor{Passport: passRec, PDF: pdfText, OCR: ocr},
		checkCfg: docs.CheckConfig{
			NameMaxDistance:     dc.NameMaxDistance,
			AddressMaxDistance:  dc.AddressMaxDistance,
			RequireContactMatch: dc.RequireContactMatch,
		},
		people:   newPeopleCache(a),
		maxBytes: int64(dc.MaxFileMB) << 20,
	}
	if dc.EGRNFallbackEngine != "" {
		fb, ok := engines[dc.EGRNFallbackEngine]
		if !ok || dc.EGRNFallbackEngine == engine {
			return nil, fmt.Errorf("запасной OCR %q недоступен (запустите ocrsvc\\start.ps1 -Paddle и задайте documents.paddle_url)", dc.EGRNFallbackEngine)
		}
		ev.proc.Fallback = fb
	}
	if compare {
		for name, e := range engines {
			if name != engine {
				ev.compare = &docs.Processor{PDF: pdfText, OCR: e}
				ev.compareEngine = name
			}
		}
		if ev.compare == nil {
			return nil, errors.New("--compare-ocr: второй движок OCR недоступен (нужны оба: tesseract и paddle)")
		}
	}
	return ev, nil
}

func (ev *evaluator) classify(d bitrix.Deal) candidate {
	c := candidate{
		deal:     d,
		ipeye:    ev.ipeyeTitle.Match(d.Title),
		passport: bitrix.DealFiles(d, ev.dc.PassportField),
		egrn:     bitrix.DealFiles(d, ev.dc.EGRNField),
	}
	c.address = formAddress(ev.dc, func(code string) string { return ev.fieldText(d, code) }, true)
	return c
}

// fieldText — значение поля сделки текстом (варианты списков — их названия).
func (ev *evaluator) fieldText(d bitrix.Deal, code string) string {
	raw, ok := d.Fields[code]
	if !ok || code == "" {
		return ""
	}
	meta, ok := ev.lk.Fields[code]
	if !ok {
		meta = bitrix.FieldMeta{Code: code}
	}
	return strings.TrimSpace(requests.FormatValue(meta, raw, ev.lk))
}

// evalRow — результат по одной сделке (ПДн — только в CSV).
type evalRow struct {
	deal            bitrix.Deal
	stageName       string
	ipeye           bool
	passportFormats []docs.Format
	egrnFormats     []docs.Format
	egrnSource      docs.SourceKind
	contactName     string
	egrn            docs.EGRN
	dealAddress     docs.Address
	result          docs.CheckResult
	errors          []string
	total           time.Duration
	passportTime    time.Duration
	egrnTime        time.Duration
	downloadTime    time.Duration
	compare         *compareRow
	fallbackFiles   int      // файлов, ушедших в запасной OCR
	pdfOCRFiles     int      // PDF с текстом, дополнительно распознанных OCR
	docTypes        []string // типы документов, найденные на файлах паспорта
	hasAccount      bool     // в сделке заполнен лицевой счёт
	stats           []docs.OCRStat
}

// compareRow — тот же ЕГРН, распознанный вторым движком OCR.
type compareRow struct {
	ran        bool
	result     docs.CheckResult
	egrn       docs.EGRN
	time       time.Duration
	primaryOCR time.Duration
}

func (ev *evaluator) evaluate(ctx context.Context, c candidate) (row evalRow) {
	started := time.Now()
	row = evalRow{deal: c.deal, ipeye: c.ipeye, dealAddress: c.address}
	stats := &docs.Stats{}
	ctx = docs.WithStats(ctx, stats)
	defer func() { row.stats = stats.Items() }()
	if s, ok := ev.lk.Stages[c.deal.StageID]; ok {
		row.stageName = s.Name
	}
	in := docs.CheckInput{CheckContact: true, DealAddress: c.address}

	// Паспорт: все файлы поля, документы со всех файлов.
	t0 := time.Now()
	unsupported, failed := 0, 0
	for _, ref := range c.passport {
		data, err := ev.download(ctx, ref, &row.downloadTime)
		if err != nil {
			failed++
			row.errors = append(row.errors, "паспорт: "+err.Error())
			continue
		}
		pf, err := ev.proc.RecognizePassport(ctx, data)
		clear(data)
		row.passportFormats = append(row.passportFormats, pf.Format)
		switch {
		case errors.Is(err, docs.ErrUnsupported):
			unsupported++
		case err != nil:
			failed++
			row.errors = append(row.errors, "паспорт: "+err.Error())
		}
		in.Passports = append(in.Passports, pf.Documents...)
		for _, d := range pf.Documents {
			dt := d.DocType
			if d.Recognized() {
				dt += " (ФИО есть)"
			}
			row.docTypes = append(row.docTypes, dt)
		}
	}
	row.passportTime = time.Since(t0)
	if !anyRecognized(in.Passports) {
		switch {
		case unsupported == len(c.passport):
			in.PassportProblem = docs.ReasonPassportUnsupported
		case failed > 0:
			in.PassportProblem = docs.ReasonPassportError
		}
	}

	// Контакт.
	if len(c.deal.ContactIDs) > 0 {
		if ct, err := ev.contact(ctx, c.deal.ContactIDs[0]); err == nil {
			row.contactName = ct.FullName()
		} else {
			row.errors = append(row.errors, "контакт: "+err.Error())
		}
	}
	in.ContactName = row.contactName

	// ЕГРН: текст всех файлов поля.
	t1 := time.Now()
	var texts, compareTexts, masked []string
	unsupported, failed = 0, 0
	var compareTime, primaryOCRTime time.Duration
	var ocrFiles []docs.FallbackFile // для запасного OCR (только если он настроен)
	defer func() {
		for _, f := range ocrFiles {
			clear(f.Data)
		}
	}()
	for _, ref := range c.egrn {
		data, err := ev.download(ctx, ref, &row.downloadTime)
		if err != nil {
			failed++
			row.errors = append(row.errors, "ЕГРН: "+err.Error())
			continue
		}
		ts := time.Now()
		et, err := ev.proc.ExtractEGRNText(ctx, data)
		ocrTime := time.Since(ts)
		row.egrnFormats = append(row.egrnFormats, et.Format)
		switch {
		case errors.Is(err, docs.ErrUnsupported):
			unsupported++
		case err != nil:
			failed++
			row.errors = append(row.errors, "ЕГРН: "+err.Error())
		default:
			texts = append(texts, et.Text)
			row.egrnSource = mergeSource(row.egrnSource, et.Source)
			if et.Source == docs.SourcePDFText && len(et.Engines) > 1 {
				row.pdfOCRFiles++
			}
			if ev.debugMasked {
				masked = append(masked, fmt.Sprintf("\n----- сделка #%d, ЕГРН %s (%s), маскированный текст -----\n%s\n",
					c.deal.ID, et.Format, et.Source, docs.MaskText(et.Text)))
			}
		}
		// Сравнение движков OCR — только для того, что распознавалось OCR.
		if ev.compare != nil && err == nil && et.Source != docs.SourcePDFText {
			primaryOCRTime += ocrTime
			tc := time.Now()
			if ct, cerr := ev.compare.ExtractEGRNText(ctx, data); cerr == nil {
				compareTexts = append(compareTexts, ct.Text)
			} else {
				row.errors = append(row.errors, "ЕГРН ("+ev.compareEngine+"): "+cerr.Error())
			}
			compareTime += time.Since(tc)
		}
		if err == nil && et.UsesOCR() && ev.proc.Fallback != nil {
			ocrFiles = append(ocrFiles, docs.FallbackFile{Data: data, Text: et.Text})
		} else {
			clear(data)
		}
	}
	row.egrnTime = time.Since(t1)
	if len(texts) == 0 {
		switch {
		case len(c.egrn) > 0 && unsupported == len(c.egrn):
			in.EGRNProblem = docs.ReasonEGRNUnsupported
		default:
			in.EGRNProblem = docs.ReasonEGRNError
		}
	}
	// Если по всем файлам вместе не найдено главное — запасной OCR фото/сканов.
	tf := time.Now()
	var enough func(docs.EGRN) bool
	if ev.dc.EGRNFallbackMode != "all" {
		enough = docs.FallbackEnough(in, ev.checkCfg)
	}
	fb, err := ev.proc.RunFallback(ctx, texts, ocrFiles, enough)
	if err != nil {
		row.errors = append(row.errors, "ЕГРН: "+err.Error())
	}
	row.egrnTime += time.Since(tf)
	row.egrn, row.fallbackFiles = fb.EGRN, fb.Files
	for _, t := range fb.Texts {
		if ev.debugMasked {
			masked = append(masked, fmt.Sprintf("\n----- сделка #%d, ЕГРН, запасной OCR, маскированный текст -----\n%s\n",
				c.deal.ID, docs.MaskText(t)))
		}
	}
	in.EGRN = row.egrn
	row.result = docs.Check(in, ev.checkCfg)
	if ev.debugMasked && ev.debugWanted(row) {
		for _, m := range masked {
			fmt.Fprint(ev.stdout, m)
		}
		var codes []string
		for _, r := range row.result.Reasons {
			codes = append(codes, workflow.ReasonCode(r))
		}
		fmt.Fprintf(ev.stdout, "  разбор #%d: виды %s, правообладателей %d (скрыто %v, организация %v), адрес %s, причины %s\n",
			c.deal.ID, joinKinds(row.egrn.Kinds), len(row.egrn.Owners), row.egrn.OwnersHidden, row.egrn.OwnersLegal,
			docs.MaskAddress(row.egrn.Address), strings.Join(codes, ","))
		ev.printNameDiagnostics(c.deal.ID, row)
	}

	if len(compareTexts) > 0 {
		cin := in
		cin.EGRN = docs.ParseEGRNFiles(compareTexts)
		cin.EGRNProblem = ""
		row.compare = &compareRow{ran: true, egrn: cin.EGRN, result: docs.Check(cin, ev.checkCfg),
			time: compareTime, primaryOCR: primaryOCRTime}
	}
	row.total = time.Since(started)
	return row
}

// debugWanted — печатать ли маскированный текст сделки (--debug-filter).
func (ev *evaluator) debugWanted(row evalRow) bool {
	noAddr := !row.egrn.AddressFound || row.egrn.Address.House == ""
	noOwners := len(row.egrn.Owners) == 0
	switch ev.debugFilter {
	case "address":
		return noAddr
	case "owners":
		return noOwners
	case "any":
		return noAddr || noOwners
	case "mismatch":
		return row.result.AddressChecked && len(row.result.Address.Problems()) > 0
	}
	return true
}

// printNameDiagnostics — без ПДн: только расстояния Левенштейна по частям ФИО
// (фамилия/имя/отчество) и длины частей, чтобы подбирать допуски.
func (ev *evaluator) printNameDiagnostics(dealID int64, row evalRow) {
	res := row.result
	if !res.PassportRecognized {
		return
	}
	show := func(what, other string) {
		d, l := docs.PartDistances(res.Passport, other)
		fmt.Fprintf(ev.stdout, "  диагностика #%d %s: правок Ф/И/О = %d/%d/%d (длины %d/%d/%d), слов %d\n",
			dealID, what, d[0], d[1], d[2], l[0], l[1], l[2], len(strings.Fields(other)))
	}
	if res.OwnerMatch != docs.NameFull {
		for i, o := range row.egrn.Owners {
			show(fmt.Sprintf("правообладатель %d", i+1), o)
		}
	}
	if res.ContactChecked && res.ContactMatch == docs.NameMismatch && row.contactName != "" {
		show("контакт", row.contactName)
	}
	if res.AddressChecked && len(res.Address.Problems()) > 0 {
		fmt.Fprintf(ev.stdout, "  диагностика #%d адрес ЕГРН (маск.): %s\n  диагностика #%d адрес заявки (маск.): %s\n",
			dealID, docs.MaskText(res.EGRNAddress.Raw), dealID, docs.MaskText(row.dealAddress.Raw))
	}
	if res.AddressChecked {
		doc, want := res.EGRNAddress, row.dealAddress
		for _, x := range []struct {
			name      string
			m         docs.ComponentMatch
			doc, want string
		}{
			{"город", res.Address.City, doc.City, want.City},
			{"улица", res.Address.Street, doc.Street, want.Street},
			{"дом", res.Address.House, doc.House, want.House},
			{"квартира", res.Address.Flat, doc.Flat, want.Flat},
		} {
			if x.m != docs.CompMismatch {
				continue
			}
			nd, nw := docs.NormalizeWord(x.doc), docs.NormalizeWord(x.want)
			fmt.Fprintf(ev.stdout, "  диагностика #%d адрес %s: слов док/заявка %d/%d, символов %d/%d, правок %d, вхождение %v, улица-тип %q\n",
				dealID, x.name, len(strings.Fields(x.doc)), len(strings.Fields(x.want)), len([]rune(nd)), len([]rune(nw)),
				docs.Levenshtein(nd, nw), nd != "" && nw != "" && (strings.Contains(nd, nw) || strings.Contains(nw, nd)), doc.StreetType)
		}
	}
}

func (ev *evaluator) download(ctx context.Context, ref bitrix.FileRef, spent *time.Duration) ([]byte, error) {
	if ev.cache != nil {
		if data, ok := ev.cache.GetFile(ref); ok {
			return data, nil
		}
	}
	started := time.Now()
	f, err := ev.a.client.DownloadFile(ctx, ref, ev.maxBytes)
	*spent += time.Since(started)
	if err != nil {
		return nil, err
	}
	docs.StatsFrom(ctx).Add(docs.OCRStat{Op: docs.OpDownload, Format: docs.DetectFormat(f.Data), Bytes: len(f.Data), Elapsed: time.Since(started)})
	if ev.cache != nil {
		ev.cache.PutFile(ref, f.Data)
	}
	return f.Data, nil
}

func (ev *evaluator) contact(ctx context.Context, id int64) (bitrix.Contact, error) {
	key := strconv.FormatInt(id, 10)
	var c bitrix.Contact
	if ev.cache != nil && ev.cache.GetJSON("contacts", key, &c) {
		return c, nil
	}
	c, err := ev.people.contact(ctx, id)
	if err == nil && ev.cache != nil {
		ev.cache.PutJSON("contacts", key, c)
	}
	return c, err
}

func anyRecognized(ps []docs.PassportResult) bool {
	for _, p := range ps {
		if p.Recognized() {
			return true
		}
	}
	return false
}

// mergeSource — источник текста сделки: PDF с текстом важнее OCR.
func mergeSource(cur, next docs.SourceKind) docs.SourceKind {
	rank := map[docs.SourceKind]int{docs.SourceNone: 0, "": 0, docs.SourcePhoto: 1, docs.SourcePDFScan: 2, docs.SourcePDFText: 3}
	if rank[next] > rank[cur] {
		return next
	}
	return cur
}

// ---------- CSV ----------

type csvReport struct {
	f *os.File
	w *csv.Writer
}

var csvHeader = []string{
	"deal_id", "тип", "стадия", "создана", "формат_паспорта", "паспорт_распознан", "тип_паспорта",
	"mrz_подтверждает", "фио_паспорт", "фио_контакт", "контакт_совпадение", "формат_егрн", "источник_текста_егрн",
	"правообладатели", "правообладатель_совпадение", "найден_в_тексте_раздела", "фио_скрыто",
	"адрес_егрн", "адрес_заявки", "сверка_адреса", "вердикт", "причины", "ошибки", "время_мс",
	"сравнение_ocr_правообладатель", "сравнение_ocr_адрес", "сравнение_ocr_вердикт", "сравнение_ocr_мс",
}

func newCSVReport(path string) (*csvReport, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	f.Write([]byte{0xEF, 0xBB, 0xBF}) // BOM — чтобы Excel открыл UTF-8
	w := csv.NewWriter(f)
	w.Comma = ';'
	if err := w.Write(csvHeader); err != nil {
		f.Close()
		return nil, err
	}
	return &csvReport{f: f, w: w}, nil
}

func (r *csvReport) write(row evalRow) error {
	res := row.result
	typ := "ключи/домофон"
	if row.ipeye {
		typ = "IPEYE"
	}
	addrCheck := "—"
	if res.AddressChecked {
		addrCheck = fmt.Sprintf("город: %s; улица: %s; дом: %s; кв.: %s", res.Address.City, res.Address.Street, res.Address.House, res.Address.Flat)
	}
	contact := "—"
	if res.ContactChecked {
		contact = res.ContactMatch.String()
	}
	rec := []string{
		strconv.FormatInt(row.deal.ID, 10), typ, row.stageName, row.deal.CreatedTime,
		joinFormats(row.passportFormats), yesNo(res.PassportRecognized), res.PassportDocType, yesNo(res.MRZConfirms),
		res.Passport.String(), row.contactName, contact, joinFormats(row.egrnFormats), string(row.egrnSource),
		strings.Join(row.egrn.Owners, " | "), res.OwnerMatch.String(), yesNo(res.OwnerFromSection), yesNo(row.egrn.OwnersHidden),
		row.egrn.Address.String(), row.dealAddress.String(), addrCheck, string(res.Verdict),
		strings.Join(res.Reasons, " | "), strings.Join(row.errors, " | "), strconv.FormatInt(row.total.Milliseconds(), 10),
		joinKinds(row.egrn.Kinds),
		"", "", "", "",
	}
	if c := row.compare; c != nil {
		n := len(rec)
		rec[n-4] = c.result.OwnerMatch.String()
		rec[n-3] = c.egrn.Address.String()
		rec[n-2] = string(c.result.Verdict)
		rec[n-1] = strconv.FormatInt(c.time.Milliseconds(), 10)
	}
	if err := r.w.Write(rec); err != nil {
		return err
	}
	r.w.Flush()
	return r.w.Error()
}

func (r *csvReport) Close() error {
	if r.f == nil {
		return nil
	}
	r.w.Flush()
	err := r.f.Close()
	r.f = nil
	return err
}

func joinFormats(fs []docs.Format) string {
	var s []string
	for _, f := range fs {
		s = append(s, string(f))
	}
	return strings.Join(s, ",")
}

func yesNo(b bool) string {
	if b {
		return "да"
	}
	return "нет"
}

// ---------- метрики ----------

type ratio struct{ ok, total int }

func (r *ratio) add(cond bool) {
	r.total++
	if cond {
		r.ok++
	}
}

func (r ratio) String() string {
	if r.total == 0 {
		return "—"
	}
	return fmt.Sprintf("%d/%d (%.0f%%)", r.ok, r.total, 100*float64(r.ok)/float64(r.total))
}

type groupMetrics struct {
	deals, pass      int
	ownersFound      ratio
	ownerMatch       ratio
	addressFound     ratio
	time             time.Duration
	compareOwners    ratio
	compareMatch     ratio
	compareAddr      ratio
	compareTime      time.Duration
	primaryOCRTime   time.Duration
	compareDeals     int
	comparePass      int
	compareAgreement ratio
}

type metrics struct {
	n                  int
	ipeye, keys        int
	passportRecognized ratio
	mrzConfirms        ratio
	contactMatch       ratio
	contactFull        ratio
	ownersFound        ratio
	ownersHidden       int
	ownerMatch         ratio
	addressFound       ratio
	addressFlat        ratio
	addressMatch       ratio
	pass               int
	reasons            map[string]int
	byEGRNSource       map[docs.SourceKind]*groupMetrics
	byPassportFormat   map[string]*ratio
	byKind             map[string]*ratio
	total              time.Duration
	passportTime       time.Duration
	egrnTime           time.Duration
	downloadTime       time.Duration
	errors             int
	fallbackFiles      int
	fallbackDeals      int
	pdfOCRFiles        int
	addrProblems       map[string]int
	docTypes           map[string]int // для нераспознанных паспортов
	// codesBySource — коды причин (workflow.ReasonCode) по источнику текста ЕГРН.
	codesBySource map[string]map[docs.SourceKind]int
	// kinds — вид документа по файлам поля ЕГРН.
	kinds map[docs.DocKind]int
}

func newMetrics() *metrics {
	return &metrics{
		codesBySource:    map[string]map[docs.SourceKind]int{},
		kinds:            map[docs.DocKind]int{},
		reasons:          map[string]int{},
		addrProblems:     map[string]int{},
		docTypes:         map[string]int{},
		byEGRNSource:     map[docs.SourceKind]*groupMetrics{},
		byPassportFormat: map[string]*ratio{},
		byKind:           map[string]*ratio{},
	}
}

func (m *metrics) add(r evalRow) {
	res := r.result
	m.n++
	kind := "ключи/домофон"
	if r.ipeye {
		m.ipeye++
		kind = "IPEYE"
	} else {
		m.keys++
	}
	if m.byKind[kind] == nil {
		m.byKind[kind] = &ratio{}
	}
	m.byKind[kind].add(res.Verdict == docs.VerdictPass)

	m.passportRecognized.add(res.PassportRecognized)
	if !res.PassportRecognized {
		if len(r.docTypes) == 0 {
			m.docTypes["документов не найдено"]++
		}
		for _, dt := range uniqStrings(r.docTypes) {
			m.docTypes[dt]++
		}
	}
	pf := joinFormats(uniqFormats(r.passportFormats))
	if pf == "" {
		pf = "нет"
	}
	if m.byPassportFormat[pf] == nil {
		m.byPassportFormat[pf] = &ratio{}
	}
	m.byPassportFormat[pf].add(res.PassportRecognized)
	if res.PassportRecognized {
		m.mrzConfirms.add(res.MRZConfirms)
	}
	if res.ContactChecked && r.contactName != "" {
		m.contactMatch.add(res.ContactMatch != docs.NameMismatch)
		m.contactFull.add(res.ContactMatch == docs.NameFull)
	}
	egrnOK := len(r.egrnFormats) > 0 && r.egrnSource != docs.SourceNone && r.egrnSource != ""
	if egrnOK {
		m.ownersFound.add(res.OwnersFound)
		if r.egrn.OwnersHidden {
			m.ownersHidden++
		}
		if res.PassportRecognized {
			m.ownerMatch.add(res.OwnerMatch == docs.NameFull)
		}
		m.addressFound.add(r.egrn.AddressFound && r.egrn.Address.House != "")
		m.addressFlat.add(r.egrn.Address.Flat != "")
	}
	if res.AddressChecked {
		m.addressMatch.add(res.Address.Matched())
		for _, p := range res.Address.Problems() {
			m.addrProblems[p]++
		}
		for _, x := range []struct {
			name string
			c    docs.ComponentMatch
		}{{"город", res.Address.City}, {"улица", res.Address.Street}, {"дом", res.Address.House}, {"квартира", res.Address.Flat}} {
			if x.c == docs.CompSkipped {
				m.addrProblems[x.name+": не заполнено в заявке"]++
			}
		}
	}
	if res.Verdict == docs.VerdictPass {
		m.pass++
	}
	src := r.egrnSource
	if src == "" {
		src = docs.SourceNone
	}
	for _, reason := range res.Reasons {
		m.reasons[reason]++
		code := workflow.ReasonCode(reason)
		if m.codesBySource[code] == nil {
			m.codesBySource[code] = map[docs.SourceKind]int{}
		}
		m.codesBySource[code][src]++
	}
	m.fallbackFiles += r.fallbackFiles
	m.pdfOCRFiles += r.pdfOCRFiles
	if r.fallbackFiles > 0 {
		m.fallbackDeals++
	}
	if len(r.errors) > 0 {
		m.errors++
	}
	for _, k := range r.egrn.Kinds {
		m.kinds[k]++
	}

	g := m.byEGRNSource[src]
	if g == nil {
		g = &groupMetrics{}
		m.byEGRNSource[src] = g
	}
	g.deals++
	if res.Verdict == docs.VerdictPass {
		g.pass++
	}
	g.ownersFound.add(res.OwnersFound)
	if res.PassportRecognized {
		g.ownerMatch.add(res.OwnerMatch == docs.NameFull)
	}
	g.addressFound.add(r.egrn.AddressFound && r.egrn.Address.House != "")
	g.time += r.total
	if c := r.compare; c != nil {
		g.compareDeals++
		g.compareOwners.add(c.result.OwnersFound)
		if res.PassportRecognized {
			g.compareMatch.add(c.result.OwnerMatch == docs.NameFull)
		}
		g.compareAddr.add(c.egrn.AddressFound && c.egrn.Address.House != "")
		g.compareTime += c.time
		g.primaryOCRTime += c.primaryOCR
		if c.result.Verdict == docs.VerdictPass {
			g.comparePass++
		}
		g.compareAgreement.add(c.result.Verdict == res.Verdict)
	}

	m.total += r.total
	m.passportTime += r.passportTime
	m.egrnTime += r.egrnTime
	m.downloadTime += r.downloadTime
}

func uniqStrings(ss []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range ss {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func uniqFormats(fs []docs.Format) []docs.Format {
	seen := map[docs.Format]bool{}
	var out []docs.Format
	for _, f := range fs {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (m *metrics) print(w io.Writer, engine, compareEngine string) {
	pct := func(a, b int) string {
		if b == 0 {
			return "—"
		}
		return fmt.Sprintf("%d/%d (%.0f%%)", a, b, 100*float64(a)/float64(b))
	}
	avg := func(d time.Duration, n int) string {
		if n == 0 {
			return "—"
		}
		return (d / time.Duration(n)).Round(100 * time.Millisecond).String()
	}
	fmt.Fprintf(w, "\n== Итоги проверки документов: %d сделок (IPEYE: %d, ключи/домофон: %d); OCR ЕГРН: %s ==\n", m.n, m.ipeye, m.keys, engine)
	tw := newTable(w)
	fmt.Fprintf(tw, "Паспорт распознан (ФИО найдено)\t%s\n", m.passportRecognized)
	fmt.Fprintf(tw, "  из них ФИО подтверждено MRZ\t%s\n", m.mrzConfirms)
	fmt.Fprintf(tw, "ФИО паспорт ↔ контакт: совпадает (в т. ч. частично)\t%s\n", m.contactMatch)
	fmt.Fprintf(tw, "  полностью (Ф+И+О)\t%s\n", m.contactFull)
	fmt.Fprintf(tw, "ЕГРН: правообладатели извлечены\t%s\n", m.ownersFound)
	fmt.Fprintf(tw, "  ФИО правообладателя скрыто\t%d\n", m.ownersHidden)
	fmt.Fprintf(tw, "ФИО паспорт ↔ правообладатель ЕГРН: совпадает\t%s\n", m.ownerMatch)
	fmt.Fprintf(tw, "ЕГРН: адрес объекта (с домом) извлечён\t%s\n", m.addressFound)
	fmt.Fprintf(tw, "  с номером квартиры\t%s\n", m.addressFlat)
	fmt.Fprintf(tw, "Адрес ЕГРН ↔ заявка (ключи/домофон): совпадает\t%s\n", m.addressMatch)
	fmt.Fprintf(tw, "PASS\t%s\n", pct(m.pass, m.n))
	fmt.Fprintf(tw, "REVIEW\t%s\n", pct(m.n-m.pass, m.n))
	for _, k := range []string{"IPEYE", "ключи/домофон"} {
		if r := m.byKind[k]; r != nil {
			fmt.Fprintf(tw, "  PASS среди %s\t%s\n", k, r)
		}
	}
	fmt.Fprintf(tw, "Сделок с техническими ошибками\t%d\n", m.errors)
	fmt.Fprintf(tw, "Запасной OCR: файлов (сделок)\t%d (%d)\n", m.fallbackFiles, m.fallbackDeals)
	fmt.Fprintf(tw, "PDF с текстом, дополнительно распознанных OCR\t%d\n", m.pdfOCRFiles)
	fmt.Fprintf(tw, "Среднее время на заявку\t%s (паспорт %s, ЕГРН %s; из них скачивание %s)\n",
		avg(m.total, m.n), avg(m.passportTime, m.n), avg(m.egrnTime, m.n), avg(m.downloadTime, m.n))
	tw.Flush()

	if len(m.addrProblems) > 0 {
		fmt.Fprintln(w, "\nСверка адреса по компонентам (сделки ключи/домофон):")
		var ks []string
		for k := range m.addrProblems {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		tw = newTable(w)
		for _, k := range ks {
			fmt.Fprintf(tw, "  %s\t%d\n", k, m.addrProblems[k])
		}
		tw.Flush()
	}

	fmt.Fprintln(w, "\nПричины REVIEW (заявка может иметь несколько):")
	type kv struct {
		k string
		v int
	}
	var rs []kv
	for k, v := range m.reasons {
		rs = append(rs, kv{k, v})
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].v > rs[j].v || rs[i].v == rs[j].v && rs[i].k < rs[j].k })
	tw = newTable(w)
	for _, r := range rs {
		fmt.Fprintf(tw, "  %s\t%d\n", r.k, r.v)
	}
	if len(rs) == 0 {
		fmt.Fprintln(tw, "  —")
	}
	tw.Flush()

	fmt.Fprintln(w, "\nПо формату выписки ЕГРН:")
	tw = newTable(w)
	fmt.Fprintln(tw, "  источник\tсделок\tправообл. извлечены\tпаспорт↔ЕГРН\tадрес извлечён\tPASS\tсреднее время")
	for _, src := range []docs.SourceKind{docs.SourcePDFText, docs.SourcePDFScan, docs.SourcePhoto, docs.SourceNone} {
		g := m.byEGRNSource[src]
		if g == nil {
			continue
		}
		fmt.Fprintf(tw, "  %s\t%d\t%s\t%s\t%s\t%s\t%s\n", sourceLabel(src), g.deals, g.ownersFound, g.ownerMatch, g.addressFound, pct(g.pass, g.deals), avg(g.time, g.deals))
	}
	tw.Flush()

	// Коды причин по типу файла ЕГРН: доля — от числа сделок с этим типом.
	sources := []docs.SourceKind{docs.SourcePDFText, docs.SourcePDFScan, docs.SourcePhoto, docs.SourceNone}
	fmt.Fprintln(w, "\nКоды причин по типу файла ЕГРН (доля от сделок этого типа):")
	tw = newTable(w)
	fmt.Fprint(tw, "  код")
	for _, src := range sources {
		n := 0
		if g := m.byEGRNSource[src]; g != nil {
			n = g.deals
		}
		fmt.Fprintf(tw, "\t%s (%d)", sourceLabel(src), n)
	}
	fmt.Fprintln(tw, "\tвсего")
	var codes []string
	for c := range m.codesBySource {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	for _, c := range codes {
		fmt.Fprintf(tw, "  %s", c)
		total := 0
		for _, src := range sources {
			n, deals := m.codesBySource[c][src], 0
			if g := m.byEGRNSource[src]; g != nil {
				deals = g.deals
			}
			total += n
			if n == 0 {
				fmt.Fprint(tw, "\t·")
			} else {
				fmt.Fprintf(tw, "\t%s", pct(n, deals))
			}
		}
		fmt.Fprintf(tw, "\t%d\n", total)
	}
	tw.Flush()

	if len(m.kinds) > 0 {
		fmt.Fprintln(w, "\nВид документа в поле ЕГРН (по файлам):")
		var ks []string
		for k := range m.kinds {
			ks = append(ks, string(k))
		}
		sort.Strings(ks)
		tw = newTable(w)
		for _, k := range ks {
			fmt.Fprintf(tw, "  %s\t%s\t%d\n", k, docs.DocKind(k).Label(), m.kinds[docs.DocKind(k)])
		}
		tw.Flush()
	}

	fmt.Fprintln(w, "\nПо формату файла паспорта (распознан):")
	tw = newTable(w)
	var keys []string
	for k := range m.byPassportFormat {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(tw, "  %s\t%s\n", k, m.byPassportFormat[k])
	}
	tw.Flush()

	if len(m.docTypes) > 0 {
		fmt.Fprintln(w, "\nНераспознанные паспорта — что нашёл RussianDocsOCR на файлах:")
		var ks []string
		for k := range m.docTypes {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		tw = newTable(w)
		for _, k := range ks {
			fmt.Fprintf(tw, "  %s\t%d\n", k, m.docTypes[k])
		}
		tw.Flush()
	}

	if compareEngine != "" {
		fmt.Fprintf(w, "\nСравнение OCR на фото/сканах ЕГРН: %s против %s\n", engine, compareEngine)
		tw = newTable(w)
		fmt.Fprintf(tw, "  источник\tсделок\tправообл. %s / %s\tпаспорт↔ЕГРН %s / %s\tадрес %s / %s\tвремя OCR %s / %s\tвердикты совпали\n",
			engine, compareEngine, engine, compareEngine, engine, compareEngine, engine, compareEngine)
		for _, src := range []docs.SourceKind{docs.SourcePDFScan, docs.SourcePhoto} {
			g := m.byEGRNSource[src]
			if g == nil || g.compareDeals == 0 {
				continue
			}
			fmt.Fprintf(tw, "  %s\t%d\t%s / %s\t%s / %s\t%s / %s\t%s / %s\t%s\n", sourceLabel(src), g.compareDeals,
				g.ownersFound, g.compareOwners, g.ownerMatch, g.compareMatch, g.addressFound, g.compareAddr,
				avg(g.primaryOCRTime, g.compareDeals), avg(g.compareTime, g.compareDeals), g.compareAgreement)
		}
		tw.Flush()
	}
}

func sourceLabel(s docs.SourceKind) string {
	switch s {
	case docs.SourcePDFText:
		return "PDF с текстом"
	case docs.SourcePDFScan:
		return "PDF-скан (OCR)"
	case docs.SourcePhoto:
		return "фото/картинка (OCR)"
	}
	return "прочее (текст не получен)"
}

func joinKinds(ks []docs.DocKind) string {
	var s []string
	for _, k := range ks {
		s = append(s, string(k))
	}
	return strings.Join(s, ",")
}

// prefetch скачивает в кэш файлы паспорта и ЕГРН сделок (workers потоков,
// с конца списка — навстречу последовательной проверке). Возвращает число
// скачанных файлов и ошибок.
func (ev *evaluator) prefetch(ctx context.Context, cs []candidate, workers int) (int, int) {
	var refs []bitrix.FileRef
	for i := len(cs) - 1; i >= 0; i-- {
		for _, ref := range append(append([]bitrix.FileRef(nil), cs[i].passport...), cs[i].egrn...) {
			if _, ok := ev.cache.GetFile(ref); !ok {
				refs = append(refs, ref)
			}
		}
	}
	jobs := make(chan bitrix.FileRef)
	var mu sync.Mutex
	done, failed := 0, 0
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ref := range jobs {
				if _, ok := ev.cache.GetFile(ref); ok {
					continue // успел скачать параллельный процесс
				}
				var spent time.Duration
				data, err := ev.download(ctx, ref, &spent)
				clear(data)
				mu.Lock()
				if err != nil {
					failed++
					ev.a.log.Warn("prefetch: файл не скачан", "file", ref.String(), "err", err.Error())
				} else {
					done++
				}
				ev.a.log.Info("prefetch", "скачано", done, "ошибок", failed, "всего", len(refs))
				mu.Unlock()
			}
		}()
	}
	for _, ref := range refs {
		if ctx.Err() != nil {
			break
		}
		jobs <- ref
	}
	close(jobs)
	wg.Wait()
	return done, failed
}
