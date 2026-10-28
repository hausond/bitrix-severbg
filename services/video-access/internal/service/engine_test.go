package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ipeye-access/internal/actions"
	"ipeye-access/internal/bitrix"
	"ipeye-access/internal/config"
	"ipeye-access/internal/docs"
	"ipeye-access/internal/houses"
	"ipeye-access/internal/ipeye"
	"ipeye-access/internal/ipeye/ipeyetest"
	"ipeye-access/internal/messages"
	"ipeye-access/internal/requests"
	"ipeye-access/internal/store"
)

// Все ФИО, адреса и лицевые счета в тестах выдуманы.

const (
	testSecret = "testsecret123456"
	ipeyeTitle = `Заполнение CRM-формы "Заявка на включение ежемесячной платы в ЕПД за постоянный доступ к архиву видеозаписей ... через приложение IPEYE"`
	keysTitle  = `Заполнение CRM-формы «Заявка на изготовление ключа»`
	// fragmentTitle — вторая форма (шаг 7.5): фрагмент видеозаписи выдаётся аккаунтом IPEYE.
	fragmentTitle = `Заполнение CRM-формы "Заявка на получение заказанного фрагмента видеозаписи с одной камеры из архива видеозаписей глубиной не более 7 суток в формате MP4" (на исполнении)`
	// xmeyeTitle — старая форма с тем же началом, но не IPEYE: не обрабатывается.
	xmeyeTitle  = `Заполнение CRM-формы "Заявка на включение ежемесячной платы в ЕПД за постоянный доступ к архиву видеозаписей ... через приложение XMEYE"`
	fPassport   = "UF_CRM_PASSPORT"
	fEGRN       = "UF_CRM_EGRN"
	fAccount    = "UF_CRM_ACCOUNT"
	fCity       = "UF_CRM_CITY"
	fStreet     = "UF_CRM_STREET"
	fHouse      = "UF_CRM_HOUSE"
	fFlat       = "UF_CRM_FLAT"
	fLogin      = "UF_CRM_LOGIN"
	responsible = 55
	pdfMarker   = "%PDF-1.4 fake egrn"
	photoMarker = "\xff\xd8\xff\xe0 fake passport"
)

const egrnText = `Выписка из Единого государственного реестра недвижимости об основных характеристиках и
зарегистрированных правах на объект недвижимости
Кадастровый номер: 99:01:0000000:1234
Местоположение: Тестовая область, г. Тестоград, ул. Вымышленная, д. 12, кв. 45
Площадь, м2: 54.3
Раздел 2
Сведения о зарегистрированных правах
1. Правообладатель (правообладатели): 1.1. Пробная Анна Сергеевна
2. Вид, номер, дата и время государственной регистрации права: 2.1. Собственность
3. Документы-основания: 3.1. Договор купли-продажи
`

// fakePortal — облачный Битрикс24 на httptest: crm.item.list, crm.contact.get,
// скачивание файлов. Считает вызовы методов.
type fakePortal struct {
	t     *testing.T
	srv   *httptest.Server
	mu    sync.Mutex
	deals []map[string]any
	calls map[string]int
	// contact — ФИО контакта сделок (фамилия, имя, отчество); email — пусто, если нет.
	contact [3]string
	email   string
}

func newFakePortal(t *testing.T) *fakePortal {
	p := &fakePortal{t: t, calls: map[string]int{}, contact: [3]string{"Пробная", "Анна", "Сергеевна"}, email: "anna@example.test"}
	p.srv = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakePortal) fileField(id int, kind string) []any {
	um := p.srv.URL + "/rest/1/" + testSecret + "/crm.controller.item.getFile/?token=" + kind
	return []any{map[string]any{"id": id, "urlMachine": um}}
}

// addDeal добавляет IPEYE-заявку с паспортом и выпиской ЕГРН.
func (p *fakePortal) addDeal(id int, stage string, extra map[string]any) {
	d := map[string]any{
		"id": id, "title": ipeyeTitle, "categoryId": 5, "stageId": stage, "contactIds": []int{900 + id}, "assignedById": responsible,
		fPassport: p.fileField(id*10+1, "passport"), fEGRN: p.fileField(id*10+2, "egrn"), fAccount: "12 345",
	}
	for k, v := range extra {
		d[k] = v
	}
	p.deals = append(p.deals, d)
}

func (p *fakePortal) count(method string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[method]
}

