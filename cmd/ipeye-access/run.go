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
		once     bool
		stages   stringsFlag
		limit    int
		dbPath   string
		httpAddr string
	)
	common.register(fs)
	fs.BoolVar(&shadow, "shadow", false, "теневой режим: ничего не менять, только логировать (перекрывает service.mode)")
	fs.BoolVar(&once, "once", false, "обработать текущую очередь и выйти")
	fs.Var(&stages, "stage", "исходная стадия (можно несколько раз; по умолчанию service.source_stage)")
	fs.IntVar(&limit, "limit", 0, "сколько заявок обработать за цикл (0 — все)")
	fs.StringVar(&dbPath, "db", "", "база состояния (по умолчанию service.db_path)")
	fs.StringVar(&httpAddr, "http", "", "адрес /healthz и /metrics (по умолчанию service.http_addr; \"off\" — не поднимать)")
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
	if err != nil {
		return err
	}
	sc := cfg.Service
	mode := sc.Mode
	if shadow {
		mode = config.ModeShadow
	}
	if mode == config.ModeLive {
		return errors.New("режим live ещё не реализован: запись в CRM не включена " +
			"(whitelist Битрикс24 — только чтение). Запустите с --shadow или service.mode: shadow")
	}
	// IPEYE читается и в теневом режиме: по нему решается, повторная ли заявка.
	if err := cfg.RequireIPEYE(); err != nil {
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
	a, err := newApp(cfg, logger)
	if err != nil {
		return err
	}
	ipc, err := newIPEYE(cfg, logger, mode == config.ModeLive)
	if err != nil {
		return err
	}
	log := logger.With("mode", mode)

	// Справочники портала.
	stageList, err := a.client.ListStages(ctx, sc.CategoryID)
	if err != nil {
		return err
	}
	fields, err := a.client.DealFields(ctx)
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
	crm := actions.ShadowCRM{Log: log}
	var users actions.UserAdmin = actions.ShadowUsers{Log: log}
	if mode == config.ModeLive {
		users = ipc
	}
	todo := actions.TodoProvisioner{
		CRM: crm, Users: users, Templates: tmpl, Deadline: cfg.IPEYE.TodoDeadline, MaskLogin: mode != config.ModeLive,
	}
	var provisioner actions.Provisioner = todo
	if cfg.IPEYE.CreateVia == config.CreateViaLK {
		// Веб-ЛК: в теневом режиме — только лог, клиент не создаётся.
		lkp := actions.LKProvisioner{Fallback: todo, NewPassword: password.Generate, Shadow: mode != config.ModeLive, Log: log}
		if mode == config.ModeLive {
			lkc, err := newLK(cfg, logger, true)
			if err != nil {
				return err
			}
			lkp.LK = lkc
		}
		provisioner = lkp
	}

	forms := make([]service.Form, 0, len(sc.Forms))
	for _, f := range sc.Forms {
		forms = append(forms, service.Form{ID: f.ID, Title: requests.NewTitleMatcher(f.TitleContains),
			ServiceName: f.ServiceName, PassStage: f.PassStage,
			ArchiveNotice: strings.TrimSpace(f.ArchiveNotice), RequireAccount: f.AccountRequired()})
	}
	eng, err := service.New(service.Options{
		Mode:                  mode,
		CategoryID:            sc.CategoryID,
		SourceStages:          stages,
		Forms:                 forms,
		ReviewStage:           sc.ReviewStage,
		DocumentsStage:        sc.DocumentsStage,
		ResidentReasons:       sc.ReasonGroups.Resident,
		ResidentEmailInterval: sc.ResidentEmailInterval,
		TodoDeadline:          cfg.IPEYE.TodoDeadline,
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
		UserCheckInterval: cfg.IPEYE.UserCheckInterval,
		RemindAfter:       cfg.IPEYE.RemindAfter,
		RemindEvery:       cfg.IPEYE.RemindEvery,
	}, service.Deps{
		Portal:      a.client,
		Lookup:      lk,
		Proc:        proc,
		OCR:         ocr,
		Store:       st,
		Houses:      func() (*houses.Directory, error) { return houses.Load(sc.HousesFile) },
		IPEYE:       ipc,
		Provisioner: provisioner,
		CRM:         crm,
		Templates:   tmpl,
		Log:         logger,
		NewPassword: password.Generate,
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
	log.Info("сервис запущен", "category", sc.CategoryID, "stages", []string(stages), "forms", formIDs,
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
