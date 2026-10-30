package actions

import (
	"context"
	"strconv"
)

type operationKey struct{}

type dealKey struct{}

// WithOperation помечает контекст изменяющего действия шагом журнала и номером
// попытки заявки (requests.State.Attempt). По метке шлюз-адаптер строит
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

// WithDeal помечает контекст изменяющего действия сделкой: по ней (вместе с
// WithOperation) шлюз-адаптер IPEYE строит ключ идемпотентности — в методах
// UserAdmin и LKAdmin сделки нет, а логин (ПДн) в ключ не входит.
func WithDeal(ctx context.Context, dealID int64) context.Context {
	return context.WithValue(ctx, dealKey{}, dealID)
}

// DealFrom возвращает сделку из WithDeal; false — метки нет.
func DealFrom(ctx context.Context) (int64, bool) {
	id, ok := ctx.Value(dealKey{}).(int64)
	return id, ok && id > 0
}
