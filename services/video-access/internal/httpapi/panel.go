package httpapi

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/services/video-access/internal/domain/requests"
	"bitrix-auto/services/video-access/internal/httpapi/gen"
	"bitrix-auto/services/video-access/internal/store"
)

// API панели (architecture §3.4): только ID сделок, коды и статусы. Поля заявки,
// в которых бывает свободный текст (last_error, request_ref, access_note), наружу
// не отдаются; коды и результаты шагов дополнительно сверяются с шаблоном.

const (
	defaultLimit = 50
	maxLimit     = 500
	maxStatuses  = 20
	// legacyForm — форма заявок до шага 7.5 (поле form пустое): тогда была одна форма.
	legacyForm = "ipeye_access"
)

var (
	codeRe   = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	resultRe = regexp.MustCompile(`^[A-Za-z0-9_:.,-]{1,200}$`)
	keyRe    = regexp.MustCompile(`^[a-z0-9-]+:[A-Za-z0-9_.:-]+$`)
	statuses = func() map[requests.Status]bool {
		m := make(map[requests.Status]bool, len(requests.Statuses))
		for _, st := range requests.Statuses {
			m[st] = true
		}
		return m
	}()
)

// GetStatus — режим, роль машины, последний цикл, счётчики, готовность зависимостей.
func (s *Server) GetStatus(ctx context.Context, _ gen.GetStatusRequestObject) (gen.GetStatusResponseObject, error) {
	st, err := s.o.DB.Stats(ctx)
	if err != nil {
		return nil, fmt.Errorf("состояние: база: %w", err)
	}
	out := gen.ServiceStatus{
		Mode:              gen.Mode(s.o.Mode),
		RequestsByStatus:  map[string]int64{},
		RequestsByVerdict: map[string]int64{},
		Dependencies:      s.readiness(ctx),
	}
	if s.o.DeployRole != "" {
		role := gen.DeployRole(s.o.DeployRole)
		out.DeployRole = &role
	}
	for k, n := range st.ByStatus {
		out.RequestsByStatus[string(k)] = int64(n)
	}
	for k, n := range st.ByVerdict {
		out.RequestsByVerdict[k] = int64(n)
	}
	cs := s.o.Cycles.State()
	queued := cs.Queued
	out.CycleQueued = &queued
	if cs.Last != nil {
		out.LastCycle = cycleInfo(*cs.Last)
	}
	return newJSON(http.StatusOK, out)
}

func cycleInfo(r CycleRun) *gen.CycleInfo {
	ci := &gen.CycleInfo{StartedAt: r.StartedAt.UTC()}
	if !r.FinishedAt.IsZero() {
		fin := r.FinishedAt.UTC()
		dur := r.FinishedAt.Sub(r.StartedAt).Milliseconds()
		processed := r.Processed
		ci.FinishedAt, ci.DurationMs, ci.Processed = &fin, &dur, &processed
	}
	if r.Error != "" {
		e := r.Error
		ci.Error = &e
	}
	return ci
}

// ListRequests — заявки по фильтру, новые сначала.
func (s *Server) ListRequests(ctx context.Context, req gen.ListRequestsRequestObject) (gen.ListRequestsResponseObject, error) {
	p := req.Params
	f := store.RequestFilter{}
	var err error
	if f.Limit, err = pageLimit(p.Limit); err != nil {
		return nil, err
	}
	if f.After, err = decodeCursor(p.Cursor, cursorRequests); err != nil {
		return nil, err
	}
	if p.Status != nil {
		if len(*p.Status) > maxStatuses {
			return nil, invalid(fmt.Sprintf("status: не больше %d значений", maxStatuses))
		}
		for _, st := range *p.Status {
			if !statuses[requests.Status(st)] {
				return nil, invalid("status: неизвестный статус")
			}
			f.Statuses = append(f.Statuses, requests.Status(st))
		}
	}
	if p.Verdict != nil {
		if *p.Verdict != gen.PASS && *p.Verdict != gen.REVIEW {
			return nil, invalid("verdict: ожидается PASS или REVIEW")
		}
		f.Verdict = string(*p.Verdict)
	}
	if p.Route != nil {
		switch *p.Route {
		case gen.Auto, gen.Resident, gen.Staff:
			f.Route = string(*p.Route)
		default:
			return nil, invalid("route: ожидается auto, resident или staff")
		}
	}
	items, next, err := s.o.DB.ListRequests(ctx, f)
	if err != nil {
		return nil, fmt.Errorf("заявки: %w", err)
	}
	out := gen.AccessRequestList{Items: make([]gen.AccessRequest, 0, len(items))}
	for _, r := range items {
		out.Items = append(out.Items, accessRequest(r))
	}
	out.NextCursor = encodeCursor(cursorRequests, next)
	return newJSON(http.StatusOK, out)
}

