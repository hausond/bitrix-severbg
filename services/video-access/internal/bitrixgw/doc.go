// Package bitrixgw — источник данных Битрикс24 через сервис bitrix-gateway
// (клиент bitrix-auto/clients/go/bitrix-gateway). Реализует workflow.Portal,
// actions.DealWriter и справочники run (стадии, поля, история стадий, письма
// сделки) с теми же типами и ошибками, что прямой клиент internal/bitrix, —
// автомат не знает, каким путём идут данные (переключатель bitrix.mode).
//
// Записи идут с детерминированным Idempotency-Key: шаг журнала и попытка
// заявки (actions.WithOperation). Повторов записи нет: неоднозначный исход —
// bitrix.ErrOutcomeUnknown, автомат такую запись не повторяет.
package bitrixgw
