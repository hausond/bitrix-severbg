package httpapi

import (
	"context"
	"encoding/csv"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Выгрузки CSV (шаг 10.18c): UTF-8 с BOM, разделитель «;», строки заканчиваются \r\n, ячейки с формулой получают
// префикс «'». Файл пишется потоком, без буферизации целиком. Перед записью первого байта число строк сверяется с
// пределом (422 export_too_large): после начала потока статус уже отправлен, и обрыв выглядит как обрыв соединения.

// csvPageSize — размер страницы чтения из базы при потоковой выгрузке.
const csvPageSize = 500

// csvBOM — признак UTF-8 для Excel.
const csvBOM = "\xEF\xBB\xBF"

// csvCell защищает текстовую ячейку от формульной инъекции в Excel: значение, начинающееся с «=», «+», «-», «@»,
// табуляции или перевода строки, получает префикс «'». Числа и даты пишутся без этой защиты.
func csvCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r', '\n':
		return "'" + s
	}
	return s
}

// csvResponse — ответ-файл: заголовки и потоковая запись тела. Реализует Visit*-методы всех выгрузок.
type csvResponse struct {
	filename string
	write    func(w *csv.Writer) error
}

func (c csvResponse) visit(w http.ResponseWriter) error {
	h := w.Header()
	h.Set("Content-Type", "text/csv; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="`+c.filename+`"`)
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if _, err := io.WriteString(w, csvBOM); err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	cw.Comma, cw.UseCRLF = ';', true
	fl, _ := w.(http.Flusher)
	flush := func() error {
		cw.Flush()
		if fl != nil {
			fl.Flush()
		}
		return cw.Error()
	}
	err := c.write(cw)
	if err == nil {
		err = flush()
	}
	if err != nil {
		// Статус 200 уже отправлен: оборванный файл не должен выглядеть полным — соединение обрывается.
		panic(http.ErrAbortHandler)
	}
	return nil
}

// VisitExportRouterEventsCsvResponse пишет файл.
func (c csvResponse) VisitExportRouterEventsCsvResponse(w http.ResponseWriter) error {
	return c.visit(w)
}

// VisitExportRoutersCsvResponse пишет файл.
func (c csvResponse) VisitExportRoutersCsvResponse(w http.ResponseWriter) error { return c.visit(w) }

// VisitExportRouterClientsCsvResponse пишет файл.
func (c csvResponse) VisitExportRouterClientsCsvResponse(w http.ResponseWriter) error {
	return c.visit(w)
}

// VisitExportRouterClientsOfRouterCsvResponse пишет файл.
func (c csvResponse) VisitExportRouterClientsOfRouterCsvResponse(w http.ResponseWriter) error {
	return c.visit(w)
}

func (s *Server) exportName(prefix string) string {
	return prefix + "-" + s.o.Now().UTC().Format("2006-01-02") + ".csv"
}

// auditExport пишет в аудит выгрузку: вид, число строк и признаки необязательных колонок — без значений.
func (s *Server) auditExport(ctx context.Context, actor, detail string) {
	caller, _ := bearer.CallerFromContext(ctx)
	rec := domain.AuditRecord{Actor: actor, Caller: caller, Action: domain.ActionRouterExport, Result: domain.ResultOK,
		Detail: detail, RequestID: reqid.FromContext(ctx)}
	if err := s.o.Store.AppendAudit(ctx, rec, s.o.Now()); err != nil {
		s.log.ErrorContext(ctx, "выгрузка не записана в аудит", "err", err.Error())
	}
}

func (s *Server) checkExportSize(n int) error {
	if max := s.exportMaxRows(); n > max {
		return &errExportTooLarge{Rows: n, Max: max}
	}
	return nil
}

func tstr(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func tptr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return tstr(*t)
}

func yesNo(b bool) string {
	if b {
		return "да"
	}
	return "нет"
}

// ---- Реестр роутеров ----

// ExportRoutersCsv выгружает реестр роутеров: название объекта, состояние, версия, последняя проверка, опрос, число
// устройств. Адреса, логины и пароли не выгружаются.
func (s *Server) ExportRoutersCsv(ctx context.Context, req gen.ExportRoutersCsvRequestObject) (gen.ExportRoutersCsvResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	f := store.RouterFilter{}
	if st := req.Params.State; st != nil {
		switch *st {
		case domain.RouterUnchecked, domain.RouterOK, domain.RouterUnreachable, domain.RouterPaused, domain.RouterNoPass:
			f.State = *st
		default:
			return nil, &domain.FieldError{Field: "state", Reason: "неизвестное состояние"}
		}
	}
	if q := req.Params.Q; q != nil {
		if len([]rune(*q)) > maxRouterQuery {
			return nil, &domain.FieldError{Field: "q", Reason: "слишком длинная строка поиска"}
		}
		f.Query = *q
	}
	// Число строк считается тем же запросом: реестр небольшой (сотни), но предел действует одинаково для всех выгрузок.
	var all []domain.Router
	after := ""
	for {
		page := f
		page.AfterID, page.Limit = after, csvPageSize
		items, err := s.o.Store.ListRouters(ctx, page)
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
		if len(all) > s.exportMaxRows() {
			break
		}
		if len(items) < csvPageSize {
			break
		}
		after = items[len(items)-1].ID
	}
	if err := s.checkExportSize(len(all)); err != nil {
		return nil, err
	}
	s.auditExport(ctx, req.Params.XActor, "kind=routers; rows="+strconv.Itoa(len(all)))
	return csvResponse{filename: s.exportName("routers"), write: func(w *csv.Writer) error {
		if err := w.Write([]string{"Объект", "Состояние", "Версия RouterOS", "Последняя удачная проверка", "Опрос включён",
			"Устройств", "Активных устройств"}); err != nil {
			return err
		}
		for _, r := range all {
			if err := w.Write([]string{csvCell(r.Name), r.State, csvCell(r.ROSVersion), tptr(r.LastOKAt), yesNo(r.PollEnabled),
				strconv.Itoa(r.ClientsCount), strconv.Itoa(r.ActiveClientsCount)}); err != nil {
				return err
			}
		}
		return nil
	}}, nil
}

// ---- Устройства ----

// presentFilter разбирает параметр present: true (по умолчанию), false, any.
func presentFilter(v *string) (string, error) {
	if v == nil {
		return store.PresentYes, nil
	}
	switch *v {
	case "true", "":
		return store.PresentYes, nil
	case "false":
		return store.PresentNo, nil
	case "any":
		return store.PresentAny, nil
	}
	return "", &domain.FieldError{Field: "present", Reason: "ожидается true, false или any"}
}

// clientColumns — необязательные колонки выгрузки устройств (возможные персональные данные; по умолчанию выключены).
type clientColumns struct{ hostname, comment bool }

func (c clientColumns) detail() string {
	return "; hostname=" + strconv.FormatBool(c.hostname) + "; comment=" + strconv.FormatBool(c.comment)
}

func (s *Server) exportClients(ctx context.Context, actor string, f store.ClientFilter, withRouter bool, cols clientColumns) (csvResponse, error) {
	n, err := s.o.Store.CountRouterClients(ctx, f)
	if err != nil {
		return csvResponse{}, err
	}
	if err := s.checkExportSize(n); err != nil {
		return csvResponse{}, err
	}
	s.auditExport(ctx, actor, "kind=clients; rows="+strconv.Itoa(n)+cols.detail())
	return csvResponse{filename: s.exportName("router-clients"), write: func(w *csv.Writer) error {
		head := []string{}
		if withRouter {
			head = append(head, "Объект")
		}
		head = append(head, "MAC", "IP", "Интерфейс", "Источники", "Активно", "Присутствует", "Впервые у нас", "Последний раз по роутеру")
		if cols.hostname {
			head = append(head, "Имя хоста")
		}
		if cols.comment {
			head = append(head, "Комментарий")
		}
		if err := w.Write(head); err != nil {
			return err
		}
		page := f
		for {
			page.Limit = csvPageSize
			hits, err := s.o.Store.ListRouterClients(ctx, page)
			if err != nil {
				return err
			}
			for _, h := range hits {
				row := []string{}
				if withRouter {
					row = append(row, csvCell(h.RouterName))
				}
				row = append(row, h.MAC, domain.ClientIP(h.RouterClient), csvCell(h.Interface), strings.Join(h.Sources, ","),
					yesNo(h.Active), yesNo(h.Present), tstr(h.FirstSeenAt), tstr(h.LastCollectedAt))
				if cols.hostname {
					row = append(row, csvCell(h.DHCPHostname))
				}
				if cols.comment {
					row = append(row, csvCell(h.LeaseComment))
				}
				if err := w.Write(row); err != nil {
					return err
				}
			}
			if len(hits) < csvPageSize {
				return nil
			}
			last := hits[len(hits)-1]
			page.After = domain.ClientCursor{RouterID: last.RouterID, MAC: last.MAC}
		}
	}}, nil
}

// ExportRouterClientsCsv выгружает устройства всех роутеров (с условиями сквозного поиска; строка поиска необязательна).
func (s *Server) ExportRouterClientsCsv(ctx context.Context, req gen.ExportRouterClientsCsvRequestObject) (gen.ExportRouterClientsCsvResponseObject, error) {
	p := req.Params
	if err := domain.CheckActor(p.XActor); err != nil {
		return nil, err
	}
	var src, present *string
	if p.Source != nil {
		v := string(*p.Source)
		src = &v
	}
	if p.Present != nil {
		v := string(*p.Present)
		present = &v
	}
	f, _, err := clientFilter(p.Q, src, p.Active, nil, nil)
	if err != nil {
		return nil, err
	}
	if f.Present, err = presentFilter(present); err != nil {
		return nil, err
	}
	if p.RouterId != nil {
		f.RouterID = routerID(*p.RouterId)
	}
	f.Limit = 0
	cols := clientColumns{hostname: p.IncludeHostname != nil && *p.IncludeHostname, comment: p.IncludeComment != nil && *p.IncludeComment}
	return s.exportClients(ctx, p.XActor, f, true, cols)
}

// ExportRouterClientsOfRouterCsv выгружает устройства одного роутера (без названия роутера в колонках).
func (s *Server) ExportRouterClientsOfRouterCsv(ctx context.Context, req gen.ExportRouterClientsOfRouterCsvRequestObject) (gen.ExportRouterClientsOfRouterCsvResponseObject, error) {
	p := req.Params
	if err := domain.CheckActor(p.XActor); err != nil {
		return nil, err
	}
	var src, present *string
	if p.Source != nil {
		v := string(*p.Source)
		src = &v
	}
	if p.Present != nil {
		v := string(*p.Present)
		present = &v
	}
	f, _, err := clientFilter(p.Q, src, p.Active, nil, nil)
	if err != nil {
		return nil, err
	}
	if f.Present, err = presentFilter(present); err != nil {
		return nil, err
	}
	f.RouterID = routerID(req.RouterId)
	if p.Interface != nil {
		f.Interface = *p.Interface
	}
	f.IncludeLocal = p.IncludeRouterInterfaces != nil && *p.IncludeRouterInterfaces
	f.Limit = 0
	cols := clientColumns{hostname: p.IncludeHostname != nil && *p.IncludeHostname, comment: p.IncludeComment != nil && *p.IncludeComment}
	return s.exportClients(ctx, p.XActor, f, false, cols)
}

// ---- События ----

// detailsText — детали события одной строкой «ключ=значение; …» (ключи по алфавиту).
func detailsText(d map[string]string) string {
	if len(d) == 0 {
		return ""
	}
	keys := make([]string, 0, len(d))
	for k := range d {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+d[k])
	}
	return strings.Join(parts, "; ")
}