func (p *fakePortal) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimSuffix(r.URL.Path, "/")
	method := strings.TrimSuffix(path[strings.LastIndex(path, "/")+1:], ".json")
	p.mu.Lock()
	p.calls[method]++
	p.mu.Unlock()

	if method == "crm.controller.item.getFile" {
		switch r.URL.Query().Get("token") {
		case "passport":
			w.Header().Set("Content-Type", "image/jpeg")
			io.WriteString(w, photoMarker)
		case "egrn":
			w.Header().Set("Content-Type", "application/pdf")
			io.WriteString(w, pdfMarker)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return
	}

	var params map[string]any
	_ = json.NewDecoder(r.Body).Decode(&params)
	var body any
	switch method {
	case "crm.item.list":
		filter, _ := params["filter"].(map[string]any)
		sel, _ := params["select"].([]any)
		var rows []any
		deals := p.deals
		if order, _ := params["order"].(map[string]any); order["id"] == "DESC" {
			deals = nil
			for i := len(p.deals) - 1; i >= 0; i-- {
				deals = append(deals, p.deals[i])
			}
		}
		for _, d := range deals {
			if st, ok := filter["stageId"]; ok && d["stageId"] != st {
				continue
			}
			if sts, ok := filter["@stageId"].([]any); ok {
				found := false
				for _, st := range sts {
					found = found || d["stageId"] == st
				}
				if !found {
					continue
				}
			}
			if ids, ok := filter["@id"].([]any); ok {
				found := false
				for _, id := range ids {
					found = found || int(id.(float64)) == d["id"]
				}
				if !found {
					continue
				}
			}
			if len(sel) == 1 && sel[0] == "*" {
				rows = append(rows, d)
			} else {
				rows = append(rows, map[string]any{"id": d["id"], "title": d["title"], "movedTime": d["movedTime"]})
			}
		}
		body = map[string]any{"result": map[string]any{"items": rows}, "total": len(rows)}
	case "crm.contact.get":
		id := int(params["id"].(float64))
		var emails []any
		if p.email != "" {
			emails = []any{map[string]any{"VALUE": p.email, "VALUE_TYPE": "HOME"}}
		}
		body = map[string]any{"result": map[string]any{
			"ID": id, "NAME": p.contact[1], "SECOND_NAME": p.contact[2], "LAST_NAME": p.contact[0], "EMAIL": emails,
		}}
	default:
		w.WriteHeader(http.StatusBadRequest)
		body = map[string]any{"error": "ERROR_METHOD_NOT_FOUND", "error_description": "нет в моке: " + method}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(body)
}

// fakeOCR — распознавание без сети: паспорт и текстовый слой PDF.
type fakeOCR struct {
	mu        sync.Mutex
	down      bool  // /health не отвечает
	failCalls error // ошибка распознавания
	person    docs.Person
	mrz       docs.Person // MRZ паспорта (нулевое — нет)
	calls     int
	// scanText — PDF выписки без текстового слоя: OCR возвращает этот текст.
	scanText string
}

func (o *fakeOCR) Health(context.Context) ([]string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.down {
		return nil, docs.ErrServiceUnavailable
	}
	return []string{"passport", "pdf", "tesseract"}, nil
}

func (o *fakeOCR) RecognizePassport(context.Context, []byte) ([]docs.PassportResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls++
	if o.failCalls != nil {
		return nil, o.failCalls
	}
	return []docs.PassportResult{{Person: o.person, MRZ: o.mrz, DocType: "INTPASSPORT_2011"}}, nil
}

func (o *fakeOCR) ExtractPDFText(context.Context, []byte) ([]string, error) {
	if o.scanText != "" {
		return []string{""}, nil
	}
	return []string{egrnText}, nil
}

func (o *fakeOCR) RecognizeText(context.Context, []byte) ([]string, error) {
	return []string{o.scanText}, nil
}

// fakeFallback — запасной OCR: считает вызовы.
type fakeFallback struct {
	text  string
	calls int
}

func (f *fakeFallback) RecognizeText(context.Context, []byte) ([]string, error) {
	f.calls++
	return []string{f.text}, nil
}
func (f *fakeFallback) Name() string { return "paddle" }
func (o *fakeOCR) Name() string      { return "fake" }

// recorder — CRMWriter, записывающий вызовы, и UserAdmin поверх настоящего
// клиента IPEYE (мок API): запоминает пароли, чтобы проверить, что письмо
// уходит со свежим паролем.
type recorder struct {
	mu         sync.Mutex
	users      actions.UserAdmin
	passwords  []string
	emails     []actions.Email
	comments   []string
	moves      []string
	todos      []actions.Todo
	completed  []int64
	onPassword func()
	emailErr   error
	moveErr    error
}

func (r *recorder) ChangePassword(ctx context.Context, login, password string) error {
	r.mu.Lock()
	r.passwords = append(r.passwords, password)
	cb := r.onPassword
	r.mu.Unlock()
	err := r.users.ChangePassword(ctx, login, password)
	if cb != nil {
		cb()
	}
	return err
}

func (r *recorder) DeletePseudoUser(ctx context.Context, login string) error {
	return r.users.DeletePseudoUser(ctx, login)
}

func (r *recorder) CreateTodo(_ context.Context, t actions.Todo) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.todos = append(r.todos, t)
	return int64(700 + len(r.todos)), nil
}

func (r *recorder) CompleteTodo(_ context.Context, _, todoID int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.completed = append(r.completed, todoID)
	return nil
}

func (r *recorder) MoveStage(_ context.Context, dealID int64, stage string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.moveErr != nil {
		return r.moveErr
	}
	r.moves = append(r.moves, stage)
	return nil
}

func (r *recorder) AddTimelineComment(_ context.Context, _ int64, text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.comments = append(r.comments, text)
	return nil
}

func (r *recorder) SendEmail(_ context.Context, m actions.Email) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.emailErr != nil {
		return r.emailErr
	}
	r.emails = append(r.emails, m)
	return nil
}

type harness struct {
	t      *testing.T
	portal *fakePortal
	ocr    *fakeOCR
	rec    *recorder
	dbPath string
	dir    *houses.Directory
	mode   string
	now    time.Time
	log    *strings.Builder
	pw     int // счётчик паролей — общий для «перезапусков»
	// fallback — запасной OCR (nil — не настроен).
	fallback docs.TextRecognizer
	// ip — мок API IPEYE; группа дома h0001 — id 512 (камеры v12-1, v12-2).
	ip *ipeyetest.Server
	// lk — веб-ЛК: задан — создание и права через LKProvisioner, иначе делом сотруднику.
	lk actions.LKAdmin
	// fragmentStage — pass_stage формы «фрагмент видеозаписи».
	fragmentStage string
	// liveDeals — сделки живого режима; nil — все сделки тестов (1…999).
	liveDeals map[int64]bool
}

