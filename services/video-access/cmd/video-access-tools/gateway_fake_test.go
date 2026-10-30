package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Все ФИО и адреса выдуманы.

// fakeFile — файл файлового поля сделки фейкового шлюза.
type fakeFile struct {
	ID    int64
	Field string
	Data  []byte
}

// fakeDeal — сделка фейкового bitrix-gateway: основные поля, сырые поля портала и файлы.
type fakeDeal struct {
	ID         int64
	Title      string
	CategoryID int64
	StageID    string
	ContactIDs []int64
	Fields     map[string]any
	Files      []fakeFile
}

// fakeBitrixGW — bitrix-gateway на httptest в формате контракта api/bitrix-gateway.v1.yaml:
// воронки, стадии, поля, сделки, контакты и файлы. Считает запросы по путям.
type fakeBitrixGW struct {
	t          *testing.T
	srv        *httptest.Server
	mu         sync.Mutex
	paths      []string
	categories []map[string]any
	stages     map[int64][]map[string]any
	fields     []map[string]any
	deals      []fakeDeal
	contacts   map[int64]map[string]any
}

const fakeGWToken = "example-token-cli-0001"

func newFakeBitrixGW(t *testing.T) *fakeBitrixGW {
	t.Helper()
	g := &fakeBitrixGW{t: t, stages: map[int64][]map[string]any{}, contacts: map[int64]map[string]any{}}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

// env задаёт адрес и токен шлюза для команды.
func (g *fakeBitrixGW) env(t *testing.T) {
	t.Setenv("VIDEO_ACCESS_BITRIX_GW_URL", g.srv.URL)
	t.Setenv("VIDEO_ACCESS_BITRIX_GW_TOKEN", fakeGWToken)
}

func (g *fakeBitrixGW) reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (g *fakeBitrixGW) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.paths = append(g.paths, r.Method+" "+r.URL.Path)
	g.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+fakeGWToken {
		g.reply(w, http.StatusUnauthorized, map[string]any{"type": "about:blank", "title": "x", "status": 401, "code": "unauthorized"})
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.URL.Path == "/v1/categories":
		g.reply(w, 200, map[string]any{"items": g.categories})
	case len(parts) == 4 && parts[1] == "categories" && parts[3] == "stages":
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		g.reply(w, 200, map[string]any{"items": g.stages[id]})
	case r.URL.Path == "/v1/deal-fields":
		g.reply(w, 200, map[string]any{"items": g.fields})
	case r.URL.Path == "/v1/deals":
		g.reply(w, 200, map[string]any{"items": g.listDeals(r)})
	case len(parts) == 3 && parts[1] == "contacts":
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		c, ok := g.contacts[id]
		if !ok {
			g.reply(w, 404, map[string]any{"type": "about:blank", "title": "x", "status": 404, "code": "not_found"})
			return
		}
		g.reply(w, 200, c)
	case len(parts) == 5 && parts[1] == "deals" && parts[3] == "files":
		g.file(w, parts[2], parts[4])
	default:
		g.t.Errorf("неожиданный запрос к шлюзу: %s %s", r.Method, r.URL.Path)
		g.reply(w, 404, map[string]any{"type": "about:blank", "title": "x", "status": 404, "code": "not_found"})
	}
}

func (g *fakeBitrixGW) listDeals(r *http.Request) []map[string]any {
	q := r.URL.Query()
	deals := slices.Clone(g.deals)
	if q.Get("order") != "id_asc" {
		slices.SortFunc(deals, func(a, b fakeDeal) int { return int(b.ID - a.ID) })
	}
	items := []map[string]any{}
	for _, d := range deals {
		if c := q.Get("category_id"); c != "" && c != strconv.FormatInt(d.CategoryID, 10) {
			continue
		}
		if st := q["stage_id"]; len(st) > 0 && !slices.Contains(st, d.StageID) {
			continue
		}
		if ids := q["id"]; len(ids) > 0 && !slices.Contains(ids, strconv.FormatInt(d.ID, 10)) {
			continue
		}
		fields := map[string]any{"id": d.ID, "title": d.Title, "stageId": d.StageID}
		for k, v := range d.Fields {
			fields[k] = v
		}
		files := []map[string]any{}
		for _, f := range d.Files {
			files = append(files, map[string]any{"id": f.ID, "field": f.Field})
		}
		contacts := d.ContactIDs
		if contacts == nil {
			contacts = []int64{}
		}
		items = append(items, map[string]any{"id": d.ID, "title": d.Title, "category_id": d.CategoryID,
			"stage_id": d.StageID, "assignee_id": 17, "created_at": "2026-10-19T07:15:00Z",
			"contact_ids": contacts, "files": files, "fields": fields})
	}
	return items
}

func (g *fakeBitrixGW) file(w http.ResponseWriter, dealID, fileID string) {
	for _, d := range g.deals {
		if strconv.FormatInt(d.ID, 10) != dealID {
			continue
		}
		for _, f := range d.Files {
			if strconv.FormatInt(f.ID, 10) == fileID {
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = w.Write(f.Data)
				return
			}
		}
	}
	g.reply(w, 404, map[string]any{"type": "about:blank", "title": "x", "status": 404, "code": "not_found"})
}
