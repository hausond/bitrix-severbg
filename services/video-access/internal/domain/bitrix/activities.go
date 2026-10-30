package bitrix

// StageMove — запись истории стадий сделки (crm.stagehistory.list).
type StageMove struct {
	DealID      int64
	StageID     string
	CreatedTime string // время перехода, со смещением (+03:00)
}

// Типы и направления дел (crm.activity.list).
const (
	ActivityTypeEmail    = 4 // письмо
	ActivityDirectionOut = 2 // исходящее
)

// Activity — дело CRM. Тема и текст письма — ПДн жильцов: не выводить без обезличивания.
type Activity struct {
	ID              int64
	DealID          int64
	Subject         string
	Description     string
	DescriptionType int64 // 1 — текст, 2 — BB-код, 3 — HTML
	Created         string
	AuthorID        int64
	ResponsibleID   int64
}

// DealActivity — дело сделки для проверки результата: тип, направление, тема,
// отправитель и получатели. Тема и текст — ПДн (в письме о доступе — пароль):
// не выводить без обезличивания.
type DealActivity struct {
	ID          int64
	TypeID      int64
	ProviderID  string
	Direction   int64
	Completed   bool
	Subject     string
	Description string
	From        string   // адрес отправителя (письма)
	FromRaw     string   // отправитель как записан (MESSAGE_FROM или EMAIL_META.from)
	MetaFrom    string   // EMAIL_META.from — заголовок From отправленного письма
	To          []string // адреса получателей (COMMUNICATIONS)
	Created     string
}