func newHarness(t *testing.T) *harness {
	h := &harness{
		t:      t,
		portal: newFakePortal(t),
		ocr:    &fakeOCR{person: docs.Person{Last: "Пробная", First: "Анна", Middle: "Сергеевна"}},
		rec:    &recorder{},
		dbPath: filepath.Join(t.TempDir(), "state.db"),
		dir: houses.New([]houses.House{
			{ID: "h0001", City: "Тестоград", Street: "ул. Вымышленная", House: "12", Cameras: true, CamerasVerified: true,
				IPEYEGroup: "grp-12", IPEYEGroupIDs: []int64{512}, LoginPrefix: "vym12"},
			{ID: "h0002", City: "Тестоград", Street: "ул. Пробная", House: "3", Cameras: true, CamerasVerified: true, LoginPrefix: "prob3"},
			{ID: "h0003", City: "Тестоград", Street: "ул. Учебная", House: "5", CamerasVerified: true, LoginPrefix: "uch5"},
			{ID: "h0004", City: "Тестоград", Street: "ул. Учебная", House: "7", Cameras: true, IPEYEGroup: "grp-7", IPEYEGroupIDs: []int64{507}, LoginPrefix: "uch7"},
		}),
		mode: config.ModeLive, // CRM — записывающий фейк, IPEYE — мок API
		now:  time.Date(2026, 10, 21, 10, 0, 0, 0, time.UTC),
		log:  &strings.Builder{},
		ip:   ipeyetest.New(t),
		// В тестах у форм разные стадии — видно, что стадия берётся из формы.
		fragmentStage: "C5:FRAGMENT_SENT",
	}
	h.ip.Groups = []ipeyetest.Group{{ID: 507, Name: "grp-7"}, {ID: 512, Name: "grp-12"}, {ID: 900, Name: "Чужой дом"}}
	h.ip.Devices = []ipeyetest.Device{
		{Devcode: "v7-1", Name: "Учебная 7", Group: 507},
		{Devcode: "v12-1", Name: "Вымышленная 12, подъезд 1", Group: 512},
		{Devcode: "v12-2", Name: "Вымышленная 12, двор", Group: 512},
		{Devcode: "x-1", Name: "Чужой дом", Group: 900},
	}
	// Повторная заявка по умолчанию: псевдопользователь жильца уже есть, права верные.
	h.resident("vym12_kv45", ipeyetest.Watch(), "v12-1", "v12-2")
	return h
}

// resident заводит псевдопользователя с правами на камеры.
func (h *harness) resident(login string, rights map[string]bool, devcodes ...string) int64 {
	id := h.ip.AddUser(login)
	h.ip.Grant(id, rights, devcodes...)
	return id
}

// dropResident убирает псевдопользователя (заявка нового жильца).
func (h *harness) dropResident(login string) {
	for i, u := range h.ip.Users {
		if u.Login == login {
			h.ip.Revoke(u.ID)
			h.ip.Users = append(h.ip.Users[:i], h.ip.Users[i+1:]...)
			return
		}
	}
}

// patchedPasswords — пароли, отправленные в мок IPEYE.
func (h *harness) patchedPasswords() []string {
	var out []string
	for _, p := range h.ip.Patches {
		out = append(out, p["password"].(string))
	}
	return out
}

