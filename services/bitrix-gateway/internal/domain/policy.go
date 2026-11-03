package domain

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// WriteMode — режим записи вызывающего.
type WriteMode string

// Режимы записи. По умолчанию — WriteOff.
const (
	WriteOff         WriteMode = "off"          // любая запись запрещена
	WriteTestObjects WriteMode = "test_objects" // только объекты из реестра тестовых объектов
	WriteAll         WriteMode = "all"          // любые сделки разрешённых воронок
)

// ErrForbidden — действие запрещено защитой шлюза (ответ 403 forbidden_by_guard).
var ErrForbidden = errors.New("действие запрещено защитой шлюза")

// GuardError — отказ защиты с причиной для detail ответа (без ПДн и секретов).
type GuardError struct{ Reason string }

func (e *GuardError) Error() string { return e.Reason }

// Is позволяет проверять отказ через errors.Is(err, ErrForbidden).
func (e *GuardError) Is(target error) bool { return target == ErrForbidden }

func deny(format string, args ...any) error {
	return &GuardError{Reason: fmt.Sprintf(format, args...)}
}

// EmailSender — отправитель и ответственный писем вызывающего (в запросе их нет).
type EmailSender struct {
	Address       string // адрес ящика, например sender@example.com
	Name          string // имя отправителя, например «УК Северный берег»
	ResponsibleID int64  // ответственный за дело-письмо
}

// From — отправитель в формате писем сотрудников: «Имя <адрес>».
func (e EmailSender) From() string {
	return strings.TrimSpace(e.Name) + " <" + strings.TrimSpace(e.Address) + ">"
}

// PolicySpec — политика вызывающего как она записана в файле политик.
type PolicySpec struct {
	Operations []string
	Categories []int64
	// ReadCategories — воронки только для чтения (сверх Categories); запись в них запрещена.
	ReadCategories []int64
	TargetStages   []string
	WriteMode      string // пусто — off
	// DealIDs — белый список сделок для записи; пусто — ограничений нет.
	DealIDs []int64
	Email   EmailSender
	// TodoAssigneeID — ответственный дела, если в запросе не задан (0 — владелец вебхука).
	TodoAssigneeID int64
}

// Policy — проверенная политика вызывающего. Нулевое значение запрещает всё.
type Policy struct {
	Caller         string
	operations     map[Operation]bool
	categories     map[int64]bool
	readOnly       map[int64]bool // воронки только для чтения (read_categories)
	stages         map[string]bool
	mode           WriteMode
	dealIDs        map[int64]bool // пусто — ограничений нет
	email          EmailSender
	todoAssigneeID int64
}

var (
	callerRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	stageRe  = regexp.MustCompile(`^[A-Za-z0-9_:]{1,50}$`)
)

// NewPolicy проверяет политику: известные эндпоинты, режим записи, формат стадий,
// отправитель писем (если разрешён sendDealEmail).
func NewPolicy(caller string, s PolicySpec) (Policy, error) {
	if !callerRe.MatchString(caller) {
		return Policy{}, fmt.Errorf("вызывающий %q: ожидается kebab-case (video-access)", caller)
	}
	p := Policy{Caller: caller, operations: map[Operation]bool{}, categories: map[int64]bool{},
		readOnly: map[int64]bool{}, stages: map[string]bool{}, dealIDs: map[int64]bool{}, email: s.Email, todoAssigneeID: s.TodoAssigneeID}
	for _, name := range s.Operations {
		op := Operation(strings.TrimSpace(name))
		if !op.IsKnown() {
			return Policy{}, fmt.Errorf("%s: неизвестный эндпоинт %q", caller, name)
		}
		p.operations[op] = true
	}
	for _, id := range s.Categories {
		if id < 0 {
			return Policy{}, fmt.Errorf("%s: воронка %d: ожидается неотрицательный id", caller, id)
		}
		p.categories[id] = true
	}
	for _, id := range s.ReadCategories {
		if id < 0 {
			return Policy{}, fmt.Errorf("%s: read_categories: воронка %d: ожидается неотрицательный id", caller, id)
		}
		if !p.categories[id] {
			p.readOnly[id] = true
		}
	}
	for _, st := range s.TargetStages {
		if !stageRe.MatchString(st) {
			return Policy{}, fmt.Errorf("%s: стадия %q: ожидается STATUS_ID вида C5:NEW", caller, st)
		}
		p.stages[st] = true
	}
	for _, id := range s.DealIDs {
		if id <= 0 {
			return Policy{}, fmt.Errorf("%s: deal_ids: сделка %d: ожидается положительный id", caller, id)
		}
		p.dealIDs[id] = true
	}
	switch WriteMode(s.WriteMode) {
	case "", WriteOff:
		p.mode = WriteOff
	case WriteTestObjects, WriteAll:
		p.mode = WriteMode(s.WriteMode)
	default:
		return Policy{}, fmt.Errorf("%s: write_mode %q: ожидается off, test_objects или all", caller, s.WriteMode)
	}
	if s.TodoAssigneeID < 0 {
		return Policy{}, fmt.Errorf("%s: todo_assignee_id не может быть отрицательным", caller)
	}
	if p.operations[OpSendDealEmail] {
		if err := validateSender(s.Email); err != nil {
			return Policy{}, fmt.Errorf("%s: %w", caller, err)
		}
	}
	return p, nil
}

