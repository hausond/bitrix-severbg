package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ipeye-access/internal/actions"
	"ipeye-access/internal/config"
	"ipeye-access/internal/docs"
	"ipeye-access/internal/houses"
	"ipeye-access/internal/messages"
	"ipeye-access/internal/password"
	"ipeye-access/internal/requests"
	"ipeye-access/internal/service"
	"ipeye-access/internal/store"
)

// Персональные данные: в логах — только ID сделок, статусы, коды причин и
// маскированные значения; в базе — ничего из ПДн.

func runService(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common   commonFlags
		shadow   bool
		liveTest bool
		once     bool
		stages   stringsFlag
		dealIDs  dealsFlag
		limit    int
		dbPath   string
		httpAddr string
		ocrCache bool
		cacheDir string
		source   string
		ipeyeSrc string
		logFile  string
	)
	common.register(fs)
	fs.BoolVar(&shadow, "shadow", false, "теневой режим: ничего не менять, только логировать (перекрывает service.mode)")
	fs.BoolVar(&liveTest, "live-test", false, "шаг 8: живой режим только для тестовых сделок из test_objects (нужны --deal и --once)")
	fs.BoolVar(&once, "once", false, "обработать текущую очередь и выйти")
	fs.Var(&stages, "stage", "исходная стадия (можно несколько раз; по умолчанию service.source_stage)")
	fs.Var(&dealIDs, "deal", "обработать только эту сделку (можно несколько раз)")
	fs.IntVar(&limit, "limit", 0, "сколько заявок обработать за цикл (0 — все)")
	fs.StringVar(&dbPath, "db", "", "база состояния (по умолчанию service.db_path)")
	fs.StringVar(&httpAddr, "http", "", "адрес /healthz и /metrics (по умолчанию service.http_addr; \"off\" — не поднимать)")
	fs.BoolVar(&ocrCache, "ocr-cache", false, "кэш скачанных файлов, контактов и результатов распознавания (как у evaluate --ocr-cache; ПДн, только для теневых прогонов по архиву)")
	fs.StringVar(&cacheDir, "cache-dir", filepath.Join("out", "cache"), "каталог кэша для --ocr-cache (общий с evaluate)")
	fs.StringVar(&source, "bitrix", "", "источник данных Битрикс24: direct | gateway (по умолчанию bitrix.mode)")
	fs.StringVar(&ipeyeSrc, "ipeye", "", "источник ЛК IPEYE: direct | gateway (по умолчанию ipeye.mode)")
	fs.StringVar(&logFile, "log-file", "", "файл лога этого прогона (по умолчанию service.log_file)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "ipeye-access run — рабочий цикл: новые IPEYE-заявки → проверка документов → решение → действия")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if limit < 0 {
		fmt.Fprintln(stderr, "--limit не может быть отрицательным")
		return errUsage
	}
	if common.category.set {
		fmt.Fprintln(stderr, "run: воронка задаётся в конфиге (service.category_id), --category не поддерживается")
		return errUsage
	}

	cfg, err := loadConfig(fs, &common)
	if source != "" && (errors.Is(err, config.ErrNoWebhook) || errors.Is(err, config.ErrNoGateway)) {
		err = nil // секреты проверяются ниже — для источника из флага
	}
	if err != nil {
		return err
	}
	if source != "" {
		cfg.Bitrix.Mode = source
	}
	if err := cfg.RequireBitrix(cfg.Bitrix.Mode); err != nil {
		return err
	}
	if logFile != "" {
		cfg.Service.LogFile = logFile
	}
	sc := cfg.Service
	mode := sc.Mode
	if shadow {
		mode = config.ModeShadow
	}
	switch {
	case liveTest && (shadow || !once || len(dealIDs) == 0):
		fmt.Fprintln(stderr, "--live-test: нужны --once и --deal N (по одной сделке), без --shadow")
		return errUsage
	case ocrCache && (liveTest || mode == config.ModeLive):
		// Контакты и файлы из кэша могут устареть: в живых действиях им не место.
		fmt.Fprintln(stderr, "--ocr-cache: только для теневого режима (--shadow)")
		return errUsage
	case liveTest:
		mode = config.ModeLive
	case mode == config.ModeLive:
		return errors.New("режим live для всех сделок не включён: на шаге 8 живой режим — только " +
			"run --live-test --once --deal N для тестовых сделок. Запустите с --shadow или service.mode: shadow")
	}
	// IPEYE читается и в теневом режиме: по нему решается, повторная ли заявка.
	if ipeyeSrc != "" {
		cfg.IPEYE.Mode = ipeyeSrc
	}
	if err := cfg.RequireIPEYEMode(cfg.IPEYE.Mode); err != nil {
		return err
	}
	if dbPath == "" {
		dbPath = sc.DBPath
	}
	if httpAddr == "" && !once {
		httpAddr = sc.HTTPAddr
	}
	if httpAddr == "off" {
		httpAddr = ""
	}
	if httpAddr != "" {
		if err := checkLocalAddr(httpAddr); err != nil {
			return err
		}
	}
	if len(stages) == 0 {
		stages = stringsFlag{sc.SourceStage}
	}

	// Логи: JSON в консоль и в файл.
	logger, closeLog, err := newServiceLogger(cfg.Log.Level, sc.LogFile, stderr)
	if err != nil {
		return err
	}
	defer closeLog()
	src, err := newBitrixSource(cfg, logger)
	if err != nil {
		return err
	}
	ips, err := newIPEYESource(cfg, logger)
	if err != nil {
		return err
	}
	log := logger.With("mode", mode)

	// Справочники портала.
	stageList, err := src.catalog.ListStages(ctx, sc.CategoryID)
	if err != nil {
		return err
	}
	fields, err := src.catalog.DealFields(ctx)
	if err != nil {
		return err
	}
	lk := requests.NewLookup(fields, stageList)
	check := append(append([]string{}, stages...), sc.ReviewStage, sc.DocumentsStage)
	for _, f := range sc.Forms {
		check = append(check, f.PassStage)
	}
	for _, s := range check {
		if _, ok := lk.Stages[s]; !ok {
			return fmt.Errorf("стадии %s нет в воронке %d (список — в выводе discover --category %d)", s, sc.CategoryID, sc.CategoryID)
		}
	}
	dc := cfg.Documents
	for _, code := range append(append([]string{dc.PassportField, dc.EGRNField, sc.AccountField, sc.LoginField}, dc.StreetFields...), dc.DistrictFields...) {
		if _, ok := lk.Fields[code]; !ok {
			log.Warn("поля нет в crm.item.fields — проверьте коды в конфиге", "field", code)
		}
	}

	// Распознавание: только локальный ocrsvc.
	ocr, err := docs.NewOCRService(dc.OCRURL, dc.EGRNEngine, dc.OCRTimeout)
	if err != nil {
		return err
	}
	if dc.EGRNEngine != "tesseract" {
		return errors.New("run: пока поддерживается только documents.egrn_engine: tesseract")
	}
	proc := &docs.Processor{
		Passport: ocr.WithPassportMaxSide(dc.PassportMaxSide),
		PDF:      ocr,
		OCR:      ocr.WithPrep(dc.OCRPrep).WithLayout(dc.OCRLayout).WithMaxSide(dc.TesseractMaxSide),
	}
	if dc.EGRNFallbackEngine == "paddle" {
		// Запасной OCR — второй экземпляр ocrsvc; если он не отвечает, проверка
		// заявки завершится ошибкой OCR и будет повторена (как при сбое основного).
		paddle, err := docs.NewOCRService(dc.PaddleURL, "paddle", dc.OCRTimeout)
		if err != nil {
			return err
		}
		proc.Fallback = paddle.WithMaxSide(dc.PaddleMaxSide)
	}
	// Кэш (только теневой прогон): файлы, контакты и распознавание — как у evaluate.
	portal := src.portal
	if ocrCache {
		cache, err := openRunCache(cacheDir)
		if err != nil {
			return err
		}
		wrapProcessor(proc, ocr, cache, "passport"+maxSideSuffix(dc.PassportMaxSide))
		portal = cachedPortal{Portal: src.portal, cache: cache}
		log.Info("кэш распознавания включён: файлы, контакты и тексты берутся из кэша", "dir", cacheDir)
	}

	tmpl, err := messages.Load(sc.TemplatesDir)
	if err != nil {
		return err
	}
	if err := service.ValidateReasonGroups(sc.ReasonGroups.Resident, sc.ReasonGroups.Internal, tmpl); err != nil {
		return err
	}
	if _, err := houses.Load(sc.HousesFile); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("нет справочника домов %s: создайте заготовку командой houses-scan", sc.HousesFile)
		}
		return err
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	// Изменения: в теневом режиме — только лог (CRM, пароль IPEYE); дело
	// сотруднику — через CRM, логин в тексте дела маскирован (текст попадает в лог).
	shadowCRM := actions.ShadowCRM{Log: log}
	shadowProv := newProvisioner(cfg, tmpl, log, shadowCRM, actions.ShadowUsers{Log: log}, nil)
	crm, provisioner := actions.CRMWriter(shadowCRM), shadowProv
	var liveDeals map[int64]bool
	if mode == config.ModeLive {
		lw, err := liveWriters(ctx, liveParams{cfg: cfg, writer: src.writer, st: st, ipeye: ips, tmpl: tmpl, log: log, logger: logger, deals: dealIDs})
		if err != nil {
			return err
		}
		crm, provisioner, liveDeals = lw.crm, lw.prov, lw.deals
	}

	forms := serviceForms(sc)
	eng, err := service.New(service.Options{
		Mode:                    mode,
		CategoryID:              sc.CategoryID,
		SourceStages:            stages,
		Forms:                   forms,
		ReviewStage:             sc.ReviewStage,
		DocumentsStage:          sc.DocumentsStage,
		ResidentReasons:         sc.ReasonGroups.Resident,
		ResidentEmailInterval:   sc.ResidentEmailInterval,
		UnsupportedEmailDomains: sc.UnsupportedEmailDomains,
		TodoDeadline:            cfg.IPEYE.TodoDeadline,
		Fields: service.Fields{
			Passport: dc.PassportField, EGRN: dc.EGRNField, City: dc.CityField, Streets: dc.StreetFields,
			Districts: dc.DistrictFields, DistrictCities: dc.DistrictCities,
			House: dc.HouseField, Flat: dc.FlatField, Account: sc.AccountField, Login: sc.LoginField,
		},
		MaxFileBytes: int64(dc.MaxFileMB) << 20,
		Check: docs.CheckConfig{
			NameMaxDistance:     dc.NameMaxDistance,
			AddressMaxDistance:  dc.AddressMaxDistance,
			RequireContactMatch: dc.RequireContactMatch,
		},
		FallbackAll:       dc.EGRNFallbackMode == "all",
		MaxAttempts:       sc.MaxAttempts,
		RetryBase:         sc.RetryBaseDelay,
		RetryMax:          sc.RetryMaxDelay,
		ActionTimeout:     sc.ActionTimeout,
		Limit:             limit,
		OnlyDeals:         dealIDs.set(),
		LiveDeals:         liveDeals,
		UserCheckInterval: cfg.IPEYE.UserCheckInterval,
		RemindAfter:       cfg.IPEYE.RemindAfter,
		RemindEvery:       cfg.IPEYE.RemindEvery,
	}, service.Deps{
		Portal:            portal,
		Lookup:            lk,
		Proc:              proc,
		OCR:               ocr,
		Store:             st,
		Houses:            func() (*houses.Directory, error) { return houses.Load(sc.HousesFile) },
		IPEYE:             ips.reader,
		Provisioner:       provisioner,
		CRM:               crm,
		ShadowProvisioner: shadowProv,
		ShadowCRM:         shadowCRM,
		Templates:         tmpl,
		Log:               logger,
		NewPassword:       password.Generate,
	})
	if err != nil {
		return err
	}

	if httpAddr != "" {
		srv := &http.Server{Addr: httpAddr, Handler: eng.HTTPHandler(sc.PollInterval), ReadHeaderTimeout: 5 * time.Second}
		ln, err := net.Listen("tcp", httpAddr)
		if err != nil {
			return fmt.Errorf("HTTP %s: %w", httpAddr, err)
		}
		go func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("HTTP-сервер остановлен", "err", err.Error())
			}
		}()
		defer func() {
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			srv.Shutdown(sctx)
		}()
		log.Info("HTTP: /healthz и /metrics", "addr", httpAddr)
	}

	formIDs := make([]string, 0, len(forms))
	for _, f := range forms {
		formIDs = append(formIDs, f.ID+"→"+f.PassStage)
	}
	log.Info("сервис запущен", "bitrix", src.mode, "ipeye", ips.mode, "category", sc.CategoryID, "stages", []string(stages), "forms", formIDs,
		"review_stage", sc.ReviewStage, "documents_stage", sc.DocumentsStage, "resident_reasons", sc.ReasonGroups.Resident,
		"interval", sc.PollInterval.String(), "once", once, "limit", limit, "db", dbPath, "houses", sc.HousesFile)

	for {
		started := time.Now()
		sum, err := eng.Cycle(ctx)
		if ctx.Err() != nil {
			log.Info("остановка по сигналу")
			return nil
		}
		if err != nil {
			log.Error("цикл не выполнен", "err", err.Error())
			if once {
				return err
			}
		} else {
			level := slog.LevelDebug
			if sum.Processed > 0 || once {
				level = slog.LevelInfo
			}
			log.Log(ctx, level, "цикл завершён", "candidates", sum.Candidates, "processed", sum.Processed,
				"already_done", sum.AlreadyDone, "deferred", sum.Deferred, "waiting_ocr", sum.WaitingOCR, "waiting_user", sum.WaitingUser,
				"waiting_documents", sum.WaitingDocs, "reopened", sum.Reopened,
				"done", sum.ByStatus[store.StatusDone], "failed", sum.ByStatus[store.StatusFailed],
				"ms", time.Since(started).Milliseconds())
		}
		if once {
			fmt.Fprintf(stdout, "Обработано заявок: %d (найдено %d, уже обработаны раньше %d, ждут повтора %d, ждут OCR %d, ждут псевдопользователя IPEYE %d)\n",
				sum.Processed, sum.Candidates, sum.AlreadyDone, sum.Deferred, sum.WaitingOCR, sum.WaitingUser)
			fmt.Fprintf(stdout, "Ждут документы от жильца: %d, новых попыток (сделку вернули после письма): %d\n",
				sum.WaitingDocs, sum.Reopened)
			fmt.Fprintf(stdout, "Отчёт по базе: ipeye-access report --db %s\n", dbPath)
			return nil
		}
		select {
		case <-ctx.Done():
			log.Info("остановка по сигналу")
			return nil
		case <-time.After(sc.PollInterval):
		}
	}
}

