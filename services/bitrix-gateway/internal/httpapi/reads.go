package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

	"bitrix-auto/services/bitrix-gateway/internal/bitrix"
	"bitrix-auto/services/bitrix-gateway/internal/domain"
	"bitrix-auto/services/bitrix-gateway/internal/httpapi/gen"
)

var (
	stageRe = regexp.MustCompile(`^[A-Za-z0-9_:]{1,50}$`)
	fieldRe = regexp.MustCompile(`^[A-Za-z0-9_]{1,100}$`)
)

func checkID(name string, id int64) error {
	if id < 1 {
		return invalid(name + ": ожидается положительное число")
	}
	return nil
}

func checkStage(name, stage string) error {
	if !stageRe.MatchString(stage) {
		return invalid(name + ": ожидается STATUS_ID вида C5:NEW")
	}
	return nil
}

func ok(v any) (jsonResponse, error) { return newJSON(http.StatusOK, v) }

// ListCategories — воронки сделок.
func (s *Server) ListCategories(ctx context.Context, _ gen.ListCategoriesRequestObject) (gen.ListCategoriesResponseObject, error) {
	cats, err := s.o.Portal.ListCategories(ctx)
	if err != nil {
		return nil, err
	}
	out := gen.CategoryList{Items: make([]gen.Category, 0, len(cats))}
	for _, c := range cats {
		out.Items = append(out.Items, gen.Category{Id: c.ID, Name: c.Name, Sort: c.Sort, IsDefault: c.IsDefault})
	}
	return ok(out)
}

// ListStages — стадии разрешённой воронки.
func (s *Server) ListStages(ctx context.Context, req gen.ListStagesRequestObject) (gen.ListStagesResponseObject, error) {
	if req.CategoryId < 0 {
		return nil, invalid("category_id: ожидается неотрицательное число")
	}
	if err := policy(ctx).AllowReadCategory(req.CategoryId); err != nil {
		return nil, err
	}
	stages, err := s.o.Portal.ListStages(ctx, req.CategoryId)
	if err != nil {
		return nil, err
	}
	if len(stages) == 0 {
		return nil, notFound("category", "Воронка не найдена", fmt.Sprintf("у воронки %d нет стадий", req.CategoryId))
	}
	out := gen.StageList{Items: make([]gen.Stage, 0, len(stages))}
	for _, st := range stages {
		out.Items = append(out.Items, toStage(st))
	}
	return ok(out)
}

// ListDealFields — поля сделки.
func (s *Server) ListDealFields(ctx context.Context, _ gen.ListDealFieldsRequestObject) (gen.ListDealFieldsResponseObject, error) {
	fields, err := s.o.Portal.DealFields(ctx)
	if err != nil {
		return nil, err
	}
	out := gen.FieldMetaList{Items: make([]gen.FieldMeta, 0, len(fields))}
	for _, f := range fields {
		out.Items = append(out.Items, toFieldMeta(f))
	}
	return ok(out)
}

// ListDeals — сделки разрешённых воронок по фильтру.
func (s *Server) ListDeals(ctx context.Context, req gen.ListDealsRequestObject) (gen.ListDealsResponseObject, error) {
	p := req.Params
	q, sel, err := dealQuery(p)
	if err != nil {
		return nil, err
	}
	if q.CategoryIDs, err = policy(ctx).CategoriesFor(p.CategoryId); err != nil {
		return nil, err
	}
	limit, err := pageLimit(p.Limit)
	if err != nil {
		return nil, err
	}
	cur, err := decodeCursor(p.Cursor)
	if err != nil {
		return nil, err
	}
	deals, next, err := s.o.Portal.ListDeals(ctx, q, cur, limit)
	if err != nil {
		return nil, err
	}
	out := gen.DealList{Items: make([]gen.Deal, 0, len(deals)), NextCursor: encodeCursor(next)}
	for _, d := range deals {
		gd, err := toDeal(d, sel)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, gd)
	}
	return ok(out)
}

func dealQuery(p gen.ListDealsParams) (bitrix.DealQuery, map[string]bool, error) {
	q := bitrix.DealQuery{NewestFirst: p.Order == nil || *p.Order == gen.IdDesc}
	if p.Order != nil && *p.Order != gen.IdDesc && *p.Order != gen.IdAsc {
		return q, nil, invalid("order: ожидается id_desc или id_asc")
	}
	if p.CategoryId != nil && *p.CategoryId < 0 {
		return q, nil, invalid("category_id: ожидается неотрицательное число")
	}
	if p.StageId != nil {
		if len(*p.StageId) > 50 {
			return q, nil, invalid("stage_id: не больше 50 значений")
		}
		for _, st := range *p.StageId {
			if err := checkStage("stage_id", st); err != nil {
				return q, nil, err
			}
		}
		q.StageIDs = *p.StageId
	}
	if p.Id != nil {
		if len(*p.Id) > 500 {
			return q, nil, invalid("id: не больше 500 значений")
		}
		for _, id := range *p.Id {
			if err := checkID("id", id); err != nil {
				return q, nil, err
			}
		}
		q.IDs = *p.Id
	}
	var sel map[string]bool
	if p.Select != nil && len(*p.Select) > 0 {
		if len(*p.Select) > 200 {
			return q, nil, invalid("select: не больше 200 полей")
		}
		sel = make(map[string]bool, len(*p.Select))
		for _, f := range *p.Select {
			sel[f] = true
		}
	}
	return q, sel, nil
}

