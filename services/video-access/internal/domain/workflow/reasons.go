package workflow

import (
	"fmt"

	"bitrix-auto/services/video-access/internal/domain/docs"
)

// Коды причин REVIEW — стабильные идентификаторы: хранятся в базе, считаются
// в метриках, по ним в templates/review_comment.txt подбирается формулировка.
const (
	ReasonPassportMissing = "passport_missing"
	// ReasonPassportUnsupported и ReasonEGRNUnsupported — устаревшие коды: с шага 7.10 любой файл,
	// который не открылся (формат, размер, не читается сервисом распознавания), даёт ReasonPassportFileUnsupported /
	// ReasonEGRNFileUnsupported. Оставлены известными для старых записей и конфигов.
	ReasonPassportUnsupported = "passport_unsupported"
	// ReasonPassportFileUnsupported — ни один файл паспорта не открылся: формат вне JPG/PNG/PDF
	// (Word, архив), слишком большой или повреждённый файл. Жилец присылает другой файл.
	ReasonPassportFileUnsupported = "passport_file_unsupported"
	ReasonPassportError           = "passport_error"
	ReasonPassportNotFound        = "passport_not_recognized"
	ReasonContactMissing          = "contact_no_name"
	ReasonContactMismatch         = "contact_mismatch"
	ReasonEGRNMissing             = "egrn_missing"
	ReasonEGRNUnsupported         = "egrn_unsupported"
	// ReasonEGRNFileUnsupported — то же для файлов выписки ЕГРН.
	ReasonEGRNFileUnsupported = "egrn_file_unsupported"
	ReasonEGRNError           = "egrn_error"
	ReasonEGRNNotRecognized   = "egrn_not_recognized"
	ReasonEGRNWrongDocument   = "egrn_wrong_document"
	ReasonOwnersHidden        = "egrn_owner_hidden"
	ReasonOwnersNotFound      = "egrn_owners_not_found"
	ReasonOwnerInitials       = "owner_initials_only"
	ReasonOwnerPartial        = "owner_partial"
	ReasonOwnerMismatch       = "owner_mismatch"
	// ReasonOwnerUncertain — заявитель не совпал с правообладателями, но ФИО похожи
	// или распознаны неуверенно (см. docs.CompareOwners) — сотруднику, не жильцу.
	ReasonOwnerUncertain    = "owner_uncertain"
	ReasonOwnerLegal        = "egrn_owner_legal" // правообладатель — организация
	ReasonAddressNotFound   = "egrn_address_not_found"
	ReasonAddressNoFlat     = "egrn_address_no_flat"
	ReasonAddressIncomplete = "form_address_incomplete"
	ReasonAddressMismatch   = "address_mismatch"
	// ReasonAddressNotServed — адрес в ЕГРН распознан уверенно (населённый пункт, улица
	// или микрорайон, дом), а населённого пункта нет среди городов справочника домов:
	// выписка приложена на объект не в обслуживаемом доме. Если город наш, а дома нет
	// в справочнике — ReasonHouseNotFound.
	ReasonAddressNotServed = "egrn_address_not_served"

	ReasonHouseUnknown   = "house_address_unknown" // нет адреса ни в форме, ни в ЕГРН
	ReasonHouseNotFound  = "house_not_found"       // дома нет в справочнике
	ReasonHouseAmbiguous = "house_ambiguous"       // подходит несколько домов справочника
	// ReasonHouseAddressAmbiguous — в адресе указан корпус или строение без номера
	// («д. 1к»): дом однозначно не определить, ближайший не берётся.
	ReasonHouseAddressAmbiguous = "house_address_ambiguous"
	ReasonHouseNoCameras        = "house_no_cameras" // дом найден, видеонаблюдения в нём нет
	// ReasonHouseCamerasUnverified — наличие камер в доме не сверено (cameras_verified: false).
	ReasonHouseCamerasUnverified = "house_cameras_unverified"
	ReasonHouseNoGroup           = "house_no_ipeye_group" // дом с камерами, группа IPEYE не заполнена
	// ReasonHouseNoGroupID — название группы есть, id групп (ipeye_group_ids) — нет.
	ReasonHouseNoGroupID = "house_no_ipeye_group_id"
	// ReasonIPEYEGroupEmpty — в группах дома в ЛК IPEYE нет камер (группа удалена, неверный id).
	ReasonIPEYEGroupEmpty = "ipeye_group_empty"
	// ReasonHouseNoLoginPrefix — у дома нет login_prefix: не из чего составить логин.
	ReasonHouseNoLoginPrefix = "house_no_login_prefix"
	// ReasonFlatUnknown — квартира не определена ни по форме, ни по ЕГРН.
	ReasonFlatUnknown = "flat_unknown"
	ReasonNoAccount   = "no_account" // не заполнен лицевой счёт — не на что начислять плату в ЕПД
	ReasonNoContact   = "no_contact" // к сделке не привязан контакт
	ReasonNoEmail     = "no_email"   // у контакта нет email — некуда отправить доступ
	// ReasonEmailDomainUnsupported — email контакта на домене, куда письма портала не доходят
	// (service.unsupported_email_domains, Gmail): сервис ничего не делает, только передаёт сотруднику.
	ReasonEmailDomainUnsupported = "email_domain_unsupported"
	ReasonCheckFailed            = "check_failed"   // документы не удалось обработать за все попытки
	ReasonDealNotFound           = "deal_not_found" // сделка удалена
	// ReasonDealLeftStage — пока сервис ждал псевдопользователя, сделку перевели
	// вручную: обработка завершена без действий.
	ReasonDealLeftStage = "deal_left_stage"

	// Причины окончательной ошибки (статус failed без повтора).
	ReasonAmbiguousAction = "ambiguous_action" // неизвестно, выполнено ли неповторяемое действие
	ReasonActionFailed    = "action_failed"    // действие не удалось за все попытки
)

