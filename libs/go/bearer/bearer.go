package bearer

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"

	"bitrix-auto/libs/go/accesslog"
	"bitrix-auto/libs/go/problem"
)

// envNameRe — часть имени переменной окружения в UPPER_SNAKE_CASE: префикс сервиса
// (BITRIX_GW, DOCUMENTS) и имя вызывающего (VIDEO_ACCESS, PARKING).
var envNameRe = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$`)

type callerKey struct{}

// Authenticator проверяет токены вызывающих. Создаётся через New или FromEnv;
// нулевое значение не используется.
type Authenticator struct {
	callers []caller
}

type caller struct {
	name string
	hash [sha256.Size]byte
}

// New создаёт проверку по токенам tokens: имя вызывающего (kebab-case,
// например video-access) → токен. Пустые токены и одинаковые токены у разных
// вызывающих — ошибка конфигурации (значения токенов в ошибку не попадают).
func New(tokens map[string]string) (*Authenticator, error) {
	if len(tokens) == 0 {
		return nil, errors.New("не задан ни один токен вызывающего")
	}
	names := make([]string, 0, len(tokens))
	for name := range tokens {
		names = append(names, name)
	}
	sort.Strings(names)

	a := &Authenticator{}
	seen := map[[sha256.Size]byte]string{}
	for _, name := range names {
		if name == "" {
			return nil, errors.New("пустое имя вызывающего")
		}
		token := tokens[name]
		if strings.TrimSpace(token) == "" {
			return nil, fmt.Errorf("пустой токен вызывающего %s", name)
		}
		h := sha256.Sum256([]byte(token))
		if other, ok := seen[h]; ok {
			return nil, fmt.Errorf("у вызывающих %s и %s одинаковый токен", other, name)
		}
		seen[h] = name
		a.callers = append(a.callers, caller{name: name, hash: h})
	}
	return a, nil
}

// FromEnv читает токены из переменных окружения <prefix>_TOKEN_<CALLER>
// (например, BITRIX_GW_TOKEN_VIDEO_ACCESS → вызывающий video-access).
func FromEnv(prefix string) (*Authenticator, error) {
	return parseEnv(prefix, os.Environ())
}

func parseEnv(prefix string, environ []string) (*Authenticator, error) {
	if !envNameRe.MatchString(prefix) {
		return nil, fmt.Errorf("префикс %q: ожидается UPPER_SNAKE_CASE", prefix)
	}
	head := prefix + "_TOKEN_"
	tokens := map[string]string{}
	for _, kv := range environ {
		key, value, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(key, head) {
			continue
		}
		suffix := strings.TrimPrefix(key, head)
		if !envNameRe.MatchString(suffix) {
			return nil, fmt.Errorf("переменная %s: имя вызывающего ожидается в UPPER_SNAKE_CASE", key)
		}
		tokens[strings.ToLower(strings.ReplaceAll(suffix, "_", "-"))] = value
	}
	if len(tokens) == 0 {
		return nil, fmt.Errorf("нет ни одной переменной %s<CALLER>", head)
	}
	return New(tokens)
}

// Callers — имена вызывающих по алфавиту (для журнала при старте, без токенов).
func (a *Authenticator) Callers() []string {
	out := make([]string, 0, len(a.callers))
	for _, c := range a.callers {
		out = append(out, c.name)
	}
	return out
}

// Middleware пропускает запрос с верным токеном, кладёт имя вызывающего в
// context (и в журнал запросов, см. accesslog.SetCaller); иначе — 401
// problem+json. Служебные эндпоинты (/healthz, /readyz, /metrics) этим
// middleware не оборачиваются.
func (a *Authenticator) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := a.Authenticate(r.Header.Get("Authorization"))
		if !ok {
			problem.Unauthorized(w, r)
			return
		}
		accesslog.SetCaller(r.Context(), name)
		next.ServeHTTP(w, r.WithContext(WithCaller(r.Context(), name)))
	})
}

// Authenticate сравнивает хеши токенов: длина хеша постоянна, а перебираются
// все вызывающие — время ответа не зависит ни от токена, ни от того, чей он.
func (a *Authenticator) Authenticate(header string) (string, bool) {
	scheme, token, ok := strings.Cut(strings.TrimSpace(header), " ")
	token = strings.TrimSpace(token)
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", false
	}
	h := sha256.Sum256([]byte(token))
	found := ""
	for _, c := range a.callers {
		if subtle.ConstantTimeCompare(h[:], c.hash[:]) == 1 {
			found = c.name
		}
	}
	return found, found != ""
}

// WithCaller возвращает context с именем вызывающего.
func WithCaller(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, callerKey{}, name)
}

// CallerFromContext возвращает имя вызывающего; false — запрос не прошёл Middleware.
func CallerFromContext(ctx context.Context) (string, bool) {
	name, ok := ctx.Value(callerKey{}).(string)
	return name, ok && name != ""
}
