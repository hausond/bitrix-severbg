package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Тестовые сделки шага 7.11: чистые функции (без сети), чтобы проверить их тестами.

const (
	// testTitleTag — метка тестовой сделки в конце названия (фильтр форм её отбрасывает).
	testTitleTag = " [ТЕСТ ipeye-access]"
	// testContactComment — комментарий тестового контакта.
	testContactComment = "ТЕСТ ipeye-access — не обрабатывать, будет удалён"
	// testAccount — заведомо фиктивный лицевой счёт: непустой, как настоящий, но не принадлежит жильцу.
	testAccount = "000000000"
	// entranceField — UF-поле «№ подъезда» (в config.Documents его нет: сервис подъезд не читает).
	entranceField = "UF_CRM_DEAL_1710924183902"
)

// testDealPlan — как собирается одна тестовая сделка.
type testDealPlan struct {
	Label    string // A–D
	Form     string // id формы: ipeye_access | video_fragment
	Address  string // источник адреса: s1 | s2
	Passport bool   // паспорт S1
	EGRN     string // источник выписки: "" (нет) | s1 | s2
	Login    string // «Логин заявителя»
	Purpose  string // что проверяется
}

// testDealPlans — состав шага 7.11. Логины: A и B — одна квартира, C и D — свои.
func testDealPlans(logins [3]string) []testDealPlan {
	return []testDealPlan{
		{Label: "A", Form: "ipeye_access", Address: "s1", Passport: true, EGRN: "s1", Login: logins[0],
			Purpose: "новый жилец: создание аккаунта"},
		{Label: "B", Form: "video_fragment", Address: "s1", Passport: true, EGRN: "s1", Login: logins[0],
			Purpose: "повторная заявка (после A): тот же адрес и логин"},
		{Label: "C", Form: "ipeye_access", Address: "s1", Passport: true, EGRN: "",
			Purpose: "письмо о недостающих документах (egrn_missing)", Login: logins[1]},
		{Label: "D", Form: "ipeye_access", Address: "s2", Passport: true, EGRN: "s2",
			Purpose: "письмо «заявку подаёт собственник» (owner_mismatch)", Login: logins[2]},
	}
}

var formTitleRe = regexp.MustCompile(`^\s*Заполнение CRM-формы\s*["«“][^"»”]*["»”]`)

// formTitleBase — из названия сделки только «Заполнение CRM-формы "<форма>"»:
// после названия формы сотрудники дописывают приписки (бывает и фамилия).
func formTitleBase(title string) (string, bool) {
	m := formTitleRe.FindString(title)
	if m == "" {
		return "", false
	}
	return strings.TrimSpace(m), true
}

// testDealTitle — название тестовой сделки: точное название формы и метка.
func testDealTitle(formBase string) string { return formBase + testTitleTag }

var lkLoginRe = regexp.MustCompile(`^[A-Za-z0-9_-]{3,30}$`)

// checkTestLogins проверяет, что логины, которые сервис вычислит для тестовых
// сделок (при заполненном «Логине заявителя» — само поле), есть в
// ipeye.test_logins и годятся для ЛК. Иначе в живом прогоне пришлось бы
// менять нетестовых пользователей.
func checkTestLogins(plans []testDealPlan, testLogins []string) error {
	allowed := map[string]bool{}
	for _, l := range testLogins {
		allowed[strings.ToLower(l)] = true
	}
	for _, p := range plans {
		switch {
		case !lkLoginRe.MatchString(p.Login):
			return fmt.Errorf("сделка %s: логин %q не годится для ЛК IPEYE (3–30 символов A-Za-z0-9_-)", p.Label, p.Login)
		case !allowed[strings.ToLower(p.Login)]:
			return fmt.Errorf("сделка %s: логина %q нет в ipeye.test_logins — добавьте его в config.yaml", p.Label, p.Login)
		}
	}
	if len(plans) >= 2 && plans[0].Login != plans[1].Login {
		return errors.New("сделки A и B должны иметь один логин (одна квартира)")
	}
	return nil
}

// fileExt — расширение для нейтрального имени файла: из исходного имени,
// иначе по типу содержимого. Само имя не используется: оно может содержать ФИО.
func fileExt(name, contentType string) string {
	if i := strings.LastIndex(name, "."); i >= 0 && len(name)-i <= 6 {
		return strings.ToLower(name[i:])
	}
	switch strings.ToLower(strings.SplitN(contentType, ";", 2)[0]) {
	case "application/pdf":
		return ".pdf"
	case "image/png":
		return ".png"
	case "image/heic":
		return ".heic"
	}
	return ".jpg"
}

// testEmail — адрес тестового контакта метки label: к локальной части базового
// адреса добавляется «+s8<метка>» (письма идут в один ящик, но различимы).
func testEmail(base, label string) string {
	local, domain, ok := strings.Cut(base, "@")
	if !ok {
		return base
	}
	local, _, _ = strings.Cut(local, "+")
	return local + "+s8" + strings.ToLower(label) + "@" + domain
}
