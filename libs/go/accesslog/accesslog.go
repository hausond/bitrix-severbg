package accesslog

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"bitrix-auto/libs/go/reqid"
)

// Options — настройки журнала. Нулевое значение годится.
type Options struct {
	// Path возвращает путь для журнала. Нужен, когда в пути бывают ПДн
	// (например, логин псевдопользователя) — тогда их надо маскировать.
	// nil — r.URL.Path как есть.
	Path func(r *http.Request) string
}

type entryKey struct{}

// entry — поля записи, которые заполняют внутренние middleware (caller из bearer).
type entry struct {
	caller string
}

// SetCaller запоминает вызывающего для записи журнала текущего запроса.
// Вызывается из middleware авторизации; вне Middleware ничего не делает.
func SetCaller(ctx context.Context, caller string) {
	if e, ok := ctx.Value(entryKey{}).(*entry); ok {
		e.caller = caller
	}
}

// Middleware пишет одну запись на запрос после его обработки: уровень INFO,
// для ответов 5xx — ERROR. Ставится внутри reqid.Middleware (чтобы видеть
// request_id) и снаружи авторизации (чтобы попадали и ответы 401).
func Middleware(logger *slog.Logger, opts Options) func(http.Handler) http.Handler {
	pathOf := opts.Path
	if pathOf == nil {
		pathOf = func(r *http.Request) string { return r.URL.Path }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			e := &entry{}
			rec := &recorder{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), entryKey{}, e)))

			level := slog.LevelInfo
			if rec.status >= http.StatusInternalServerError {
				level = slog.LevelError
			}
			attrs := []slog.Attr{
				slog.String("method", r.Method),
				slog.String("path", pathOf(r)),
				slog.Int("status", rec.status),
				slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
			}
			if id := reqid.FromContext(r.Context()); id != "" {
				attrs = append(attrs, slog.String("request_id", id))
			}
			if e.caller != "" {
				attrs = append(attrs, slog.String("caller", e.caller))
			}
			logger.LogAttrs(r.Context(), level, "запрос обработан", attrs...)
		})
	}
}

// recorder запоминает статус ответа.
type recorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *recorder) WriteHeader(status int) {
	if !w.wroteHeader {
		w.status = status
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *recorder) Write(b []byte) (int, error) {
	w.wroteHeader = true
	return w.ResponseWriter.Write(b)
}

// Flush пробрасывает сброс буфера (потоковые ответы, например скачивание файла).
func (w *recorder) Flush() {
	w.wroteHeader = true
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap даёт http.ResponseController доступ к исходному ResponseWriter.
func (w *recorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }
