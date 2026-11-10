package domain

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// Семейство ОС машины по названию из снимка состояния (шаг 10.16c). Нужно, чтобы не ставить клиентскую платформу 1С
// на серверные ОС (терминальные серверы и службы) без осознанного решения.

// OSFamily — семейство ОС.
type OSFamily string

// Семейства ОС.
const (
	OSClient  OSFamily = "client"
	OSServer  OSFamily = "server"
	OSUnknown OSFamily = "unknown"
)

// ClassifyOS определяет семейство по названию ОС («Microsoft Windows 11 Pro», «Microsoft Windows Server 2019
// Standard»). Пустое название и названия не Windows — unknown; «server» или «сервер» в названии — server.
func ClassifyOS(name string) OSFamily {
	low := strings.ToLower(strings.TrimSpace(name))
	switch {
	case low == "":
		return OSUnknown
	case strings.Contains(low, "server") || strings.Contains(low, "сервер"):
		return OSServer
	case strings.Contains(low, "windows"):
		return OSClient
	}
	return OSUnknown
}

var (
	osParenRe = regexp.MustCompile(`\s*\([^)]*\)`)
	osBuildRe = regexp.MustCompile(`\s+\d+(?:\.\d+){2,}\b`)
	osSpaceRe = regexp.MustCompile(`\s+`)
)

// maxOSCaption — предел длины короткого названия (знаков).
const maxOSCaption = 48

// OSCaption — короткое название ОС для списка: без «Microsoft», скобок и номеров сборки. Пустое — "".
func OSCaption(name string) string {
	s := strings.TrimSpace(name)
	s = strings.TrimPrefix(s, "Microsoft ")
	s = osParenRe.ReplaceAllString(s, "")
	s = osBuildRe.ReplaceAllString(s, "")
	s = strings.TrimSpace(osSpaceRe.ReplaceAllString(s, " "))
	if utf8.RuneCountInString(s) > maxOSCaption {
		r := []rune(s)
		s = string(r[:maxOSCaption])
	}
	return s
}
