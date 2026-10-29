package domain

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"time"
)

// MinIdempotencyTTL — сколько как минимум хранится ключ идемпотентности (стандарт §6.5).
const MinIdempotencyTTL = 24 * time.Hour

var idempotencyKeyRe = regexp.MustCompile(`^[a-z0-9-]+:[A-Za-z0-9_.:-]+$`)

// ValidIdempotencyKey — ключ по контракту: <caller>:<entity>:<id>:<action>[:<attempt>], 3–200 символов.
func ValidIdempotencyKey(key string) bool {
	return len(key) >= 3 && len(key) <= 200 && idempotencyKeyRe.MatchString(key)
}

// RequestFingerprint — отпечаток запроса для ключа идемпотентности: эндпоинт,
// объект (логин из пути) и тело. Тело несёт пароль жильца, поэтому отпечаток —
// HMAC-SHA256 с секретом базы шлюза (secret), а не голый хеш: по отпечатку без
// секрета пароль не подобрать. Само тело не хранится.
func RequestFingerprint(secret []byte, op Operation, target string, body []byte) string {
	h := hmac.New(sha256.New, secret)
	h.Write([]byte(op))
	h.Write([]byte{0})
	h.Write([]byte(target))
	h.Write([]byte{0})
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// IsStorableResult — сохранять ли ответ под ключом: успех (2xx) и неизвестный
// исход (504 — повтор с тем же ключом не должен снова менять IPEYE). Остальные
// ошибки означают, что изменение точно не выполнено: ключ освобождается.
func IsStorableResult(status int) bool {
	return (status >= 200 && status < 300) || status == 504
}
