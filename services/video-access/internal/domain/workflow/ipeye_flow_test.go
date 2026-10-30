package workflow

import (
	"context"

	"bitrix-auto/services/video-access/internal/domain/ipeye"
	"bitrix-auto/services/video-access/internal/domain/requests"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/ipeye/ipeyetest"
)

// Выдача доступа через IPEYE: новый жилец, ожидание, сверка прав, напоминания.
// Все логины и адреса выдуманы.

// Новый жилец: дело ответственному, ожидание; сотрудник создал пользователя —
// пароль, письмо, дело закрыто, стадия «Включено в ПД».
func TestNewUserWaitsForEmployee(t *testing.T) {
	h := newHarness(t)
	h.dropResident("vym12_kv45")
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	sum := h.cycle(e)
	r := get(t, st, 1)
	if r.Status != requests.StatusWaitingUser || r.UserResult != requests.UserRequested || r.RequestRef != "todo:701" ||
		!r.NextAttemptAt.Equal(h.now.Add(2*time.Minute)) || sum.ByStatus[requests.StatusWaitingUser] != 1 {
		t.Fatalf("ожидание: %+v %+v", r, sum)
	}
	if len(h.rec.todos) != 1 {
		t.Fatalf("дело: %+v", h.rec.todos)
	}
	todo := h.rec.todos[0]
	if todo.ResponsibleID != responsible || todo.DealID != 1 || !todo.Deadline.Equal(h.now.Add(24*time.Hour)) ||
		!strings.Contains(todo.Title, "№ 1") || !strings.Contains(todo.Description, "vym12_kv45") ||
		!strings.Contains(todo.Description, "в группе grp-12") || !strings.Contains(todo.Description, "Логин заявителя") {
		t.Fatalf("дело: %+v", todo)
	}
	if len(h.rec.passwords) != 0 || len(h.rec.emails) != 0 || len(h.rec.moves) != 0 {
		t.Fatal("до появления пользователя — ни пароля, ни письма, ни стадии")
	}

	// До срока проверки IPEYE не читается.
	members := h.ip.Count("GET /users/members")
	h.now = h.now.Add(time.Minute)
	if sum := h.cycle(e); sum.WaitingUser != 1 || sum.Processed != 0 || h.ip.Count("GET /users/members") != members {
		t.Fatalf("до срока: %+v", sum)
	}
	// Срок прошёл, пользователя всё ещё нет — ждём дальше, второго дела нет.
	h.now = h.now.Add(2 * time.Minute)
	h.cycle(e)
	if r := get(t, st, 1); r.Status != requests.StatusWaitingUser || len(h.rec.todos) != 1 {
		t.Fatalf("всё ещё ждём: %+v todos=%d", r, len(h.rec.todos))
	}

	// Сотрудник создал пользователя с верными правами.
	h.resident("vym12_kv45", ipeyetest.Watch(), "v12-1", "v12-2")
	h.now = h.now.Add(3 * time.Minute)
	h.cycle(e)
	r = get(t, st, 1)
	if r.Status != requests.StatusDone || r.UserResult != requests.UserRequested || r.Verdict != "PASS" {
		t.Fatalf("после создания: %+v", r)
	}
	if pw := h.patchedPasswords(); len(pw) != 1 || len(h.rec.emails) != 1 || !strings.Contains(h.rec.emails[0].Body, pw[0]) {
		t.Fatalf("пароль/письмо: %v %d", pw, len(h.rec.emails))
	}
	if len(h.rec.completed) != 1 || h.rec.completed[0] != 701 || len(h.rec.moves) != 1 || h.rec.moves[0] != "C5:FINAL_INVOICE" {
		t.Fatalf("дело закрыто/стадия: %v %v", h.rec.completed, h.rec.moves)
	}
	// Перезапуск — второго дела и письма нет.
	e2, _ := h.engine()
	h.cycle(e2)
	if len(h.rec.todos) != 1 || len(h.rec.emails) != 1 || len(h.rec.completed) != 1 {
		t.Fatal("после перезапуска действия повторились")
	}
}

