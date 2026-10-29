package reqid

import (
	"context"
	"net/http"

	"github.com/google/uuid"
)

// Header — имя заголовка сквозного идентификатора.
const Header = "X-Request-ID"

type ctxKey struct{}

// New создаёт идентификатор UUIDv7. Пустая строка — системный генератор
// случайных чисел недоступен (тогда запрос обрабатывается без идентификатора).
func New() string {
	id, err := uuid.NewV7()
	if err != nil {
		return ""
	}
	return id.String()
}

// Valid сообщает, годится ли значение входящего заголовка: только UUID в
// каноническом виде. Произвольный текст в логи не попадает.
func Valid(id string) bool {
	if len(id) != 36 {
		return false
	}
	_, err := uuid.Parse(id)
	return err == nil
}

// WithID возвращает context с идентификатором id. Нужен, когда запрос порождает
// не входящий HTTP-запрос, а фоновая работа (например, цикл обработки).
func WithID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// FromContext возвращает идентификатор из context; пустая строка — его нет.
func FromContext(ctx context.Context) string {
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}

// Middleware принимает X-Request-ID запроса (если это UUID) или создаёт новый,
// кладёт его в context и сразу выставляет в заголовке ответа.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(Header)
		if !Valid(id) {
			id = New()
		}
		if id == "" {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set(Header, id)
		next.ServeHTTP(w, r.WithContext(WithID(r.Context(), id)))
	})
}

// EditRequest выставляет X-Request-ID исходящего запроса из ctx; без
// идентификатора в ctx заголовок не трогает (получатель создаст свой).
// Сигнатура совпадает с RequestEditorFn клиентов, сгенерированных oapi-codegen.
func EditRequest(ctx context.Context, req *http.Request) error {
	if id := FromContext(ctx); id != "" {
		req.Header.Set(Header, id)
	}
	return nil
}