// engine создаёт новый экземпляр сервиса на той же базе — как после перезапуска.
func (h *harness) engine() (*Engine, *store.Store) {
	h.t.Helper()
	st, err := store.Open(h.dbPath)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { st.Close() })
	client, err := bitrix.New(h.portal.srv.URL+"/rest/1/"+testSecret+"/", bitrix.Options{
		RateLimitRPS: 1000, RateLimitBurst: 1000, MaxAttempts: 1, RetryBaseDelay: time.Millisecond,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		h.t.Fatal(err)
	}
	tmpl, err := messages.Load(filepath.Join("..", "..", "templates"))
	if err != nil {
		h.t.Fatal(err)
	}
	lk := requests.NewLookup([]bitrix.FieldMeta{
		{Code: fAccount, Type: "string"}, {Code: fCity, Type: "string"}, {Code: fStreet, Type: "string"},
		{Code: fHouse, Type: "string"}, {Code: fFlat, Type: "string"}, {Code: fLogin, Type: "string"},
	}, nil)
	logger := slog.New(slog.NewJSONHandler(h.log, nil))
	ipc, err := ipeye.New(ipeye.Options{
		BaseURL: h.ip.BaseURL(), Login: ipeyetest.Login, Password: ipeyetest.Password,
		RateLimitRPS: 1000, RateLimitBurst: 1000, MaxAttempts: 1, Live: true,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		h.t.Fatal(err)
	}
	h.rec.users = ipc
	var crm actions.CRMWriter = h.rec
	var users actions.UserAdmin = h.rec
	if h.mode == config.ModeShadow {
		crm, users = actions.ShadowCRM{Log: logger}, actions.ShadowUsers{Log: logger}
	}
	newProv := func(crm actions.CRMWriter, users actions.UserAdmin, shadow bool) actions.Provisioner {
		prov := actions.TodoProvisioner{CRM: crm, Users: users, Templates: tmpl, Deadline: 24 * time.Hour,
			Now: func() time.Time { return h.now }, MaskLogin: shadow}
		if h.lk == nil {
			return prov
		}
		return actions.LKProvisioner{LK: h.lk, Fallback: prov, Shadow: shadow, Log: logger,
			NewPassword: func() (string, error) { return "Init-pw", nil }}
	}
	provisioner := newProv(crm, users, h.mode == config.ModeShadow)
	shadowCRM := actions.ShadowCRM{Log: logger}
	shadowProv := newProv(shadowCRM, actions.ShadowUsers{Log: logger}, true)
	live := h.liveDeals
	if live == nil {
		live = map[int64]bool{}
		for id := int64(1); id < 1000; id++ {
			live[id] = true
		}
	}
	e, err := New(Options{
		Mode:         h.mode,
		CategoryID:   5,
		SourceStages: []string{"C5:NEW"},
		Forms: []Form{
			{ID: "ipeye_access", Title: requests.NewTitleMatcher([]string{"Заполнение CRM-формы", "IPEYE"}),
				ServiceName: "постоянный доступ к архиву", PassStage: "C5:FINAL_INVOICE", RequireAccount: true},
			{ID: "video_fragment", Title: requests.NewTitleMatcher([]string{"Заполнение CRM-формы", "фрагмента видеозаписи"}),
				ServiceName: "фрагмент видеозаписи", PassStage: h.fragmentStage, RequireAccount: true,
				ArchiveNotice: "Архив хранится 7 суток, поторопитесь."},
		},
		ReviewStage:             "C5:UC_10SFAP",
		DocumentsStage:          "C5:WAIT_DOCS",
		ResidentReasons:         config.DefaultReasonGroups().Resident,
		ResidentEmailInterval:   24 * time.Hour,
		UnsupportedEmailDomains: []string{"gmail.com", "googlemail.com"},
		Fields: Fields{Passport: fPassport, EGRN: fEGRN, Account: fAccount, City: fCity,
			Streets: []string{fStreet}, House: fHouse, Flat: fFlat, Login: fLogin},
		MaxFileBytes:      1 << 20,
		Check:             docs.DefaultCheckConfig(),
		MaxAttempts:       3,
		RetryBase:         time.Minute,
		RetryMax:          time.Hour,
		UserCheckInterval: 2 * time.Minute,
		RemindAfter:       24 * time.Hour,
		RemindEvery:       24 * time.Hour,
		LiveDeals:         live,
	}, Deps{
		Portal:            client,
		Lookup:            lk,
		Proc:              &docs.Processor{Passport: h.ocr, PDF: h.ocr, OCR: h.ocr, Fallback: h.fallback},
		OCR:               h.ocr,
		Store:             st,
		Houses:            func() (*houses.Directory, error) { return h.dir, nil },
		IPEYE:             ipc,
		Provisioner:       provisioner,
		CRM:               crm,
		ShadowProvisioner: shadowProv,
		ShadowCRM:         shadowCRM,
		Templates:         tmpl,
		Log:               logger,
		Now:               func() time.Time { return h.now },
		NewPassword:       func() (string, error) { h.pw++; return fmt.Sprintf("Pw-%03d-", h.pw), nil },
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return e, st
}

func (h *harness) cycle(e *Engine) Summary {
	h.t.Helper()
	sum, err := e.Cycle(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	return sum
}

func get(t *testing.T, st *store.Store, id int64) store.Request {
	t.Helper()
	r, ok, err := st.Get(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("заявка %d: ok=%v err=%v", id, ok, err)
	}
	return r
}

func TestPollerFindsOnlyIPEYEDealsAndPasses(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", nil)
	h.portal.addDeal(2, "C5:WON", nil) // другая стадия
	h.portal.deals = append(h.portal.deals, map[string]any{"id": 3, "title": keysTitle, "categoryId": 5, "stageId": "C5:NEW"})
	e, st := h.engine()

	sum := h.cycle(e)
	if sum.Candidates != 1 || sum.Processed != 1 || sum.ByStatus[store.StatusDone] != 1 {
		t.Fatalf("итог цикла: %+v", sum)
	}
	r := get(t, st, 1)
	if r.Status != store.StatusDone || r.Verdict != "PASS" || r.HouseID != "h0001" || len(r.Reasons) != 0 || r.UserResult != store.UserExisting {
		t.Fatalf("заявка: %+v", r)
	}
	if _, ok, _ := st.Get(context.Background(), 3); ok {
		t.Fatal("заявка на ключи попала в базу")
	}
	// Повторная заявка: пароль сменён через API, письмо с ним же, дела нет.
	rec := h.rec
	if pw := h.patchedPasswords(); len(pw) != 1 || pw[0] != rec.passwords[0] {
		t.Fatalf("смена пароля в IPEYE: %v / %v", pw, rec.passwords)
	}
	if len(rec.emails) != 1 || !strings.Contains(rec.emails[0].Body, rec.passwords[0]) ||
		!strings.Contains(rec.emails[0].Body, "vym12_kv45") || rec.emails[0].To != "anna@example.test" {
		t.Fatalf("письмо: %+v", rec.emails)
	}
	if len(rec.moves) != 1 || rec.moves[0] != "C5:FINAL_INVOICE" || len(rec.comments) != 0 || len(rec.todos) != 0 || len(rec.completed) != 0 {
		t.Fatalf("стадии/комментарии/дела: %v %v %v", rec.moves, rec.comments, rec.todos)
	}

	// Повторный прогон — ничего не делается повторно (и IPEYE не читается: нечего).
	members := h.ip.Count("GET /users/members")
	sum = h.cycle(e)
	if sum.AlreadyDone != 1 || sum.Processed != 0 || len(rec.passwords) != 1 || len(rec.emails) != 1 || len(rec.moves) != 1 {
		t.Fatalf("повторный прогон: %+v passwords=%d emails=%d moves=%d", sum, len(rec.passwords), len(rec.emails), len(rec.moves))
	}
	if h.ip.Count("GET /users/members") != members {
		t.Fatal("IPEYE читается без заявок, которым он нужен")
	}
	// И после «перезапуска» — тоже.
	e2, _ := h.engine()
	h.cycle(e2)
	if len(rec.passwords) != 1 || len(rec.emails) != 1 || len(rec.moves) != 1 {
		t.Fatal("после перезапуска действия повторились")
	}
	// Ни логина, ни пароля, ни email в логе.
	for _, secret := range []string{"12345", "vym12_kv45", rec.passwords[0], "anna@example.test", "Пробная"} {
		if strings.Contains(h.log.String(), secret) {
			t.Fatalf("в логе ПДн или секрет: %q", secret)
		}
	}
}

// Паспорт не подтверждён ни MRZ, ни контактом: несовпадение с правообладателем —
// owner_uncertain, заявку смотрит сотрудник (комментарий и дело), письма жильцу нет.
func TestOwnerMismatchUnconfirmedGoesToStaff(t *testing.T) {
	h := newHarness(t)
	h.ocr.person = docs.Person{Last: "Другой", First: "Пётр", Middle: "Ильич"}
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	h.cycle(e)
	r := get(t, st, 1)
	if r.Status != store.StatusDone || r.Verdict != "REVIEW" || !contains(r.Reasons, ReasonOwnerUncertain) ||
		contains(r.Reasons, ReasonOwnerMismatch) || r.Route != store.RouteStaff {
		t.Fatalf("заявка: %+v", r)
	}
	if len(h.rec.passwords) != 0 || len(h.rec.emails) != 0 {
		t.Fatal("при REVIEW не должно быть смены пароля и письма")
	}
	if len(h.rec.todos) != 1 || !strings.Contains(h.rec.todos[0].Title, "Проверить заявку № 1") || h.rec.todos[0].ResponsibleID != responsible {
		t.Fatalf("дело сотруднику: %+v", h.rec.todos)
	}
	if len(h.rec.comments) != 1 || !strings.Contains(h.rec.comments[0], "не совпал с правообладателями") {
		t.Fatalf("комментарий: %q", h.rec.comments)
	}
	if len(h.rec.moves) != 1 || h.rec.moves[0] != "C5:UC_10SFAP" {
		t.Fatalf("стадия: %v", h.rec.moves)
	}
}

// Решение PASS/REVIEW: дом не найден, дом без группы IPEYE, источник адреса.
func TestDecide(t *testing.T) {
	h := newHarness(t)
	ok := docs.CheckResult{Verdict: docs.VerdictPass}
	base := decisionInput{Check: ok, Account: "1", RequireAccount: true, HasContact: true, HasEmail: true, Houses: h.dir, MaxDist: 2}

	in := base
	in.EGRNAddress = docs.ParseAddress("г. Тестоград, ул. Пробная, д. 3, кв. 1")
	if d := decide(in); d.Verdict != docs.VerdictReview || !contains(d.Reasons, ReasonHouseNoGroup) || d.House.ID != "h0002" {
		t.Fatalf("без группы: %+v", d)
	}
	in.EGRNAddress = docs.ParseAddress("г. Тестоград, ул. Учебная, д. 5, кв. 1")
	if d := decide(in); !contains(d.Reasons, ReasonHouseNoCameras) || contains(d.Reasons, ReasonHouseNoGroup) || d.House.ID != "h0003" {
		t.Fatalf("без камер: %+v", d)
	}
	in.EGRNAddress = docs.ParseAddress("г. Тестоград, ул. Учебная, д. 7, кв. 1")
	if d := decide(in); d.Verdict != docs.VerdictReview || !contains(d.Reasons, ReasonHouseCamerasUnverified) || len(d.Reasons) != 1 {
		t.Fatalf("камеры не подтверждены: %+v", d)
	}
	in.EGRNAddress = docs.ParseAddress("г. Тестоград, ул. Несуществующая, д. 99, кв. 1")
	if d := decide(in); !contains(d.Reasons, ReasonHouseNotFound) || contains(d.Reasons, ReasonHouseNoGroup) {
		t.Fatalf("не найден: %+v", d)
	}
	in.EGRNAddress = docs.ParseAddress("г. Тестоград, ул. Вымышленная, д. 12, кв. 1")
	if d := decide(in); d.Verdict != docs.VerdictPass || d.AddrSource != addrFromEGRN || d.House.ID != "h0001" {
		t.Fatalf("PASS по ЕГРН: %+v", d)
	}
	// Адрес формы важнее адреса ЕГРН.
	in.FormAddress = docs.AddressFromParts("Тестоград", "Пробная", "3", "1")
	if d := decide(in); d.AddrSource != addrFromForm || d.House.ID != "h0002" {
		t.Fatalf("адрес формы: %+v", d)
	}
	// Нет лицевого счёта, нет email.
	in = base
	in.EGRNAddress = docs.ParseAddress("г. Тестоград, ул. Вымышленная, д. 12, кв. 1")
	in.Account, in.HasEmail = "", false
	if d := decide(in); !contains(d.Reasons, ReasonNoAccount) || !contains(d.Reasons, ReasonNoEmail) {
		t.Fatalf("нет счёта/email: %+v", d)
	}
	// Нет адреса нигде.
	in = base
	if d := decide(in); !contains(d.Reasons, ReasonHouseUnknown) {
		t.Fatalf("нет адреса: %+v", d)
	}
	// Выписки нет, приложен другой документ или выписку не удалось прочитать, а адреса в форме нет:
	// причин по дому нет, даже если в приложенном файле нашёлся адрес.
	for _, r := range []string{docs.ReasonEGRNMissing, docs.ReasonEGRNWrongDocument, docs.ReasonEGRNNotRecognized} {
		in = base
		in.Check = docs.CheckResult{Verdict: docs.VerdictReview, Reasons: []string{r}}
		in.EGRNAddress = docs.ParseAddress("г. Тестоград, ул. Неизвестная, д. 99, кв. 1")
		d := decide(in)
		if len(d.Reasons) != 1 || d.Reasons[0] != ReasonCode(r) || d.AddrSource != "" {
			t.Fatalf("%s без адреса в форме: %+v", r, d)
		}
		if !residentOnly(d.Reasons, map[string]bool{ReasonEGRNMissing: true, ReasonEGRNWrongDocument: true, ReasonEGRNNotRecognized: true}) {
			t.Fatalf("%s: заявка ушла бы сотруднику", r)
		}
		// Адрес в форме есть — дом ищется по нему, и причины по дому остаются.
		in.FormAddress = docs.ParseAddress("г. Тестоград, ул. Неизвестная, д. 99")
		if d := decide(in); !contains(d.Reasons, ReasonHouseNotFound) {
			t.Fatalf("%s с адресом формы: %+v", r, d)
		}
	}
	// Корпус потерян — ближайший дом не берётся.
	in = base
	in.FormAddress = docs.ParseAddress("г. Тестоград, ул. Вымышленная, д. 12к")
	if d := decide(in); !contains(d.Reasons, ReasonHouseAddressAmbiguous) || d.House.ID != "" || contains(d.Reasons, ReasonHouseNotFound) {
		t.Fatalf("корпус потерян: %+v", d)
	}
	// Причины docs.Check переводятся в коды.
	in = base
	in.Check = docs.CheckResult{Verdict: docs.VerdictReview, Reasons: []string{docs.ReasonOwnerMismatch, docs.ReasonAddressNotFound}}
	if d := decide(in); !contains(d.Reasons, ReasonOwnerMismatch) || !contains(d.Reasons, ReasonAddressNotFound) || contains(d.Reasons, ReasonHouseUnknown) {
		t.Fatalf("коды docs: %+v", d)
	}
}

func TestFormAddressMismatchWithEGRN(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", map[string]any{fCity: "Тестоград", fStreet: "ул. Вымышленная", fHouse: "12", fFlat: "46"})
	e, st := h.engine()
	h.cycle(e)
	r := get(t, st, 1)
	if r.Verdict != "REVIEW" || !contains(r.Reasons, ReasonAddressMismatch) {
		t.Fatalf("заявка: %+v", r)
	}
}

func TestOCRUnavailableKeepsDealInQueue(t *testing.T) {
	h := newHarness(t)
	h.ocr.down = true
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	sum := h.cycle(e)
	if sum.WaitingOCR != 1 || sum.Processed != 0 {
		t.Fatalf("итог: %+v", sum)
	}
	if r := get(t, st, 1); r.Status != store.StatusNew || r.Verdict != "" {
		t.Fatalf("заявка должна остаться в очереди: %+v", r)
	}
	if h.portal.count("crm.controller.item.getFile") != 0 {
		t.Fatal("без OCR файлы скачивать незачем")
	}

	// OCR поднялся, но падает на распознавании — это ретрай, а не REVIEW.
	h.ocr.down = false
	h.ocr.failCalls = docs.ErrServiceUnavailable
	h.cycle(e)
	r := get(t, st, 1)
	if r.Status != store.StatusFailed || r.ResumeStatus != store.StatusChecking || r.Verdict != "" || r.NextAttemptAt.IsZero() {
		t.Fatalf("после сбоя OCR: %+v", r)
	}
	// Повтор не раньше срока.
	if sum := h.cycle(e); sum.Deferred != 1 || sum.Processed != 0 {
		t.Fatalf("до срока: %+v", sum)
	}
	// Срок прошёл, OCR в порядке — PASS.
	h.ocr.failCalls = nil
	h.now = r.NextAttemptAt.Add(time.Second)
	h.cycle(e)
	if r := get(t, st, 1); r.Status != store.StatusDone || r.Verdict != "PASS" {
		t.Fatalf("после восстановления: %+v", r)
	}
}

func TestRecognitionErrorsExhaustToReview(t *testing.T) {
	h := newHarness(t)
	h.ocr.failCalls = errors.New("сервис распознавания: HTTP 500: внутренняя ошибка")
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	for i := 0; i < 3; i++ {
		h.cycle(e)
		h.now = h.now.Add(2 * time.Hour)
	}
	r := get(t, st, 1)
	if r.Status != store.StatusDone || r.Verdict != "REVIEW" || !contains(r.Reasons, ReasonCheckFailed) {
		t.Fatalf("после всех попыток: %+v", r)
	}
	if len(h.rec.comments) != 1 || len(h.rec.moves) != 1 {
		t.Fatalf("комментарий/стадия: %d/%d", len(h.rec.comments), len(h.rec.moves))
	}
}

// Остановка (Ctrl+C) во время смены пароля: действие доводится до конца,
// письмо — после перезапуска (права сверяются заново), ровно одно и со свежим паролем.
func TestStopDuringPasswordChangeResumesWithoutDuplicates(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	ctx, cancel := context.WithCancel(context.Background())
	h.rec.onPassword = cancel
	e.Cycle(ctx)
	h.rec.onPassword = nil

	r := get(t, st, 1)
	if r.Status != store.StatusEmailing || len(h.rec.emails) != 0 || len(h.ip.Patches) != 1 {
		t.Fatalf("после остановки: %+v emails=%d patches=%d", r, len(h.rec.emails), len(h.ip.Patches))
	}
	e2, st2 := h.engine()
	h.cycle(e2)
	r = get(t, st2, 1)
	if r.Status != store.StatusDone || r.UserResult != store.UserExisting {
		t.Fatalf("после перезапуска: %+v", r)
	}
	if len(h.rec.passwords) != 2 || len(h.ip.Patches) != 2 || len(h.rec.emails) != 1 || len(h.rec.moves) != 1 {
		t.Fatalf("passwords=%d patches=%d emails=%d moves=%d", len(h.rec.passwords), len(h.ip.Patches), len(h.rec.emails), len(h.rec.moves))
	}
	// В письме — пароль последней смены, а не первый (он потерян при остановке).
	if !strings.Contains(h.rec.emails[0].Body, h.rec.passwords[1]) || strings.Contains(h.rec.emails[0].Body, h.rec.passwords[0]) {
		t.Fatal("в письме не тот пароль")
	}
	if h.patchedPasswords()[1] != h.rec.passwords[1] {
		t.Fatal("в IPEYE не тот пароль, что в письме")
	}
}

// Падение процесса посреди отправки письма (журнал: started без done) —
// письмо автоматически не повторяется.
func TestCrashDuringEmailIsNotRepeated(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	ctx := context.Background()
	// Состояние, которое оставил бы упавший процесс.
	r, _ := st.Create(ctx, 1, h.mode, "ipeye_access")
	r.Status, r.Verdict, r.HouseID = store.StatusEmailing, "PASS", "h0001"
	if err := st.Save(ctx, &r); err != nil {
		t.Fatal(err)
	}
	st.StartAction(ctx, 1, store.StatusSettingPassword, h.mode)
	st.FinishAction(ctx, 1, store.StatusSettingPassword, "")
	st.StartAction(ctx, 1, store.StatusEmailing, h.mode)

	h.cycle(e)
	r = get(t, st, 1)
	if r.Status != store.StatusFailed || !r.NextAttemptAt.IsZero() || !contains(r.Reasons, ReasonAmbiguousAction) {
		t.Fatalf("заявка: %+v", r)
	}
	if len(h.rec.emails) != 0 || len(h.rec.moves) != 0 {
		t.Fatal("письмо или стадия после неоднозначного письма")
	}
	// И в следующих циклах — тоже нет.
	h.now = h.now.Add(24 * time.Hour)
	h.cycle(e)
	if len(h.rec.emails) != 0 {
		t.Fatal("письмо повторено")
	}
}

// Ошибка отправки письма без гарантии «не отправлено» — неоднозначна.
func TestEmailErrorIsAmbiguousUnlessNotApplied(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", nil)
	h.portal.addDeal(2, "C5:NEW", map[string]any{fAccount: "777", fLogin: "vym12_kv777"})
	h.resident("vym12_kv777", ipeyetest.Watch(), "v12-1", "v12-2")
	h.rec.emailErr = errors.New("таймаут")
	e, st := h.engine()
	e.opts.Limit = 1 // сначала только сделка 2 (новые первыми)
	h.cycle(e)
	if r := get(t, st, 2); r.Status != store.StatusFailed || !r.NextAttemptAt.IsZero() {
		t.Fatalf("неоднозначная ошибка: %+v", r)
	}
	h.rec.emailErr = actionsNotApplied()
	h.cycle(e)
	r := get(t, st, 1)
	if r.Status != store.StatusFailed || r.NextAttemptAt.IsZero() || r.ResumeStatus != store.StatusEmailing {
		t.Fatalf("ErrNotApplied — повтор по расписанию: %+v", r)
	}
	h.rec.emailErr = nil
	h.now = r.NextAttemptAt.Add(time.Second)
	h.cycle(e)
	if r := get(t, st, 1); r.Status != store.StatusDone || len(h.rec.emails) != 1 {
		t.Fatalf("после повтора: %+v emails=%d passwords=%d", r, len(h.rec.emails), len(h.rec.passwords))
	}
	// Смена пароля: сделка 2, сделка 1 до ошибки письма и снова перед повтором письма.
	if len(h.rec.passwords) != 3 || len(h.ip.Patches) != 3 {
		t.Fatalf("passwords=%d patches=%d", len(h.rec.passwords), len(h.ip.Patches))
	}
}

func actionsNotApplied() error {
	return errors.Join(actions.ErrNotApplied, errors.New("отказ валидации"))
}

func TestShadowModeRendersPlaceholders(t *testing.T) {
	h := newHarness(t)
	h.mode = config.ModeShadow
	h.portal.addDeal(1, "C5:NEW", nil)
	h.portal.addDeal(2, "C5:NEW", map[string]any{fLogin: "vym12_kv99"}) // новый жилец (другая квартира) — дело сотруднику
	e, st := h.engine()
	h.cycle(e)
	r := get(t, st, 1)
	if r.Status != store.StatusDone || r.Verdict != "PASS" || r.UserResult != store.UserExisting {
		t.Fatalf("заявка: %+v", r)
	}
	if r := get(t, st, 2); r.Status != store.StatusWaitingUser || r.UserResult != store.UserRequested || r.RequestRef != "todo:0" {
		t.Fatalf("новая заявка: %+v", r)
	}
	if len(h.ip.Patches) != 0 || len(h.ip.Deletes) != 0 {
		t.Fatal("теневой режим изменил IPEYE")
	}
	logText := h.log.String()
	if !strings.Contains(logText, "\\u003cпароль\\u003e") && !strings.Contains(logText, "<пароль>") {
		t.Fatal("в теневом письме нет заглушки пароля")
	}
	if !strings.Contains(logText, "v**##***##") || !strings.Contains(logText, "crm.activity.todo.add") {
		t.Fatal("в логе нет теневого дела с маскированным логином")
	}
	for _, secret := range []string{"vym12_kv45", "vym12_kv99", "anna@example.test", "Пробная", "Анна"} {
		if strings.Contains(logText, secret) {
			t.Fatalf("в логе ПДн: %q", secret)
		}
	}
	// Переход в live начинает заявку заново.
	h.mode = config.ModeLive
	e2, st2 := h.engine()
	h.cycle(e2)
	if r := get(t, st2, 1); r.Mode != config.ModeLive || r.Status != store.StatusDone || len(h.rec.emails) != 1 {
		t.Fatalf("после смены режима: %+v", r)
	}
}

func TestDealLeftStageStillFinishesActions(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	ctx := context.Background()
	r, _ := st.Create(ctx, 1, h.mode, "ipeye_access")
	r.Status, r.Verdict, r.Reasons = store.StatusCommenting, "REVIEW", []string{ReasonNoEmail}
	st.Save(ctx, &r)
	h.portal.deals[0]["stageId"] = "C5:PREPARATION" // сотрудник уже сдвинул сделку
	h.cycle(e)
	if r := get(t, st, 1); r.Status != store.StatusDone || len(h.rec.comments) != 1 {
		t.Fatalf("заявка: %+v", r)
	}
}

func TestReviewTemplateCoversAllCodes(t *testing.T) {
	tmpl, err := messages.Load(filepath.Join("..", "..", "templates"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range ReviewReasonCodes() {
		if !tmpl.HasReason(c) {
			t.Errorf("в templates/review_comment.txt нет формулировки для %q", c)
		}
		if ReasonLabel(c) == c {
			t.Errorf("нет подписи для %q", c)
		}
	}
	text, err := tmpl.RenderReview(messages.ReviewComment{DealID: 42, Reasons: []string{ReasonHouseNotFound, ReasonHouseNoGroup}, HouseID: "h0001"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "№ 42") || !strings.Contains(text, "справочнике домов") || !strings.Contains(text, "h0001") {
		t.Fatalf("комментарий: %s", text)
	}
	subj, body, err := tmpl.RenderEmail(messages.AccessEmail{DealID: 42, Name: "Тест", Login: "ls1", Password: "Abc234"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(subj, "42") || !strings.Contains(body, "ls1") || !strings.Contains(body, "Abc234") || !strings.Contains(body, "apps.apple.com") {
		t.Fatalf("письмо: %s\n%s", subj, body)
	}
}

func TestHTTPHandler(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", nil)
	e, _ := h.engine()
	srv := httptest.NewServer(e.HTTPHandler(30 * time.Second))
	defer srv.Close()

	resp, _ := http.Get(srv.URL + "/healthz")
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("до опроса /healthz: %d", resp.StatusCode)
	}
	resp.Body.Close()
	h.cycle(e)
	resp, _ = http.Get(srv.URL + "/healthz")
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("/healthz: %d %s", resp.StatusCode, b)
	}
	resp.Body.Close()
	resp, _ = http.Get(srv.URL + "/metrics")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{`ipeye_requests{status="done"} 1`, `ipeye_verdicts{verdict="PASS"} 1`, "ipeye_polls_total 1", "ipeye_ocr_up 1"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("/metrics без %q:\n%s", want, b)
		}
	}
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func TestDecideSeveralEGRNObjects(t *testing.T) {
	// Выписка «о правах отдельного лица»: два объекта, в справочнике — один дом.
	h := newHarness(t)
	in := decisionInput{Check: docs.CheckResult{Verdict: docs.VerdictPass}, Account: "1", HasContact: true, HasEmail: true, Houses: h.dir, MaxDist: 2}
	other := docs.ParseAddress("г. Примерск, ул. Дальняя, д. 1, кв. 1")
	known := docs.ParseAddress("г. Тестоград, ул. Вымышленная, д. 12, кв. 1")
	in.EGRNAddress, in.EGRNAddresses = other, []docs.Address{other, known}
	if d := decide(in); d.Verdict != docs.VerdictPass || d.House.ID != "h0001" {
		t.Fatalf("известный дом из двух объектов: %+v", d)
	}
	// Оба объекта не в справочнике — как обычно, по основному адресу.
	in.EGRNAddresses = []docs.Address{other, docs.ParseAddress("г. Примерск, ул. Ближняя, д. 2, кв. 2")}
	if d := decide(in); !contains(d.Reasons, ReasonAddressNotServed) {
		t.Fatalf("ни одного известного: %+v", d)
	}
}

// Адрес ЕГРН уверенно распознан, но его города нет в справочнике — egrn_address_not_served;
// город наш, а дома нет — house_not_found.
func TestDecideAddressNotServed(t *testing.T) {
	h := newHarness(t)
	base := decisionInput{Check: docs.CheckResult{Verdict: docs.VerdictPass}, Account: "1", RequireAccount: true,
		HasContact: true, HasEmail: true, Houses: h.dir, MaxDist: 2}
	cases := []struct {
		name       string
		egrn, form docs.Address
		want, not  string
	}{
		{"чужой_город", docs.ParseAddress("г. Примерск, ул. Дальняя, д. 1, кв. 1"), docs.Address{},
			ReasonAddressNotServed, ReasonHouseNotFound},
		{"чужой_город_микрорайон", docs.ParseAddress("г. Примерск, мкр. 5, д. 1, кв. 1"), docs.Address{},
			ReasonAddressNotServed, ReasonHouseNotFound},
		{"наш_город_дома_нет", docs.ParseAddress("г. Тестоград, ул. Несуществующая, д. 99, кв. 1"), docs.Address{},
			ReasonHouseNotFound, ReasonAddressNotServed},
		{"нет_города", docs.ParseAddress("ул. Дальняя, д. 1, кв. 1"), docs.Address{},
			ReasonHouseNotFound, ReasonAddressNotServed},
		{"нет_улицы", docs.ParseAddress("г. Примерск, д. 1, кв. 1"), docs.Address{},
			ReasonHouseNotFound, ReasonAddressNotServed},
		// Дом взят из формы — выписка тут ни при чём.
		{"адрес_из_формы", docs.ParseAddress("г. Примерск, ул. Дальняя, д. 1, кв. 1"),
			docs.AddressFromParts("Примерск", "Дальняя", "1", "1"), ReasonHouseNotFound, ReasonAddressNotServed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := base
			in.EGRNAddress, in.FormAddress = c.egrn, c.form
			d := decide(in)
			if !contains(d.Reasons, c.want) || contains(d.Reasons, c.not) {
				t.Fatalf("причины: %v, нужна %s без %s", d.Reasons, c.want, c.not)
			}
		})
	}
}

func TestScanWithoutOwnersUsesFallbackOCR(t *testing.T) {
	// Скан выписки: основной OCR не прочитал раздел правообладателей, запасной — прочитал.
	h := newHarness(t)
	h.ocr.scanText = egrnText[:strings.Index(egrnText, "Раздел 2")]
	fb := &fakeFallback{text: egrnText}
	h.fallback = fb
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	h.cycle(e)
	if r := get(t, st, 1); r.Verdict != "PASS" || fb.calls != 1 {
		t.Fatalf("заявка: %+v, вызовов запасного OCR %d", r, fb.calls)
	}

	// Всё найдено основным OCR — запасной не вызывается.
	h2 := newHarness(t)
	h2.ocr.scanText = egrnText
	fb2 := &fakeFallback{text: egrnText}
	h2.fallback = fb2
	h2.portal.addDeal(1, "C5:NEW", nil)
	e2, st2 := h2.engine()
	h2.cycle(e2)
	if r := get(t, st2, 1); r.Verdict != "PASS" || fb2.calls != 0 {
		t.Fatalf("заявка: %+v, вызовов запасного OCR %d", r, fb2.calls)
	}
}

func TestDecideRequireAccount(t *testing.T) {
	h := newHarness(t)
	in := decisionInput{Check: docs.CheckResult{Verdict: docs.VerdictPass}, HasContact: true, HasEmail: true,
		Houses: h.dir, MaxDist: 2, EGRNAddress: docs.ParseAddress("г. Тестоград, ул. Вымышленная, д. 12, кв. 1")}
	in.RequireAccount = true
	if d := decide(in); !contains(d.Reasons, ReasonNoAccount) {
		t.Fatalf("require_account=true: %+v", d)
	}
	in.RequireAccount = false
	if d := decide(in); contains(d.Reasons, ReasonNoAccount) || d.Verdict != docs.VerdictPass {
		t.Fatalf("require_account=false: %+v", d)
	}
}