// Права не совпадают (чаще всего — нет архива): дело ответственному «добавить
// права» (одно на заявку), ожидание; права исправили — пароль, письмо, дело закрыто.
func TestAccessMismatchCreatesFixRightsTodo(t *testing.T) {
	h := newHarness(t)
	h.dropResident("vym12_kv45")
	live := map[string]bool{"online_play": true, "archive_alarms": true} // эфир без архива
	id := h.resident("vym12_kv45", live, "v12-1", "v12-2")
	h.ip.Grant(id, ipeyetest.Watch(), "x-1") // и лишняя камера чужого дома
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	h.cycle(e)
	r := get(t, st, 1)
	if r.Status != requests.StatusWaitingUser || r.UserResult != requests.UserFixRights || r.RequestRef != "todo:701" ||
		r.AccessNote != "missing=0,no_archive=2,extra=1,admin=0" {
		t.Fatalf("расхождение: %+v", r)
	}
	if len(h.rec.todos) != 1 || len(h.rec.comments) != 0 || len(h.rec.passwords) != 0 {
		t.Fatalf("дело/комментарии/пароли: %+v %q %d", h.rec.todos, h.rec.comments, len(h.rec.passwords))
	}
	todo := h.rec.todos[0]
	if !strings.Contains(todo.Title, "добавить права") || todo.ResponsibleID != responsible ||
		!strings.Contains(todo.Description, "Добавьте псевдопользователю vym12_kv45 права: просмотр архива — «grp-12» (2 кам.)") ||
		!strings.Contains(todo.Description, "уберите доступ к камерам не из групп дома (1 кам.)") {
		t.Fatalf("текст дела: %+v", todo)
	}
	// Ждём: то же или изменившееся расхождение — второго дела нет.
	h.ip.Revoke(id)
	h.ip.Grant(id, live, "v12-1", "v12-2")
	h.now = h.now.Add(3 * time.Minute)
	h.cycle(e)
	if r := get(t, st, 1); r.Status != requests.StatusWaitingUser || r.AccessNote != "missing=0,no_archive=2,extra=0,admin=0" || len(h.rec.todos) != 1 {
		t.Fatalf("ждём исправления: %+v todos=%d", r, len(h.rec.todos))
	}
	// Архив добавлен — пароль, письмо, дело закрыто, стадия «Включено в ПД».
	h.ip.Grant(id, ipeyetest.Watch(), "v12-1", "v12-2")
	h.now = h.now.Add(3 * time.Minute)
	h.cycle(e)
	r = get(t, st, 1)
	if r.Status != requests.StatusDone || r.UserResult != requests.UserFixRights || len(h.rec.emails) != 1 ||
		len(h.rec.completed) != 1 || h.rec.completed[0] != 701 || h.rec.moves[0] != "C5:FINAL_INVOICE" {
		t.Fatalf("после исправления: %+v emails=%d completed=%v", r, len(h.rec.emails), h.rec.completed)
	}
}

// Новый пользователь создан, но без архива: к делу «создать» добавляется дело
// «добавить права»; оба закрываются после выдачи доступа.
func TestCreatedUserWithoutArchiveGetsSecondTodo(t *testing.T) {
	h := newHarness(t)
	h.dropResident("vym12_kv45")
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	h.cycle(e)
	id := h.resident("vym12_kv45", map[string]bool{"online_play": true}, "v12-1", "v12-2")
	h.now = h.now.Add(3 * time.Minute)
	h.cycle(e)
	if r := get(t, st, 1); r.Status != requests.StatusWaitingUser || r.UserResult != requests.UserRequested || r.RequestRef != "todo:701,todo:702" {
		t.Fatalf("два дела: %+v", r)
	}
	h.ip.Grant(id, ipeyetest.Watch(), "v12-1", "v12-2")
	h.now = h.now.Add(3 * time.Minute)
	h.cycle(e)
	if r := get(t, st, 1); r.Status != requests.StatusDone || len(h.rec.completed) != 2 {
		t.Fatalf("закрыты оба дела: %+v %v", r, h.rec.completed)
	}
}

