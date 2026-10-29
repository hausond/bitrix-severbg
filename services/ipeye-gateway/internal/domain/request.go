package domain

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Пределы полей запросов (контракт api/ipeye-gateway.v1.yaml).
const (
	MaxDevcodes   = 200
	MaxDevcodeLen = 64
	MaxCommentLen = 255
)

// loginRe — логин псевдопользователя, который примет ЛК: 3–30 латинских букв,
// цифр, «_» и «-».
var loginRe = regexp.MustCompile(`^[A-Za-z0-9_-]{3,30}$`)

// passwordRe — пароль псевдопользователя: 3–16 таких же символов.
var passwordRe = regexp.MustCompile(`^[A-Za-z0-9_-]{3,16}$`)

// ValidLogin — логин по правилам ЛК.
func ValidLogin(login string) bool { return loginRe.MatchString(login) }

// ValidPassword — пароль по правилам ЛК.
func ValidPassword(password string) bool { return passwordRe.MatchString(password) }

// FieldError — поле запроса не прошло проверку (400 validation_failed). Значение
// поля в текст не попадает.
type FieldError struct{ Field, Reason string }

func (e *FieldError) Error() string { return e.Field + ": " + e.Reason }

// CheckLogin проверяет логин из пути или тела.
func CheckLogin(field, login string) error {
	if !ValidLogin(login) {
		return &FieldError{Field: field, Reason: "ожидается 3–30 латинских букв, цифр, «_» или «-»"}
	}
	return nil
}

// CheckPassword проверяет пароль; nil — поле не передано.
func CheckPassword(password *string) error {
	switch {
	case password == nil:
		return &FieldError{Reason: "обязательное поле", Field: "password"}
	case !ValidPassword(*password):
		return &FieldError{Reason: "ожидается 3–16 латинских букв, цифр, «_» или «-»", Field: "password"}
	}
	return nil
}

// CheckDevcodes проверяет список камер: 1–200 разных кодов по 1–64 символа.
func CheckDevcodes(devcodes []string) error {
	if len(devcodes) == 0 {
		return &FieldError{Field: "devcodes", Reason: "нужна хотя бы одна камера"}
	}
	if len(devcodes) > MaxDevcodes {
		return &FieldError{Field: "devcodes", Reason: fmt.Sprintf("не больше %d камер", MaxDevcodes)}
	}
	seen := make(map[string]bool, len(devcodes))
	for i, d := range devcodes {
		n := utf8.RuneCountInString(d)
		if n == 0 || n > MaxDevcodeLen || strings.TrimSpace(d) != d {
			return &FieldError{Field: fmt.Sprintf("devcodes[%d]", i), Reason: "ожидается код камеры 1–64 символа без пробелов по краям"}
		}
		if seen[d] {
			return &FieldError{Field: fmt.Sprintf("devcodes[%d]", i), Reason: "камера повторяется"}
		}
		seen[d] = true
	}
	return nil
}

// CheckComment проверяет комментарий в ЛК; nil — не передан.
func CheckComment(comment *string) error {
	if comment != nil && utf8.RuneCountInString(*comment) > MaxCommentLen {
		return &FieldError{Field: "comment", Reason: fmt.Sprintf("не больше %d символов", MaxCommentLen)}
	}
	return nil
}

// CheckUserGroup проверяет явную группу псевдопользователей; nil — не передана.
func CheckUserGroup(id *int64) error {
	if id != nil && *id < 1 {
		return &FieldError{Field: "user_group_id", Reason: "ожидается id группы больше 0"}
	}
	return nil
}
