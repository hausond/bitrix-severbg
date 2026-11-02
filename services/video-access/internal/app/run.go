package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"time"

	"bitrix-auto/libs/go/deployrole"
	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/doccache"
	"bitrix-auto/services/video-access/internal/domain/actions"
	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/password"
	"bitrix-auto/services/video-access/internal/domain/requests"
	"bitrix-auto/services/video-access/internal/domain/workflow"
	"bitrix-auto/services/video-access/internal/httpapi"
	"bitrix-auto/services/video-access/internal/httpapi/gen"
	"bitrix-auto/services/video-access/internal/store"
)

// Персональные данные: в логах — только ID сделок, статусы, коды причин и
// маскированные значения; в базе — ничего из ПДн.

// Run — рабочий цикл video-access: новые заявки → проверка документов → решение
// → действия; args — флаги командной строки.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("video-access", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common   CommonFlags
		shadow   bool
		liveTest bool
		once     bool
		stages   StringsFlag
		dealIDs  DealsFlag
		limit    int
		dbPath   string
		httpAddr string
		ocrCache bool
		cacheDir string
		logFile  string
	)
	common.Register(fs)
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
	fs.StringVar(&logFile, "log-file", "", "файл лога этого прогона (по умолчанию service.log_file)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "video-access — рабочий цикл: новые IPEYE-заявки → проверка документов → решение → действия")
		fs.PrintDefaults()
	}
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if limit < 0 {
		fmt.Fprintln(stderr, "--limit не может быть отрицательным")
		return ErrUsage
	}

	cfg, err := common.Load(fs)
	if err != nil {
		return err
	}
	// Портал, ЛК IPEYE (по нему и в тени решается, повторная ли заявка) и распознавание.
	for _, require := range []func() error{cfg.RequireBitrix, cfg.RequireIPEYE, cfg.RequireDocuments} {
		if err := require(); err != nil {
			return err
		}
	}
	if logFile != "" {
		cfg.Service.LogFile = logFile
	}
	sc := cfg.Service
	// Роль машины — файл вне репозитория: на dev боевой режим по всем сделкам запрещён.
	role := deployrole.Load(os.Getenv)
	mode := sc.Mode
	if shadow {
		mode = config.ModeShadow
	}
	switch {
	case liveTest && (shadow || !once || len(dealIDs) == 0):
		fmt.Fprintln(stderr, "--live-test: нужны --once и --deal N (по одной сделке), без --shadow")
		return ErrUsage
	case ocrCache && (liveTest || mode == config.ModeLive):
		// Контакты и файлы из кэша могут устареть: в живых действиях им не место.
		fmt.Fprintln(stderr, "--ocr-cache: только для теневого режима (--shadow)")
		return ErrUsage
	case liveTest:
		// Боевой режим только для тестовых сделок — разрешён на любой машине.
		mode = config.ModeLive
	case mode == config.ModeLive:
		if err := checkLiveAll(role.Role); err != nil {
			return err
		}
		return errors.New("режим live для всех сделок ещё не реализован: живой режим — только " +
			"--live-test --once --deal N для тестовых сделок. Запустите с --shadow или service.mode: shadow")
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
		if _, _, err := net.SplitHostPort(httpAddr); err != nil {
			return fmt.Errorf("адрес HTTP %q: ожидается хост:порт", httpAddr)
		}
	}
	if len(stages) == 0 {
		stages = StringsFlag{sc.SourceStage}
	}

	// Логи: JSON в консоль и в файл.
	logger, closeLog, err := NewServiceLogger(cfg.Log.Level, sc.LogFile, stderr)
	if err != nil {
		return err
	}
	defer closeLog()
	src, err := NewBitrixGateway(cfg, logger)
	if err != nil {
		return err
	}
	ips, err := NewIPEYEGateway(cfg, logger)
	if err != nil {
		return err
	}
	log := logger.With("mode", mode)
	if role.Warning != "" {
		log.Warn(role.Warning, "deploy_role", string(role.Role), "deploy_role_file", role.Path)
	}

	// Справочники портала.
	var catalog bitrixCatalog = src
	stageList, err := catalog.ListStages(ctx, sc.CategoryID)
	if err != nil {
		return err
	}
	fields, err := catalog.DealFields(ctx)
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

	// Распознавание — сервис documents.
	ocrs, err := newOCRSource(cfg)
	if err != nil {
		return err
	}
	proc := ocrs.proc
	// Кэш (только теневой прогон): файлы, контакты и распознавание — как у evaluate.
	var portal workflow.Portal = src
	if ocrCache {
		cache, err := openRunCache(cacheDir)
		if err != nil {
			return err
		}
		wrapProcessor(proc, ocrs.pdf, cache, "passport"+doccache.MaxSideSuffix(dc.PassportMaxSide))
		portal = cachedPortal{Portal: src, cache: cache}
		log.Info("кэш распознавания включён: файлы, контакты и тексты берутся из кэша", "dir", cacheDir)
	}

	tmpl, err := config.LoadTemplates(sc.TemplatesDir)
	if err != nil {
		return err
	}
	if err := workflow.ValidateReasonGroups(sc.ReasonGroups.Resident, sc.ReasonGroups.Internal, tmpl); err != nil {
		return err
	}
	if _, err := config.LoadHouses(sc.HousesFile); err != nil {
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
		lw, err := liveWriters(ctx, liveParams{cfg: cfg, writer: src, st: st, ipeye: ips, tmpl: tmpl, log: log, logger: logger, deals: dealIDs})
		if err != nil {
			return err
		}
		crm, provisioner, liveDeals = lw.crm, lw.prov, lw.deals
	}

	forms := ServiceForms(sc)
	eng, err := workflow.New(workflow.Options{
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
		Fields: workflow.Fields{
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
		OnlyDeals:         dealIDs.IDs(),
		LiveDeals:         liveDeals,
		UserCheckInterval: cfg.IPEYE.UserCheckInterval,
		RemindAfter:       cfg.IPEYE.RemindAfter,
		RemindEvery:       cfg.IPEYE.RemindEvery,
	}, workflow.Deps{
		Portal:            portal,
		Lookup:            lk,
		Proc:              proc,
		OCR:               ocrs.health,
		Store:             st,
		Houses:            func() (*houses.Directory, error) { return config.LoadHouses(sc.HousesFile) },
		IPEYE:             ips,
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

	sched := newScheduler()
	if httpAddr != "" {
		stop, err := startHTTP(ctx, httpParams{addr: httpAddr, engine: eng, st: st, sched: sched, mode: mode,
			role: role.Role, log: log, deps: []httpapi.Dependency{
				{Name: gen.BitrixGateway, Ready: src.Ready},
				{Name: gen.IpeyeGateway, Ready: ips.Ready},
				{Name: gen.Documents, Ready: func(ctx context.Context) error { _, err := ocrs.health.Health(ctx); return err }},
			}})
		if err != nil {
			return err
		}
		defer stop()
	}

	formIDs := make([]string, 0, len(forms))
	for _, f := range forms {
		formIDs = append(formIDs, f.ID+"→"+f.PassStage)
	}
	log.Info("сервис запущен", "category", sc.CategoryID, "stages", []string(stages), "forms", formIDs,
		"review_stage", sc.ReviewStage, "documents_stage", sc.DocumentsStage, "resident_reasons", sc.ReasonGroups.Resident,
		"interval", sc.PollInterval.String(), "once", once, "limit", limit, "db", dbPath, "houses", sc.HousesFile,
		"deploy_role", string(role.Role))

	for {
		started := time.Now()
		sched.begin(started)
		sum, err := eng.Cycle(ctx)
		sched.finish(time.Now(), sum.Processed, err)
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
				"done", sum.ByStatus[requests.StatusDone], "failed", sum.ByStatus[requests.StatusFailed],
				"ms", time.Since(started).Milliseconds())
		}
		if once {
			fmt.Fprintf(stdout, "Обработано заявок: %d (найдено %d, уже обработаны раньше %d, ждут повтора %d, ждут OCR %d, ждут псевдопользователя IPEYE %d)\n",
				sum.Processed, sum.Candidates, sum.AlreadyDone, sum.Deferred, sum.WaitingOCR, sum.WaitingUser)
			fmt.Fprintf(stdout, "Ждут документы от жильца: %d, новых попыток (сделку вернули после письма): %d\n",
				sum.WaitingDocs, sum.Reopened)
			fmt.Fprintf(stdout, "Отчёт по базе: video-access-tools report --db %s\n", dbPath)
			return nil
		}
		select {
		case <-ctx.Done():
			log.Info("остановка по сигналу")
			return nil
		case <-time.After(sc.PollInterval):
		case <-sched.Wake():
			log.Info("внеочередной цикл по запросу API")
		}
	}
}
