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

// RequestFingerprint — отпечаток запроса для ключа идемпотентности: эндпоинт,
// объект (id машины из пути) и тело. Секретов в телах нет, поэтому хватает
// SHA-256; само тело не хранится (в нём может быть ФИО ответственного).
func RequestFingerprint(op Operation, target string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(op))
	h.Write([]byte{0})
	h.Write([]byte(target))
	h.Write([]byte{0})
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}
