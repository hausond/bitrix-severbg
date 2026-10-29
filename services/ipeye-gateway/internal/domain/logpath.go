package domain

import (
	"net/url"
	"strings"
)

// pseudoUsersPrefix — пути с логином псевдопользователя: /v1/pseudo-users/{login}[/…].
const pseudoUsersPrefix = "/v1/pseudo-users/"

// knownTails — части пути после логина по контракту; прочие в журнал не попадают.
var knownTails = map[string]bool{"": true, "grants": true, "password": true}

// LogPath — путь запроса для журнала. escapedPath — путь в %-кодировке
// (r.URL.EscapedPath()): логин в /v1/pseudo-users/{login}[/…] (ПДн) берётся из
// первого сегмента в декодированном виде (как его увидит маршрутизатор) и
// заменяется на mask(login), полностью остаётся только тестовый (isTest).
// Хвост не по контракту заменяется на «…» — в нём тоже может быть что угодно.
func LogPath(escapedPath string, isTest func(string) bool, mask func(string) string) string {
	if !strings.HasPrefix(escapedPath, pseudoUsersPrefix) {
		return escapedPath
	}
	rest := strings.TrimPrefix(escapedPath, pseudoUsersPrefix)
	raw, tail, hasTail := strings.Cut(rest, "/")
	if raw == "" {
		return escapedPath
	}
	login, err := url.PathUnescape(raw)
	if err != nil {
		login = raw
	}
	shown := mask(login)
	if isTest(login) {
		shown = login
	}
	out := pseudoUsersPrefix + shown
	if !hasTail {
		return out
	}
	if !knownTails[tail] {
		tail = "…"
	}
	return out + "/" + tail
}