// Обязательный набор групп + manual_extra (как у Высоковольтной): сервис проверяет
// только обязательные камеры; камеры подъезда/этажа (другие группы дома) не лишние,
// камеры чужого дома — лишние. В деле — «Добавьте также камеры подъезда и этажа».
func TestRequiredGroupsWithManualExtra(t *testing.T) {
	h := newHarness(t)
	h.ip.Groups = append(h.ip.Groups, ipeyetest.Group{ID: 513, Name: "grp-12 подъезд 1"})
	h.ip.Devices = append(h.ip.Devices, ipeyetest.Device{Devcode: "p1", Name: "Вымышленная 12, подъезд 1, лифт", Group: 513})
	h.dir.Houses[0].IPEYEGroupIDs = []int64{512, 513}
	h.dir.Houses[0].RequiredGroupIDs = []int64{512}
	h.dir.Houses[0].ManualExtra = true
	h.dropResident("vym12_kv45")
	h.resident("vym12_kv45", ipeyetest.Watch(), "v12-1", "v12-2", "p1")
	h.portal.addDeal(1, "C5:NEW", nil)
	h.portal.addDeal(2, "C5:NEW", map[string]any{fLogin: "vym12_kv46"})
	h.resident("vym12_kv46", ipeyetest.Watch(), "v12-1", "v12-2", "x-1")
	h.portal.addDeal(3, "C5:NEW", map[string]any{fLogin: "vym12_kv47"})
	e, st := h.engine()
	h.cycle(e)
	if r := get(t, st, 1); r.Status != requests.StatusDone || r.UserResult != requests.UserExisting {
		t.Fatalf("подъезд — не лишний: %+v", r)
	}
	if r := get(t, st, 2); r.UserResult != requests.UserFixRights || r.AccessNote != "missing=0,no_archive=0,extra=1,admin=0" {
		t.Fatalf("чужой дом — лишний: %+v", r)
	}
	var create string
	for _, td := range h.rec.todos {
		if strings.Contains(td.Title, "создать") {
			create = td.Description
		}
	}
	if !strings.Contains(create, "vym12_kv47") || !strings.Contains(create, "Добавьте также камеры подъезда и этажа жильца") {
		t.Fatalf("дело «создать» с manual_extra: %q", create)
	}
}

// Логин — префикс дома + _kv + квартира; без префикса или квартиры — REVIEW,
// если логин не вписан в сделку.
func TestDecideLoginPrefixAndFlat(t *testing.T) {
	dir := houses.New([]houses.House{{ID: "h1", City: "Тестоград", Street: "ул. Вымышленная", House: "12",
		Cameras: true, CamerasVerified: true, IPEYEGroup: "grp-12", IPEYEGroupIDs: []int64{512}}})
	base := decisionInput{Check: docs.CheckResult{Verdict: docs.VerdictPass}, Account: "1", HasContact: true, HasEmail: true,
		Houses: dir, MaxDist: 2, EGRNAddress: docs.ParseAddress("г. Тестоград, ул. Вымышленная, д. 12, кв. 12а")}
	if d := decide(base); len(d.Reasons) != 1 || d.Reasons[0] != ReasonHouseNoLoginPrefix || d.Flat != "12a" {
		t.Fatalf("без префикса: %+v", d)
	}
	in := base
	in.LoginFromField = true
	if d := decide(in); d.Verdict != docs.VerdictPass {
		t.Fatalf("логин в сделке — префикс не нужен: %+v", d)
	}
	dir.Houses[0].LoginPrefix = "vym12"
	in = base
	in.EGRNAddress = docs.ParseAddress("г. Тестоград, ул. Вымышленная, д. 12")
	if d := decide(in); len(d.Reasons) != 1 || d.Reasons[0] != ReasonFlatUnknown {
		t.Fatalf("без квартиры: %+v", d)
	}
	// Квартира из формы важнее ЕГРН.
	in = base
	in.FormAddress = docs.AddressFromParts("Тестоград", "Вымышленная", "12", "7")
	if d := decide(in); d.Flat != "7" {
		t.Fatalf("квартира из формы: %+v", d)
	}
	if got := (houses.House{LoginPrefix: "test10"}).Logins("9012 а"); len(got) != 1 || got[0] != "test10_kv9012a" {
		t.Fatalf("логин: %q", got)
	}
}

// Перезапуск во время ожидания: логин (в базе его нет) восстанавливается по
// квартире из ЕГРН — выписка читается заново.
func TestLoginRecoveredAfterRestart(t *testing.T) {
	h := newHarness(t)
	h.dropResident("vym12_kv45")
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	h.cycle(e)
	files := h.portal.count("crm.controller.item.getFile")
	h.resident("vym12_kv45", ipeyetest.Watch(), "v12-1", "v12-2")
	e2, _ := h.engine() // новый процесс — пустой кэш логинов
	h.now = h.now.Add(3 * time.Minute)
	h.cycle(e2)
	expectedLogin := "vym12" + "_kv45"
	if r := get(t, st, 1); r.Status != requests.StatusDone || len(h.rec.emails) != 1 || !strings.Contains(h.rec.emails[0].Body, expectedLogin) {
		t.Fatalf("после перезапуска: %+v", r)
	}
	if h.portal.count("crm.controller.item.getFile") != files+1 {
		t.Fatalf("ЕГРН должен быть прочитан заново один раз: %d → %d", files, h.portal.count("crm.controller.item.getFile"))
	}
}

