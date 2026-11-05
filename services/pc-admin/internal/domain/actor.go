package domain

import "regexp"

var actorRe = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,100}$`)

// CheckActor проверяет X-Actor — имя администратора из панели (личная учётная
// запись). Заголовок обязателен у каждого изменения: без него нельзя записать аудит.
func CheckActor(actor string) error {
	if !actorRe.MatchString(actor) {
		return &FieldError{Field: "X-Actor", Reason: "ожидается имя учётной записи: латинские буквы, цифры, «_», «.», «@», «-», до 100 символов"}
	}
	return nil
}
