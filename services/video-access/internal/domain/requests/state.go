package requests

import "time"

// Состояние обработки заявки в конечном автомате и журнал действий. Хранит их
// internal/store (SQLite); здесь — только типы, без ввода-вывода.

// Status — состояние заявки в конечном автомате.
type Status string

const (
	StatusNew          Status = "new"          // найдена, ещё не проверялась
	StatusChecking     Status = "checking"     // скачивание и проверка документов
	StatusPass         Status = "pass"         // проверка пройдена, дом найден
	StatusReview       Status = "review"       // нужна проверка сотрудником
	StatusProvisioning Status = "provisioning" // поиск псевдопользователя IPEYE и сверка прав
	// StatusRequestingUser — запрос на создание псевдопользователя (дело сотруднику).
	StatusRequestingUser Status = "requesting_user"
	// StatusRequestingRights — пользователь есть, права не совпадают: дело «добавить права».
	StatusRequestingRights Status = "requesting_rights"
	// StatusWaitingUser — ждём, пока псевдопользователь появится или его права
	// исправят; проверка — раз в ipeye.user_check_interval (NextAttemptAt).
	StatusWaitingUser     Status = "waiting_ipeye_user"
	StatusSettingPassword Status = "setting_password" // смена пароля через API IPEYE (example)
	StatusEmailing        Status = "emailing"         // письмо жильцу
	StatusClosingRequest  Status = "closing_request"  // закрыть дело сотруднику
	StatusCommenting      Status = "commenting"       // комментарий сотруднику в таймлайн
	// StatusRequestingReview — дело сотруднику: проверить заявку (внутренние причины).
	StatusRequestingReview Status = "requesting_review"
	// StatusEmailingResident — письмо жильцу: что не так с документами и что прислать.
	StatusEmailingResident Status = "emailing_resident"
	StatusMovingStage      Status = "moving_stage" // перевод сделки на целевую стадию
	// StatusWaitingDocuments — жильцу ушло письмо о документах, сделка на стадии
	// «Ожидает недостающие документы». Вернут на исходную стадию — новая попытка.
	StatusWaitingDocuments Status = "waiting_documents"
	StatusDone             Status = "done"   // обработка завершена
	StatusFailed           Status = "failed" // ошибка; повтор в NextAttemptAt или вручную
)

// Statuses — все статусы в порядке автомата (для отчётов).
var Statuses = []Status{StatusNew, StatusChecking, StatusPass, StatusReview, StatusProvisioning,
	StatusRequestingUser, StatusRequestingRights, StatusWaitingUser, StatusSettingPassword, StatusEmailing, StatusClosingRequest,
	StatusCommenting, StatusRequestingReview, StatusEmailingResident, StatusMovingStage, StatusWaitingDocuments, StatusDone, StatusFailed}

// ActionSteps — шаги-действия (журнал actions) для отчётов и метрик.
var ActionSteps = []Status{StatusRequestingUser, StatusRequestingRights, StatusSettingPassword, StatusEmailing, StatusClosingRequest,
	StatusCommenting, StatusRequestingReview, StatusEmailingResident, StatusMovingStage}

// StepReopened — запись журнала о новой попытке (сделку вернули на исходную стадию).
const StepReopened Status = "reopened"

// Кто разбирает заявку REVIEW (State.Route).
const (
	RouteResident = "resident" // жилец: письмо о документах
	RouteStaff    = "staff"    // сотрудник: комментарий и дело
)

// RouteAuto — заявка PASS, выдача без участия людей. В базе не хранится: у PASS
// поле Route пустое; маршрут для API панели — PanelRoute.
const RouteAuto = "auto"

// VerdictPass — вердикт PASS в State.Verdict (как docs.VerdictPass).
const VerdictPass = "PASS"

// PanelRoute — кто разбирает заявку (API панели): resident, staff или auto (PASS);
// "" — ещё не решено.
func (r State) PanelRoute() string {
	if r.Route != "" {
		return r.Route
	}
	if r.Verdict == VerdictPass {
		return RouteAuto
	}
	return ""
}

// Пути выдачи доступа (State.UserResult).
const (
	UserExisting  = "existing"   // псевдопользователь уже был (повторная заявка) — всё автоматически
	UserRequested = "requested"  // псевдопользователя не было — дело «создать пользователя»
	UserFixRights = "fix_rights" // пользователь был, права не совпадали — дело «добавить права»
)

// State — состояние обработки заявки (запись базы состояния, без ПДн).
type State struct {
	DealID int64
	Mode   string // shadow | live — в каком режиме обрабатывалась
	Status Status
	// ResumeStatus — для failed: с какого шага продолжить при повторе.
	ResumeStatus Status
	Verdict      string   // PASS | REVIEW | ""
	Reasons      []string // коды причин
	HouseID      string   // id дома из houses.yaml
	UserResult   string   // existing | requested (раньше: created | password_reset | shadow)
	// Form — id формы заявки (service.forms); "" — до шага 7.5 (только IPEYE).
	Form string
	// Route — кто разбирает REVIEW: resident | staff ("" — не REVIEW или ещё не решено).
	Route string
	// Attempt — номер попытки: после письма жильцу сделку вернули — попытка +1.
	Attempt int
	// ResidentSig, ResidentEmailedAt — набор причин последнего письма жильцу и когда
	// оно ушло: то же письмо — не чаще service.resident_email_interval.
	ResidentSig       string
	ResidentEmailedAt time.Time
	Attempts          int // неудачных попыток текущего шага
	// NextAttemptAt — когда повторить; нулевое у failed — повтор только вручную.
	NextAttemptAt time.Time
	LastError     string // текст ошибки (без ПДн: ошибки клиентов уже очищены)
	CheckMS       int64  // длительность проверки документов
	// RequestRef — запрос на создание псевдопользователя (например «todo:123»).
	RequestRef string
	// WaitingSince — с какого момента ждём псевдопользователя (или исправления прав).
	WaitingSince time.Time
	// RemindedAt, Reminders — последнее напоминание ответственному и их число.
	RemindedAt time.Time
	Reminders  int
	// AccessNote — последнее расхождение прав (только количества камер), о
	// котором уже написан комментарий: по нему не пишем одно и то же повторно.
	AccessNote string
	CreatedAt  time.Time
	UpdatedAt  time.Time
	CheckedAt  time.Time
	DoneAt     time.Time
}

// ActionState — состояние действия в журнале.
type ActionState string

const (
	ActionStarted ActionState = "started" // вызов начат, результат неизвестен
	ActionDone    ActionState = "done"    // вызов завершился успешно
)

// Action — запись журнала действий: фиксируется до вызова (started) и после (done).
type Action struct {
	DealID     int64
	Step       Status
	State      ActionState
	Result     string
	Mode       string
	StartedAt  time.Time
	FinishedAt time.Time
}

// Stats — агрегаты для /metrics и report. Без ПДн.
type Stats struct {
	Total        int
	ByMode       map[string]int
	ByStatus     map[Status]int
	ByVerdict    map[string]int
	ByReason     map[string]int
	ByUserResult map[string]int
	GaveUp       int // failed без следующей попытки
	Checked      int
	AvgCheck     time.Duration // среднее время проверки документов
	Done         int
	AvgTotal     time.Duration // среднее время от обнаружения до done
	ActionsDone  map[Status]int
}