// Напоминания: через 24 ч ожидания, затем раз в сутки.
func TestRemindersWhileWaiting(t *testing.T) {
	h := newHarness(t)
	h.dropResident("vym12_kv45")
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	h.cycle(e)
	for _, step := range []time.Duration{time.Hour, 22 * time.Hour} {
		h.now = h.now.Add(step)
		h.cycle(e)
	}
	if len(h.rec.comments) != 0 {
		t.Fatalf("напоминание раньше срока: %q", h.rec.comments)
	}
	h.now = h.now.Add(time.Hour + time.Second) // 24 ч с дела
	h.cycle(e)
	if r := get(t, st, 1); r.Reminders != 1 || len(h.rec.comments) != 1 {
		t.Fatalf("первое напоминание: %+v %q", r, h.rec.comments)
	}
	c := h.rec.comments[0]
	if !strings.Contains(c, "[USER=55]") || !strings.Contains(c, "ещё не создан") || !strings.Contains(c, "vym12_kv45") || !strings.Contains(c, "24 ч") {
		t.Fatalf("текст напоминания: %q", c)
	}
	// Через 3 минуты — без нового напоминания; через сутки — второе.
	h.now = h.now.Add(3 * time.Minute)
	h.cycle(e)
	if len(h.rec.comments) != 1 {
		t.Fatal("напоминание чаще раза в сутки")
	}
	h.now = h.now.Add(24 * time.Hour)
	h.cycle(e)
	if r := get(t, st, 1); r.Reminders != 2 || len(h.rec.comments) != 2 || !strings.Contains(h.rec.comments[1], "2 сут.") {
		t.Fatalf("второе напоминание: %+v %q", r, h.rec.comments)
	}
	// Перезапуск не повторяет напоминание того же номера.
	e2, _ := h.engine()
	h.now = h.now.Add(3 * time.Minute)
	h.cycle(e2)
	if len(h.rec.comments) != 2 {
		t.Fatalf("после перезапуска: %d", len(h.rec.comments))
	}
}

// Логин из поля «Логин заявителя»: важнее сгенерированного; сотрудник может
// вписать его во время ожидания.
func TestLoginFromDealField(t *testing.T) {
	h := newHarness(t)
	h.dropResident("vym12_kv45")
	h.resident("Ivanova_Custom", ipeyetest.Watch(), "v12-1", "v12-2")
	h.portal.addDeal(1, "C5:NEW", map[string]any{fLogin: " ivanova_custom "}) // регистр и пробелы — как набрал сотрудник
	h.portal.addDeal(2, "C5:NEW", map[string]any{fAccount: "98765"})          // логин — vym12_kv45 (квартира из ЕГРН)
	e, st := h.engine()
	h.cycle(e)
	if r := get(t, st, 1); r.Status != requests.StatusDone || r.UserResult != requests.UserExisting {
		t.Fatalf("логин из поля: %+v", r)
	}
	u, _ := h.ip.UserByLogin("Ivanova_Custom")
	if len(h.ip.Patches) != 1 || h.ip.Patches[0]["id"] != float64(u.ID) {
		t.Fatalf("пароль сменён не тому: %+v", h.ip.Patches)
	}
	// Сделка 2: пользователя vym12_kv45 нет — дело, ожидание. Сотрудник
	// создал пользователя с другим логином и вписал его в поле сделки.
	expectedVym := "vym12" + "_kv45"
	if r := get(t, st, 2); r.Status != requests.StatusWaitingUser || len(h.rec.todos) != 1 || !strings.Contains(h.rec.todos[0].Description, expectedVym) {
		t.Fatalf("сделка 2: %+v %+v", r, h.rec.todos)
	}
	h.resident("Vym12_kv45b", ipeyetest.Watch(), "v12-1", "v12-2")
	h.portal.deals[1][fLogin] = "Vym12_kv45b"
	h.now = h.now.Add(3 * time.Minute)
	h.cycle(e)
	expectedCustom := "Vym12" + "_kv45b"
	if r := get(t, st, 2); r.Status != requests.StatusDone || len(h.rec.emails) != 2 || !strings.Contains(h.rec.emails[1].Body, expectedCustom) {
		t.Fatalf("после вписанного логина: %+v", r)
	}
}