// dealFor читает сделку и проверяет, что чтение её воронки разрешено вызывающему
// (запись дополнительно проверяет AllowWrite по categories).
func (s *Server) dealFor(ctx context.Context, id int64) (bitrix.Deal, error) {
	if err := checkID("deal_id", id); err != nil {
		return bitrix.Deal{}, err
	}
	d, err := s.o.Portal.GetDeal(ctx, id)
	if errors.Is(err, bitrix.ErrNotFound) {
		return bitrix.Deal{}, notFound("deal", "Сделка не найдена",
			fmt.Sprintf("сделка %d не существует или недоступна вебхуку", id))
	}
	if err != nil {
		return bitrix.Deal{}, err
	}
	if err := policy(ctx).AllowReadCategory(d.CategoryID); err != nil {
		return bitrix.Deal{}, err
	}
	return d, nil
}

// GetDeal — сделка разрешённой воронки.
func (s *Server) GetDeal(ctx context.Context, req gen.GetDealRequestObject) (gen.GetDealResponseObject, error) {
	d, err := s.dealFor(ctx, req.DealId)
	if err != nil {
		return nil, err
	}
	gd, err := toDeal(d, nil)
	if err != nil {
		return nil, err
	}
	return ok(gd)
}

// fileResponse — байты файла сделки; после отправки буфер затирается.
type fileResponse struct {
	name string
	data []byte
}

// VisitDownloadDealFileResponse пишет файл и затирает буфер.
func (f fileResponse) VisitDownloadDealFileResponse(w http.ResponseWriter) error {
	defer clear(f.data)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(f.data)))
	disposition := "attachment"
	if f.name != "" {
		disposition += "; filename*=UTF-8''" + url.PathEscape(f.name)
	}
	w.Header().Set("Content-Disposition", disposition)
	w.WriteHeader(http.StatusOK)
	_, err := bytes.NewReader(f.data).WriteTo(w)
	return err
}

// DownloadDealFile — файл из файлового поля сделки. Содержимое и имя — ПДн:
// не логируются, на диск не пишутся.
func (s *Server) DownloadDealFile(ctx context.Context, req gen.DownloadDealFileRequestObject) (gen.DownloadDealFileResponseObject, error) {
	if !fieldRe.MatchString(req.Params.Field) {
		return nil, invalid("field: ожидается код поля UF_CRM_*")
	}
	if err := checkID("file_id", req.FileId); err != nil {
		return nil, err
	}
	d, err := s.dealFor(ctx, req.DealId)
	if err != nil {
		return nil, err
	}
	ref, found := bitrix.FindFile(d, req.Params.Field, req.FileId)
	if !found {
		return nil, notFound("file", "Файл не найден",
			fmt.Sprintf("в поле %s сделки %d нет файла %d", req.Params.Field, req.DealId, req.FileId))
	}
	f, err := s.o.Portal.DownloadFile(ctx, ref, s.o.MaxFileBytes)
	if err != nil {
		return nil, err
	}
	return fileResponse{name: f.Name, data: f.Data}, nil
}

// ListDealActivities — дела сделки разрешённой воронки.
func (s *Server) ListDealActivities(ctx context.Context, req gen.ListDealActivitiesRequestObject) (gen.ListDealActivitiesResponseObject, error) {
	p := req.Params
	q := bitrix.ActivityQuery{DealID: req.DealId}
	if p.Type != nil {
		if *p.Type != gen.Email {
			return nil, invalid("type: ожидается email")
		}
		q.TypeID = bitrix.ActivityTypeEmail
	}
	if p.Direction != nil {
		switch *p.Direction {
		case gen.Incoming:
			q.Direction = bitrix.ActivityDirectionIn
		case gen.Outgoing:
			q.Direction = bitrix.ActivityDirectionOut
		default:
			return nil, invalid("direction: ожидается incoming или outgoing")
		}
	}
	limit, err := pageLimit(p.Limit)
	if err != nil {
		return nil, err
	}
	cur, err := decodeCursor(p.Cursor)
	if err != nil {
		return nil, err
	}
	if _, err := s.dealFor(ctx, req.DealId); err != nil {
		return nil, err
	}
	acts, next, err := s.o.Portal.ListDealActivities(ctx, q, cur, limit)
	if err != nil {
		return nil, err
	}
	out := gen.ActivityList{Items: make([]gen.Activity, 0, len(acts)), NextCursor: encodeCursor(next)}
	for _, a := range acts {
		ga, err := toActivity(a)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, ga)
	}
	return ok(out)
}

