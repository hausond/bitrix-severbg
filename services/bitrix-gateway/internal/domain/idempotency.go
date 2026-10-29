package domain

import (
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

// RequestHash — отпечаток запроса для ключа идемпотентности: эндпоинт, объект
// (путь) и тело. Само тело (ПДн, пароль) не хранится — только хеш.
func RequestHash(op Operation, target string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(op))
	h.Write([]byte{0})
	h.Write([]byte(target))
	h.Write([]byte{0})
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// IsStorableResult — сохранять ли ответ под ключом: успех (2xx) и неизвестный
// исход (504 — повтор с тем же ключом не должен снова писать в портал). Остальные
// ошибки означают, что запись точно не выполнена: ключ освобождается.
func IsStorableResult(status int) bool {
	return (status >= 200 && status < 300) || status == 504
}

// StageSemantics — смысл стадии по SEMANTICS портала: S — success, F — failure,
// иначе in_progress.
func StageSemantics(code string) string {
	switch code {
	case "S", "s":
		return "success"
	case "F", "f":
		return "failure"
	}
	return "in_progress"
}
