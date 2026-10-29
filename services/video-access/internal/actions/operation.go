package actions

import (
	"context"
	"strconv"
)

type operationKey struct{}

// WithOperation помечает контекст изменяющего действия шагом журнала и номером
// попытки заявки (store.Request.Attempt). По метке шлюз-адаптер строит
// детерминированный ключ идемпотентности: один и тот же шаг одной попытки — один
// ключ, новая попытка после возврата сделки — новый ключ.
func WithOperation(ctx context.Context, step string, attempt int) context.Context {
	return context.WithValue(ctx, operationKey{}, step+"."+strconv.Itoa(attempt))
}

// OperationFrom возвращает метку WithOperation («<шаг>.<попытка>»); false — метки нет.
func OperationFrom(ctx context.Context) (string, bool) {
	op, ok := ctx.Value(operationKey{}).(string)
	return op, ok && op != ""
}