// GetRequest — заявка и журнал действий по ней.
func (s *Server) GetRequest(ctx context.Context, req gen.GetRequestRequestObject) (gen.GetRequestResponseObject, error) {
	if req.DealId < 1 {
		return nil, invalid("deal_id: ожидается положительное число")
	}
	r, ok, err := s.o.DB.Get(ctx, req.DealId)
	if err != nil {
		return nil, fmt.Errorf("заявка %d: %w", req.DealId, err)
	}
	if !ok {
		return nil, &notFoundError{detail: fmt.Sprintf("заявки по сделке %d нет", req.DealId)}
	}
	actions, err := s.o.DB.Actions(ctx, req.DealId)
	if err != nil {
		return nil, fmt.Errorf("журнал заявки %d: %w", req.DealId, err)
	}
	a := accessRequest(r)
	out := gen.AccessRequestDetail{
		DealId: a.DealId, FormId: a.FormId, Status: a.Status, Mode: a.Mode, Verdict: a.Verdict, Reasons: a.Reasons,
		Route: a.Route, HouseId: a.HouseId, Attempts: a.Attempts, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
		Journal: make([]gen.JournalEntry, 0, len(actions)),
	}
	for _, act := range actions {
		out.Journal = append(out.Journal, journalEntry(act))
	}
	return newJSON(http.StatusOK, out)
}

// ListJournal — записи журнала действий, новые сначала.
func (s *Server) ListJournal(ctx context.Context, req gen.ListJournalRequestObject) (gen.ListJournalResponseObject, error) {
	p := req.Params
	f := store.ActionFilter{}
	var err error
	if f.Limit, err = pageLimit(p.Limit); err != nil {
		return nil, err
	}
	if f.After, err = decodeCursor(p.Cursor, cursorJournal); err != nil {
		return nil, err
	}
	if p.DealId != nil {
		if *p.DealId < 1 {
			return nil, invalid("deal_id: ожидается положительное число")
		}
		f.DealID = *p.DealId
	}
	items, next, err := s.o.DB.ListActions(ctx, f)
	if err != nil {
		return nil, fmt.Errorf("журнал: %w", err)
	}
	out := gen.JournalEntryList{Items: make([]gen.JournalEntry, 0, len(items))}
	for _, a := range items {
		out.Items = append(out.Items, journalEntry(a))
	}
	out.NextCursor = encodeCursor(cursorJournal, next)
	return newJSON(http.StatusOK, out)
}

// StartCycle ставит внеочередной цикл. Повтор с тем же ключом в течение 24 ч —
// сохранённый ответ, второй цикл не ставится.
func (s *Server) StartCycle(ctx context.Context, req gen.StartCycleRequestObject) (gen.StartCycleResponseObject, error) {
	key := req.Params.IdempotencyKey
	if len(key) < 3 || len(key) > 200 || !keyRe.MatchString(key) {
		return nil, invalid("Idempotency-Key: ожидается <caller>:<entity>:<id>:<action>")
	}
	caller, _ := bearer.CallerFromContext(ctx)
	s.cycleMu.Lock()
	defer s.cycleMu.Unlock()
	saved, ok, err := s.o.DB.FindIdempotent(ctx, caller, key)
	if err != nil {
		return nil, fmt.Errorf("ключ идемпотентности: %w", err)
	}
	if ok {
		return jsonResponse{status: saved.Status, body: saved.Body}, nil
	}
	now := s.o.Now().UTC()
	if err := s.o.Cycles.Enqueue(now); err != nil {
		return nil, err
	}
	resp, err := newJSON(http.StatusAccepted, gen.CycleAccepted{QueuedAt: now})
	if err != nil {
		return nil, err
	}
	// Цикл уже поставлен: ошибка сохранения ключа не отменяет ответ (повтор с тем
	// же ключом получит 409, пока цикл стоит или идёт).
	if err := s.o.DB.SaveIdempotent(ctx, caller, key, store.IdempotentResponse{Status: resp.status, Body: resp.body},
		idempotencyTTL); err != nil {
		s.log.WarnContext(ctx, "ключ идемпотентности не сохранён", "caller", caller, "err", err.Error())
	}
	s.log.InfoContext(ctx, "внеочередной цикл поставлен", "caller", caller)
	return resp, nil
}