// ListDealProductRows — товарные позиции; цена — строкой, валюта — из сделки.
func (s *Server) ListDealProductRows(ctx context.Context, req gen.ListDealProductRowsRequestObject) (gen.ListDealProductRowsResponseObject, error) {
	d, err := s.dealFor(ctx, req.DealId)
	if err != nil {
		return nil, err
	}
	currency, err := domain.NormalizeCurrency(d.CurrencyID)
	if err != nil {
		return nil, fmt.Errorf("сделка %d: %w", d.ID, err)
	}
	rows, err := s.o.Portal.ListProductRows(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	out := gen.ProductRowList{Items: make([]gen.ProductRow, 0, len(rows))}
	for _, r := range rows {
		price, err := domain.FormatMoney(r.Price)
		if err != nil {
			return nil, fmt.Errorf("сделка %d: %w", d.ID, err)
		}
		out.Items = append(out.Items, gen.ProductRow{ProductName: r.ProductName, Price: price, Currency: currency,
			Quantity: r.Quantity})
	}
	return ok(out)
}

// ListStageHistory — переходы сделок разрешённой воронки на стадию.
func (s *Server) ListStageHistory(ctx context.Context, req gen.ListStageHistoryRequestObject) (gen.ListStageHistoryResponseObject, error) {
	p := req.Params
	if p.CategoryId < 0 {
		return nil, invalid("category_id: ожидается неотрицательное число")
	}
	if err := checkStage("stage_id", p.StageId); err != nil {
		return nil, err
	}
	if err := policy(ctx).AllowReadCategory(p.CategoryId); err != nil {
		return nil, err
	}
	limit, err := pageLimit(p.Limit)
	if err != nil {
		return nil, err
	}
	cur, err := decodeCursor(p.Cursor)
	if err != nil {
		return nil, err
	}
	q := bitrix.StageHistoryQuery{CategoryID: p.CategoryId, StageID: p.StageId}
	if p.Since != nil {
		q.Since = p.Since.In(portalZone).Format("2006-01-02T15:04:05-07:00")
	}
	moves, next, err := s.o.Portal.ListStageHistory(ctx, q, cur, limit)
	if err != nil {
		return nil, err
	}
	out := gen.StageMoveList{Items: make([]gen.StageMove, 0, len(moves)), NextCursor: encodeCursor(next)}
	for _, m := range moves {
		at, err := parsePortalTime(m.CreatedTime)
		if err != nil {
			return nil, fmt.Errorf("история стадий сделки %d: %w", m.DealID, err)
		}
		out.Items = append(out.Items, gen.StageMove{DealId: m.DealID, StageId: m.StageID, MovedAt: at})
	}
	return ok(out)
}

// GetContact — контакт (ПДн: ответ не логируется).
func (s *Server) GetContact(ctx context.Context, req gen.GetContactRequestObject) (gen.GetContactResponseObject, error) {
	c, err := s.contact(ctx, req.ContactId)
	if err != nil {
		return nil, err
	}
	return ok(toContact(c))
}

func (s *Server) contact(ctx context.Context, id int64) (bitrix.Contact, error) {
	if err := checkID("contact_id", id); err != nil {
		return bitrix.Contact{}, err
	}
	c, err := s.o.Portal.GetContact(ctx, id)
	if errors.Is(err, bitrix.ErrNotFound) {
		return bitrix.Contact{}, notFound("contact", "Контакт не найден", fmt.Sprintf("контакт %d не найден", id))
	}
	return c, err
}

// GetCurrentUser — владелец вебхука.
func (s *Server) GetCurrentUser(ctx context.Context, _ gen.GetCurrentUserRequestObject) (gen.GetCurrentUserResponseObject, error) {
	u, err := s.o.Portal.CurrentUser(ctx)
	if err != nil {
		return nil, err
	}
	return ok(toUser(u))
}

// GetUser — сотрудник портала.
func (s *Server) GetUser(ctx context.Context, req gen.GetUserRequestObject) (gen.GetUserResponseObject, error) {
	if err := checkID("user_id", req.UserId); err != nil {
		return nil, err
	}
	u, err := s.o.Portal.GetUser(ctx, req.UserId)
	if errors.Is(err, bitrix.ErrNotFound) {
		return nil, notFound("user", "Сотрудник не найден", fmt.Sprintf("сотрудник %d не найден", req.UserId))
	}
	if err != nil {
		return nil, err
	}
	return ok(toUser(u))
}
