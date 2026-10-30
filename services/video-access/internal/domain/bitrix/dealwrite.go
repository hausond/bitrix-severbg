package bitrix

import "time"

// TodoSpec — дело в сделке (crm.activity.todo.add).
type TodoSpec struct {
	DealID        int64
	ResponsibleID int64 // 0 — владелец вебхука
	Title         string
	Description   string
	Deadline      time.Time
}

// EmailSpec — исходящее письмо жильцу из сделки. To, Subject и HTML — ПДн и
// пароль: не логировать.
type EmailSpec struct {
	DealID        int64
	ContactID     int64 // получатель — контакт сделки (тестовый)
	ResponsibleID int64
	To            string
	// From — отправитель в формате писем сотрудников: «Имя <адрес>».
	From    string
	Subject string
	HTML    string
}

// ContentTypeHTML — DESCRIPTION_TYPE «HTML» (crm.enum.contenttype: 1 — текст, 2 — BB-код, 3 — HTML).
const ContentTypeHTML = 3