// accessRequest — заявка без ПДн.
func accessRequest(r requests.State) gen.AccessRequest {
	form := r.Form
	if form == "" {
		form = legacyForm
	}
	reasons := make([]gen.ReasonCode, 0, len(r.Reasons))
	for _, c := range r.Reasons {
		if codeRe.MatchString(c) {
			reasons = append(reasons, c)
		}
	}
	sort.Strings(reasons)
	out := gen.AccessRequest{
		DealId: r.DealID, FormId: form, Status: gen.RequestStatus(r.Status), Mode: gen.Mode(r.Mode),
		Reasons: reasons, Attempts: r.Attempts, CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
	}
	if v := gen.Verdict(r.Verdict); v == gen.PASS || v == gen.REVIEW {
		out.Verdict = &v
	}
	if route := gen.Route(r.PanelRoute()); route != "" {
		out.Route = &route
	}
	if r.HouseID != "" && codeRe.MatchString(r.HouseID) {
		h := r.HouseID
		out.HouseId = &h
	}
	return out
}

// journalEntry — запись журнала; результат шага — только если он в виде кода или id.
func journalEntry(a requests.Action) gen.JournalEntry {
	e := gen.JournalEntry{
		DealId: a.DealID, Step: string(a.Step), State: gen.JournalEntryState(a.State), Mode: gen.Mode(a.Mode),
		StartedAt: a.StartedAt.UTC(),
	}
	if resultRe.MatchString(a.Result) {
		r := a.Result
		e.Result = &r
	}
	if !a.FinishedAt.IsZero() {
		d := a.FinishedAt.UTC()
		e.DoneAt = &d
	}
	return e
}

func pageLimit(p *int) (int, error) {
	if p == nil {
		return defaultLimit, nil
	}
	if *p < 1 || *p > maxLimit {
		return 0, invalid(fmt.Sprintf("limit: ожидается от 1 до %d", maxLimit))
	}
	return *p, nil
}

// Курсоры непрозрачны для клиента: base64url от «<вид>:<время, мс>:<id>».
const (
	cursorRequests = "r1"
	cursorJournal  = "j1"
)

func encodeCursor(kind string, k *store.PageKey) *string {
	if k == nil {
		return nil
	}
	c := base64.RawURLEncoding.EncodeToString([]byte(kind + ":" + strconv.FormatInt(k.At, 10) + ":" +
		strconv.FormatInt(k.ID, 10)))
	return &c
}

func decodeCursor(c *string, kind string) (*store.PageKey, error) {
	if c == nil || *c == "" {
		return nil, nil
	}
	bad := invalid("cursor: неверный курсор (берите next_cursor предыдущей страницы)")
	if len(*c) > 500 {
		return nil, bad
	}
	raw, err := base64.RawURLEncoding.DecodeString(*c)
	if err != nil {
		return nil, bad
	}
	parts := strings.Split(string(raw), ":")
	if len(parts) != 3 || parts[0] != kind {
		return nil, bad
	}
	at, err1 := strconv.ParseInt(parts[1], 10, 64)
	id, err2 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil || at < 0 || id < 1 {
		return nil, bad
	}
	return &store.PageKey{At: at, ID: id}, nil
}