// Сотрудник сам перевёл сделку, пока сервис ждал: обработка завершается без
// пароля и письма (доступ мог быть выдан вручную).
func TestDealLeftStageWhileWaiting(t *testing.T) {
	h := newHarness(t)
	h.dropResident("vym12_kv45")
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	h.cycle(e)
	h.portal.deals[0]["stageId"] = "C5:WON"
	h.resident("vym12_kv45", ipeyetest.Watch(), "v12-1", "v12-2")
	h.now = h.now.Add(3 * time.Minute)
	h.cycle(e)
	r := get(t, st, 1)
	if r.Status != requests.StatusDone || !contains(r.Reasons, ReasonDealLeftStage) || len(h.rec.passwords) != 0 || len(h.rec.emails) != 0 || len(h.rec.moves) != 0 {
		t.Fatalf("заявка: %+v", r)
	}
}

// Сбой IPEYE — инфраструктура: повтор без ограничения числа попыток.
func TestIPEYEOutageIsRetriedWithoutLimit(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", nil)
	h.ip.Fail["GET /users/members"] = [2]int{503, 100}
	e, st := h.engine()
	for i := 0; i < 5; i++ {
		h.cycle(e)
		r := get(t, st, 1)
		if r.Status != requests.StatusFailed || r.ResumeStatus != requests.StatusProvisioning || r.NextAttemptAt.IsZero() {
			t.Fatalf("попытка %d: %+v", i, r)
		}
		h.now = r.NextAttemptAt.Add(time.Second)
	}
	if e.Health().IPEYEError == "" {
		t.Fatal("ошибка IPEYE не попала в состояние")
	}
	h.ip.Fail = map[string][2]int{}
	h.cycle(e)
	if r := get(t, st, 1); r.Status != requests.StatusDone || len(h.rec.emails) != 1 {
		t.Fatalf("после восстановления: %+v", r)
	}
}

// В группах дома в IPEYE нет камер — сотруднику (REVIEW).
func TestIPEYEGroupEmptyGoesToReview(t *testing.T) {
	h := newHarness(t)
	h.dir.Houses[0].IPEYEGroupIDs = []int64{4040}
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	h.cycle(e)
	r := get(t, st, 1)
	if r.Status != requests.StatusDone || r.Verdict != "REVIEW" || !contains(r.Reasons, ReasonIPEYEGroupEmpty) ||
		len(h.rec.comments) != 1 || !strings.Contains(h.rec.comments[0], "нет камер") || h.rec.moves[0] != "C5:UC_10SFAP" {
		t.Fatalf("заявка: %+v %q", r, h.rec.comments)
	}
}

func TestDecideGroupWithoutIDs(t *testing.T) {
	dir := houses.New([]houses.House{{ID: "h1", City: "Тестоград", Street: "ул. Вымышленная", House: "12",
		Cameras: true, CamerasVerified: true, IPEYEGroup: "grp-12", LoginPrefix: "vym12"}})
	in := decisionInput{Check: docs.CheckResult{Verdict: docs.VerdictPass}, Account: "1", HasContact: true, HasEmail: true,
		Houses: dir, MaxDist: 2, EGRNAddress: docs.ParseAddress("г. Тестоград, ул. Вымышленная, д. 12, кв. 1")}
	if d := decide(in); d.Verdict != docs.VerdictReview || len(d.Reasons) != 1 || d.Reasons[0] != ReasonHouseNoGroupID {
		t.Fatalf("без id групп: %+v", d)
	}
}