// checkLocalAddr — HTTP только на localhost: метрики не должны торчать наружу.
func checkLocalAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("адрес HTTP %q: %w", addr, err)
	}
	switch host {
	case "127.0.0.1", "localhost", "::1":
		return nil
	}
	return fmt.Errorf("адрес HTTP %q: разрешён только localhost (127.0.0.1)", addr)
}

// newServiceLogger — slog JSON в консоль и (если задан) в файл.
func newServiceLogger(level, file string, console io.Writer) (*slog.Logger, func(), error) {
	l, err := parseLevel(level)
	if err != nil {
		return nil, nil, err
	}
	w, closeFn := console, func() {}
	if file != "" {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return nil, nil, err
		}
		f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, nil, err
		}
		w, closeFn = io.MultiWriter(console, f), func() { f.Close() }
	}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: l})), closeFn, nil
}

// dealsFlag — повторяемый флаг с ID сделок.
type dealsFlag []int64

func (f *dealsFlag) String() string {
	parts := make([]string, len(*f))
	for i, id := range *f {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ",")
}

func (f *dealsFlag) Set(s string) error {
	id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || id <= 0 {
		return errors.New("ожидается положительный ID сделки")
	}
	*f = append(*f, id)
	return nil
}

func (f dealsFlag) set() map[int64]bool {
	if len(f) == 0 {
		return nil
	}
	m := make(map[int64]bool, len(f))
	for _, id := range f {
		m[id] = true
	}
	return m
}