// ExportRouterEventsCsv выгружает события роутеров (те же условия, что у списка).
func (s *Server) ExportRouterEventsCsv(ctx context.Context, req gen.ExportRouterEventsCsvRequestObject) (gen.ExportRouterEventsCsvResponseObject, error) {
	p := req.Params
	if err := domain.CheckActor(p.XActor); err != nil {
		return nil, err
	}
	f, err := eventFilter(p.RouterId, p.Kind, p.Severity, p.Open, p.Acked, p.From, p.To)
	if err != nil {
		return nil, err
	}
	n, err := s.o.Store.CountEvents(ctx, f)
	if err != nil {
		return nil, err
	}
	if err := s.checkExportSize(n); err != nil {
		return nil, err
	}
	s.auditExport(ctx, p.XActor, "kind=events; rows="+strconv.Itoa(n))
	return csvResponse{filename: s.exportName("router-events"), write: func(w *csv.Writer) error {
		if err := w.Write([]string{"Время", "Объект", "Вид", "Важность", "MAC", "IP", "Интерфейс", "Открыто", "Подтверждено",
			"Кем подтверждено", "Подробности"}); err != nil {
			return err
		}
		page := f
		for {
			page.Limit = csvPageSize
			items, err := s.o.Store.ListEvents(ctx, page)
			if err != nil {
				return err
			}
			for _, e := range items {
				if err := w.Write([]string{tstr(e.At), csvCell(e.RouterName), e.Kind, e.Severity, e.MAC, e.IP, csvCell(e.Interface),
					yesNo(e.Open), tptr(e.AckAt), csvCell(e.AckBy), csvCell(detailsText(e.Details))}); err != nil {
					return err
				}
			}
			if len(items) < csvPageSize {
				return nil
			}
			page.BeforeID = items[len(items)-1].ID
		}
	}}, nil
}