// Несколько шаблонов логина: старый формат узнаётся (без учёта регистра), пароль и
// письмо — на фактический логин; нового пользователя создают по первому шаблону.
func TestLoginPatternsOldAndNewFormat(t *testing.T) {
	h := newHarness(t)
	h.dir.Houses[0].LoginPatterns = []string{"VYM12_kv{flat}", "vym12-{flat}kv"}
	h.dropResident("vym12_kv45")
	id := h.resident("Vym12-45KV", ipeyetest.Watch(), "v12-1", "v12-2") // старый формат, другой регистр
	h.portal.addDeal(1, "C5:NEW", nil)
	e, st := h.engine()
	h.cycle(e)
	if r := get(t, st, 1); r.Status != requests.StatusDone || r.UserResult != requests.UserExisting {
		t.Fatalf("старый логин не узнан: %+v", r)
	}
	if len(h.ip.Patches) != 1 || h.ip.Patches[0]["id"] != float64(id) || !strings.Contains(h.rec.emails[0].Body, "Vym12-45KV") {
		t.Fatalf("пароль/письмо не на фактический логин: %+v", h.ip.Patches)
	}
	// Жильца нет ни по одному шаблону — дело «создать» по первому.
	h2 := newHarness(t)
	h2.dir.Houses[0].LoginPatterns = []string{"VYM12_kv{flat}", "vym12-{flat}kv"}
	h2.dropResident("vym12_kv45")
	h2.portal.addDeal(1, "C5:NEW", nil)
	e2, _ := h2.engine()
	h2.cycle(e2)
	if len(h2.rec.todos) != 1 || !strings.Contains(h2.rec.todos[0].Description, "псевдопользователя VYM12_kv45 ") {
		t.Fatalf("новый — по первому шаблону: %+v", h2.rec.todos)
	}
}

// fakeLK — веб-ЛК поверх мока API: создание и права сразу видны в API.
type fakeLK struct {
	ip      *ipeyetest.Server
	created []string
	granted [][]string
}

func (f *fakeLK) CreateUser(_ context.Context, u ipeye.NewUser) (int64, error) {
	id := f.ip.AddUser(u.Login)
	f.ip.Grant(id, ipeyetest.Watch(), u.Devcodes...)
	f.created = append(f.created, u.Login)
	return id, nil
}

func (f *fakeLK) GrantWatch(_ context.Context, login string, devcodes []string) error {
	u, ok := f.ip.UserByLogin(login)
	if !ok {
		return &ipeye.Error{Kind: ipeye.KindUserNotFound, NotApplied: true}
	}
	f.ip.Grant(u.ID, ipeyetest.Watch(), devcodes...)
	f.granted = append(f.granted, devcodes)
	return nil
}

// Веб-ЛК: новый жилец создаётся сервисом (обязательные камеры дома), без дела;
// права без архива исправляются им же; лишняя камера — дело сотруднику.
func TestLKProvisionerFlow(t *testing.T) {
	h := newHarness(t)
	lk := &fakeLK{ip: h.ip}
	h.lk = lk
	h.dropResident("vym12_kv45")
	h.portal.addDeal(1, "C5:NEW", nil)
	h.portal.addDeal(2, "C5:NEW", map[string]any{fLogin: "vym12_kv46"})
	h.resident("vym12_kv46", map[string]bool{"online_play": true}, "v12-1") // нет второй камеры и архива
	h.portal.addDeal(3, "C5:NEW", map[string]any{fLogin: "vym12_kv47"})
	h.resident("vym12_kv47", ipeyetest.Watch(), "v12-1", "v12-2", "x-1") // лишняя камера
	e, st := h.engine()
	h.cycle(e)

	r := get(t, st, 1)
	if r.Status != requests.StatusDone || r.UserResult != requests.UserRequested || r.RequestRef != "" || r.Verdict != "PASS" {
		t.Fatalf("создан через ЛК: %+v", r)
	}
	if len(lk.created) != 1 || lk.created[0] != "vym12_kv45" {
		t.Fatalf("создание: %v", lk.created)
	}
	r = get(t, st, 2)
	if r.Status != requests.StatusDone || r.UserResult != requests.UserFixRights || r.RequestRef != "" {
		t.Fatalf("права через ЛК: %+v", r)
	}
	if len(lk.granted) != 1 || strings.Join(lk.granted[0], ",") != "v12-2,v12-1" {
		t.Fatalf("выданы камеры: %v", lk.granted)
	}
	r = get(t, st, 3)
	if r.Status != requests.StatusWaitingUser || r.RequestRef != "todo:701" || len(h.rec.todos) != 1 || !strings.Contains(h.rec.todos[0].Title, "добавить права") {
		t.Fatalf("лишняя камера — дело: %+v %+v", r, h.rec.todos)
	}
	if pw := h.patchedPasswords(); len(pw) != 2 || len(h.rec.emails) != 2 {
		t.Fatalf("пароли/письма: %v %d", pw, len(h.rec.emails))
	}
	for _, m := range h.rec.emails {
		if strings.Contains(m.Body, "Init-pw") {
			t.Fatal("в письме первоначальный пароль ЛК")
		}
	}
}