// fromDocsReason — код для причины из docs.Check.
var fromDocsReason = map[string]string{
	docs.ReasonPassportMissing:     ReasonPassportMissing,
	docs.ReasonPassportUnsupported: ReasonPassportFileUnsupported,
	docs.ReasonPassportError:       ReasonPassportError,
	docs.ReasonPassportNotFound:    ReasonPassportNotFound,
	docs.ReasonContactMissing:      ReasonContactMissing,
	docs.ReasonContactMismatch:     ReasonContactMismatch,
	docs.ReasonEGRNMissing:         ReasonEGRNMissing,
	docs.ReasonEGRNUnsupported:     ReasonEGRNFileUnsupported,
	docs.ReasonEGRNError:           ReasonEGRNError,
	docs.ReasonEGRNNotRecognized:   ReasonEGRNNotRecognized,
	docs.ReasonEGRNWrongDocument:   ReasonEGRNWrongDocument,
	docs.ReasonOwnersHidden:        ReasonOwnersHidden,
	docs.ReasonOwnersNotFound:      ReasonOwnersNotFound,
	docs.ReasonOwnerInitials:       ReasonOwnerInitials,
	docs.ReasonOwnerPartial:        ReasonOwnerPartial,
	docs.ReasonOwnerMismatch:       ReasonOwnerMismatch,
	docs.ReasonOwnerUncertain:      ReasonOwnerUncertain,
	docs.ReasonOwnerLegal:          ReasonOwnerLegal,
	docs.ReasonAddressNotFound:     ReasonAddressNotFound,
	docs.ReasonAddressNoFlat:       ReasonAddressNoFlat,
	docs.ReasonAddressIncomplete:   ReasonAddressIncomplete,
	docs.ReasonAddressMismatch:     ReasonAddressMismatch,
}

