package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"ipeye-access/internal/config"
	"ipeye-access/internal/decisions"
	"ipeye-access/internal/store"
)

// errDecisionsDiffer — выгрузки решений отличаются (код выхода 1, текст уже выведен).
var errDecisionsDiffer = errors.New("выгрузки решений отличаются")

const decisionsUsage = `ipeye-access decisions — эталон решений по заявкам (шаг 10.0a)

  ipeye-access decisions export --db <база> --out <файл.csv> [--ocr legacy|documents] [общие флаги]
      строка на сделку без ПДн; рядом — <файл>.meta.json
  ipeye-access decisions diff <A.csv> <B.csv>
      отличия по сделкам и колонкам; код выхода 1, если они есть
`

func runDecisions(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, decisionsUsage)
		return errUsage
	}
	switch args[0] {
	case "export":
		return runDecisionsExport(ctx, args[1:], stdout, stderr)
	case "diff":
		return runDecisionsDiff(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprint(stdout, decisionsUsage)
		return nil
	}
	fmt.Fprintf(stderr, "decisions: неизвестное действие %q\n\n%s", args[0], decisionsUsage)
	return errUsage
}

func runDecisionsExport(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("decisions export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common commonFlags
		dbPath string
		out    string
		ocr    string
	)
	common.register(fs)
	fs.StringVar(&dbPath, "db", "", "база состояния теневого прогона (обязательно)")
	fs.StringVar(&out, "out", "", "файл выгрузки CSV (обязательно); рядом пишется <файл>.meta.json")
	fs.StringVar(&ocr, "ocr", "", "путь распознавания прогона (legacy | documents) — пишется в .meta.json для A/B")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if dbPath == "" || out == "" {
		fmt.Fprintln(stderr, "decisions export: нужны --db и --out")
		return errUsage
	}
	if ocr != "" && ocr != config.OCRLegacy && ocr != config.OCRDocuments {
		fmt.Fprintln(stderr, "decisions export: --ocr — legacy или documents")
		return errUsage
	}
	// Порталу выгрузка не нужна: отсутствие вебхука не мешает.
	cfg, err := loadConfig(fs, &common)
	if err != nil && !errors.Is(err, config.ErrNoWebhook) {
		return err
	}
	st, err := store.OpenExisting(dbPath)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("базы %s нет", dbPath)
	}
	if err != nil {
		return err
	}
	defer st.Close()
	rows, err := collectDecisions(ctx, st)
	if err != nil {
		return err
	}
	head, dirty := gitState(ctx)
	meta := decisions.BuildMeta(decisions.MetaInput{
		CreatedAt:    time.Now(),
		DB:           filepath.ToSlash(dbPath),
		GitHead:      head,
		GitDirty:     dirty,
		ConfigSHA256: fileSHA256(common.configPath),
		HousesSHA256: fileSHA256(cfg.Service.HousesFile),
		OCR:          ocr,
	}, rows)
	if err := writeDecisions(out, rows, meta); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Выгружено сделок: %d → %s (+ .meta.json)\n", len(rows), out)
	printDecisionsMeta(stdout, meta)
	return nil
}

// collectDecisions читает решения из базы состояния: заявки и шаги журнала.
func collectDecisions(ctx context.Context, st *store.Store) ([]decisions.Row, error) {
	reqs, err := st.All(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]decisions.Row, 0, len(reqs))
	for _, r := range reqs {
		acts, err := st.Actions(ctx, r.DealID)
		if err != nil {
			return nil, fmt.Errorf("журнал сделки %d: %w", r.DealID, err)
		}
		steps := make([]string, 0, len(acts))
		for _, a := range acts {
			steps = append(steps, decisions.StepName(string(a.Step)))
		}
		reasons := append([]string(nil), r.Reasons...)
		sort.Strings(reasons)
		rows = append(rows, decisions.Row{
			DealID:  r.DealID,
			FormID:  r.Form,
			Status:  string(r.Status),
			Verdict: r.Verdict,
			Route:   decisions.RouteOf(r.Verdict, r.Route),
			Reasons: reasons,
			HouseID: r.HouseID,
			Steps:   steps,
		})
	}
	return rows, nil
}

// writeDecisions пишет CSV и .meta.json. CSV собирается в памяти: недопустимое
// значение не оставит на диске недописанный файл.
func writeDecisions(out string, rows []decisions.Row, meta decisions.Meta) error {
	var csvData strings.Builder
	if err := decisions.WriteCSV(&csvData, rows); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(out, []byte(csvData.String()), 0o600); err != nil {
		return err
	}
	metaData, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(out+".meta.json", append(metaData, '\n'), 0o600)
}

func printDecisionsMeta(w io.Writer, m decisions.Meta) {
	fmt.Fprintf(w, "git %s (изменения в дереве: %v)\n", shortHash(m.GitHead), m.GitDirty)
	if m.OCR != "" {
		fmt.Fprintf(w, "распознавание: %s\n", m.OCR)
	}
	forms := make([]string, 0, len(m.ByFormRoute))
	for f := range m.ByFormRoute {
		forms = append(forms, f)
	}
	sort.Strings(forms)
	for _, f := range forms {
		fmt.Fprintf(w, "  %s: %d", f, m.ByForm[f])
		routes := make([]string, 0, len(m.ByFormRoute[f]))
		for r := range m.ByFormRoute[f] {
			routes = append(routes, r)
		}
		sort.Strings(routes)
		for _, r := range routes {
			fmt.Fprintf(w, "  %s %d", r, m.ByFormRoute[f][r])
		}
		fmt.Fprintln(w)
	}
}

func runDecisionsDiff(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("decisions diff", flag.ContinueOnError)
	fs.SetOutput(stderr)
	// Имена файлов — позиционные аргументы, поэтому не parseFlags.
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errUsage
	}
	if fs.NArg() != 2 {
		fmt.Fprintln(stderr, "decisions diff: нужны два файла: <A.csv> <B.csv>")
		return errUsage
	}
	a, err := readDecisions(fs.Arg(0))
	if err != nil {
		return err
	}
	b, err := readDecisions(fs.Arg(1))
	if err != nil {
		return err
	}
	res := decisions.Diff(a, b)
	res.Print(stdout)
	if res.Differs() {
		return errDecisionsDiffer
	}
	fmt.Fprintln(stdout, "Отличий нет.")
	return nil
}

func readDecisions(path string) ([]decisions.Row, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rows, err := decisions.ReadCSV(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return rows, nil
}

// gitState — коммит HEAD и признак изменений в рабочем дереве. Только чтение
// (--no-optional-locks: git не обновляет индекс); нет git или репозитория — пусто.
func gitState(ctx context.Context) (head string, dirty bool) {
	gctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(gctx, "git", "rev-parse", "HEAD").Output()
	if err != nil {
		return "", false
	}
	head = strings.TrimSpace(string(out))
	status, err := exec.CommandContext(gctx, "git", "--no-optional-locks", "status", "--porcelain").Output()
	return head, err == nil && len(strings.TrimSpace(string(status))) > 0
}

// fileSHA256 — хеш файла; нет файла — пусто.
func fileSHA256(path string) string {
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	if h == "" {
		return "(нет)"
	}
	return h
}
