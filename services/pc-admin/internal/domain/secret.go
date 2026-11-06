package domain

import "log/slog"

// Secret — секрет (пароль машины для входа по SSH). При печати, логировании и
// разборе в JSON показывает заглушку; значение отдаёт только Reveal — для
// подключения. Пустая строка — секрет не задан.
type Secret string

// String скрывает значение (fmt %v и %s).
func (Secret) String() string { return "[скрыто]" }

// GoString скрывает значение (fmt %#v).
func (Secret) GoString() string { return `"[скрыто]"` }

// LogValue скрывает значение в slog.
func (Secret) LogValue() slog.Value { return slog.StringValue("[скрыто]") }

// MarshalText скрывает значение в JSON и текстовых форматах.
func (Secret) MarshalText() ([]byte, error) { return []byte("[скрыто]"), nil }

// Reveal возвращает значение секрета.
func (s Secret) Reveal() string { return string(s) }

// Ptr — указатель на значение секрета снаружи хранилища (для SQL): пустая строка
// даёт nil — «секрет не задан».
func (s Secret) Ptr() *string {
	if s == "" {
		return nil
	}
	v := string(s)
	return &v
}