// reasonLabels — краткие подписи кодов для отчётов (для сотрудника —
// формулировки в шаблоне комментария).
var reasonLabels = map[string]string{
	ReasonPassportMissing:         "нет файла паспорта",
	ReasonPassportUnsupported:     "паспорт: неподдерживаемый формат (устаревший код)",
	ReasonPassportFileUnsupported: "паспорт: файл не открывается (формат, размер)",
	ReasonPassportError:           "паспорт: ошибка распознавания",
	ReasonPassportNotFound:        "паспорт не распознан",
	ReasonContactMissing:          "у контакта нет ФИО",
	ReasonContactMismatch:         "ФИО контакта ≠ паспорт",
	ReasonEGRNMissing:             "нет файла ЕГРН",
	ReasonEGRNUnsupported:         "ЕГРН: неподдерживаемый формат (устаревший код)",
	ReasonEGRNFileUnsupported:     "ЕГРН: файл не открывается (формат, размер)",
	ReasonEGRNError:               "ЕГРН: ошибка распознавания",
	ReasonEGRNNotRecognized:       "ЕГРН: не похоже на выписку",
	ReasonEGRNWrongDocument:       "ЕГРН: приложен другой документ",
	ReasonOwnersHidden:            "ЕГРН: ФИО правообладателя скрыто",
	ReasonOwnersNotFound:          "ЕГРН: правообладатели не найдены",
	ReasonOwnerInitials:           "правообладатель — только инициалы",
	ReasonOwnerPartial:            "правообладатель — частично (нет отчества)",
	ReasonOwnerMismatch:           "заявителя нет среди правообладателей",
	ReasonOwnerUncertain:          "заявитель не совпал с правообладателями (похож / распознан неуверенно)",
	ReasonOwnerLegal:              "правообладатель — организация",
	ReasonAddressNotFound:         "ЕГРН: адрес не найден",
	ReasonAddressNoFlat:           "ЕГРН: в адресе нет квартиры",
	ReasonAddressIncomplete:       "адрес в форме неполный",
	ReasonAddressMismatch:         "адрес формы ≠ ЕГРН",
	ReasonAddressNotServed:        "ЕГРН: объект в населённом пункте вне справочника домов",
	ReasonHouseUnknown:            "адрес дома не определён",
	ReasonHouseNotFound:           "дом не найден в справочнике",
	ReasonHouseAmbiguous:          "дом: несколько совпадений в справочнике",
	ReasonHouseAddressAmbiguous:   "дом: в адресе потерян номер корпуса",
	ReasonHouseNoCameras:          "в доме нет видеонаблюдения",
	ReasonHouseCamerasUnverified:  "камеры в доме не подтверждены",
	ReasonHouseNoGroup:            "дом найден, группа IPEYE не заполнена",
	ReasonHouseNoGroupID:          "у группы IPEYE дома не указан id",
	ReasonIPEYEGroupEmpty:         "в группах дома в IPEYE нет камер",
	ReasonHouseNoLoginPrefix:      "у дома нет префикса логина",
	ReasonFlatUnknown:             "квартира не определена",
	ReasonDealLeftStage:           "сделку перевели вручную во время ожидания",
	ReasonNoAccount:               "нет лицевого счёта",
	ReasonNoContact:               "нет контакта",
	ReasonNoEmail:                 "у контакта нет email",
	ReasonEmailDomainUnsupported:  "email жильца на неподдерживаемом домене (Gmail)",
	ReasonCheckFailed:             "документы не обработаны (ошибки)",
	ReasonDealNotFound:            "сделка не найдена",
	ReasonAmbiguousAction:         "неизвестно, выполнено ли действие",
	ReasonActionFailed:            "действие не удалось",
}

// ReviewReasonCodes — коды, которые могут попасть в комментарий сотруднику
// (у каждого должна быть формулировка в шаблоне).
func ReviewReasonCodes() []string {
	var out []string
	for _, c := range fromDocsReason {
		out = append(out, c)
	}
	return append(out, ReasonAddressNotServed, ReasonHouseUnknown, ReasonHouseNotFound, ReasonHouseAmbiguous, ReasonHouseAddressAmbiguous, ReasonHouseCamerasUnverified, ReasonHouseNoCameras, ReasonHouseNoGroup,
		ReasonHouseNoGroupID, ReasonIPEYEGroupEmpty, ReasonHouseNoLoginPrefix, ReasonFlatUnknown, ReasonNoAccount, ReasonNoContact, ReasonNoEmail, ReasonEmailDomainUnsupported, ReasonCheckFailed)
}

// ReasonLabel — краткая подпись кода причины.
func ReasonLabel(code string) string {
	if l, ok := reasonLabels[code]; ok {
		return l
	}
	return code
}

// ReasonCode — стабильный код для причины из docs.Check («other» — неизвестная).
func ReasonCode(docsReason string) string {
	if c, ok := fromDocsReason[docsReason]; ok {
		return c
	}
	return "other"
}

// KnownReasonCodes — все коды причин, которые может записать сервис (для проверки
// service.reason_groups).
func KnownReasonCodes() []string {
	return append(ReviewReasonCodes(), ReasonDealNotFound, ReasonDealLeftStage, ReasonAmbiguousAction, ReasonActionFailed,
		ReasonPassportUnsupported, ReasonEGRNUnsupported)
}

// ResidentTemplates — проверка шаблона письма жильцу (реализация — messages.Templates).
type ResidentTemplates interface {
	HasResidentReason(code string) bool
}

// ValidateReasonGroups проверяет service.reason_groups: коды известны, у каждого
// кода группы «жилец исправляет» есть абзац в письме жильцу.
func ValidateReasonGroups(resident, internal []string, t ResidentTemplates) error {
	known := map[string]bool{}
	for _, c := range KnownReasonCodes() {
		known[c] = true
	}
	for _, c := range append(append([]string(nil), resident...), internal...) {
		if !known[c] {
			return fmt.Errorf("service.reason_groups: неизвестный код причины %q", c)
		}
	}
	for _, c := range resident {
		if !t.HasResidentReason(c) {
			return fmt.Errorf("service.reason_groups.resident: для %q нет абзаца {{define \"resident:%s\"}} в templates/resident_documents_email.txt", c, c)
		}
	}
	return nil
}