func validateSender(e EmailSender) error {
	addr := strings.TrimSpace(e.Address)
	switch {
	case strings.Count(addr, "@") != 1 || strings.ContainsAny(addr, " \t,;<>"):
		return errors.New("email.sender: ожидается один адрес ящика")
	case strings.TrimSpace(e.Name) == "" || strings.ContainsAny(e.Name, "<>"):
		return errors.New("email.sender_name: ожидается имя отправителя без < и >")
	case e.ResponsibleID <= 0:
		return errors.New("email.responsible_id: ожидается id сотрудника")
	}
	return nil
}

// WriteMode — режим записи вызывающего.
func (p Policy) WriteMode() WriteMode {
	if p.mode == "" {
		return WriteOff
	}
	return p.mode
}

// Email — отправитель и ответственный писем.
func (p Policy) Email() EmailSender { return p.email }

// TodoAssignee — ответственный дела: из запроса, иначе из политики (0 — владелец вебхука).
func (p Policy) TodoAssignee(requested int64) int64 {
	if requested > 0 {
		return requested
	}
	return p.todoAssigneeID
}

// AllowOperation — эндпоинт разрешён вызывающему.
func (p Policy) AllowOperation(op Operation) error {
	if !p.operations[op] {
		return deny("эндпоинт %s не разрешён политикой вызывающего %s", op, p.Caller)
	}
	return nil
}

// AllowCategory — воронка разрешена вызывающему.
func (p Policy) AllowCategory(id int64) error {
	if !p.categories[id] {
		return deny("воронка %d не разрешена политикой вызывающего %s", id, p.Caller)
	}
	return nil
}

// AllowReadCategory — чтение воронки разрешено: она в categories или в read_categories.
// Запись проверяется только по categories (AllowCategory, AllowWrite).
func (p Policy) AllowReadCategory(id int64) error {
	if !p.categories[id] && !p.readOnly[id] {
		return deny("чтение воронки %d не разрешено политикой вызывающего %s", id, p.Caller)
	}
	return nil
}

// CategoriesFor — воронки для фильтра списка: запрошенная (если чтение разрешено) или
// все разрешённые для чтения по возрастанию id. Ни одной разрешённой — отказ.
func (p Policy) CategoriesFor(requested *int64) ([]int64, error) {
	if requested != nil {
		if err := p.AllowReadCategory(*requested); err != nil {
			return nil, err
		}
		return []int64{*requested}, nil
	}
	if len(p.categories)+len(p.readOnly) == 0 {
		return nil, deny("политика вызывающего %s не разрешает ни одной воронки", p.Caller)
	}
	out := make([]int64, 0, len(p.categories)+len(p.readOnly))
	for id := range p.categories {
		out = append(out, id)
	}
	for id := range p.readOnly {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

// AllowTargetStage — стадия разрешена как целевая для смены стадии.
func (p Policy) AllowTargetStage(stage string) error {
	if !p.stages[stage] {
		return deny("целевая стадия %s не разрешена политикой вызывающего %s", stage, p.Caller)
	}
	return nil
}

// AllowDeal — сделка входит в белый список deal_ids вызывающего (нет списка — любая).
// Проверяется до обращения к порталу: сделка не из списка — отказ без чтения сделки.
func (p Policy) AllowDeal(id int64) error {
	if len(p.dealIDs) > 0 && !p.dealIDs[id] {
		return deny("сделка %d не входит в deal_ids политики вызывающего %s", id, p.Caller)
	}
	return nil
}

// WriteTarget — во что пишется запись в сделку.
type WriteTarget struct {
	DealID     int64
	CategoryID int64
	IsTestDeal bool // сделка — в реестре тестовых объектов
	// ContactID — получатель письма (0 — запись не письмо).
	ContactID     int64
	IsTestContact bool
}

// AllowWrite — запись в сделку (стадия, комментарий, письмо, дело) разрешена
// режимом записи, белым списком сделок и воронкой сделки.
func (p Policy) AllowWrite(t WriteTarget) error {
	if err := p.AllowDeal(t.DealID); err != nil {
		return err
	}
	switch p.WriteMode() {
	case WriteOff:
		return deny("запись выключена (режим off)")
	case WriteTestObjects:
		if !t.IsTestDeal {
			return deny("режим test_objects: сделка не из реестра тестовых объектов")
		}
		if t.ContactID > 0 && !t.IsTestContact {
			return deny("режим test_objects: получатель письма не из реестра тестовых объектов")
		}
	}
	return p.AllowCategory(t.CategoryID)
}

// AllowTestObjects — эндпоинты /v1/test/*: включены в шлюзе и режим записи
// вызывающего не off. registered — объект из реестра (для изменения и удаления;
// для создания — true).
func (p Policy) AllowTestObjects(enabled, registered bool) error {
	switch {
	case !enabled:
		return deny("тестовые объекты выключены (BITRIX_GW_TEST_OBJECTS не on)")
	case p.WriteMode() == WriteOff:
		return deny("запись выключена (режим off)")
	case !registered:
		return deny("объект не из реестра тестовых объектов шлюза")
	}
	return nil
}
