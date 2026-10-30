// Package ipeyegw — ЛК IPEYE через сервис ipeye-gateway (клиент
// bitrix-auto/clients/go/ipeye-gateway). Реализует workflow.IPEYEReader
// (Snapshot — тот же *ipeye.Snapshot, что у прямого клиента), actions.UserAdmin
// (смена пароля, удаление) и actions.LKAdmin (создание, права «эфир и архив») с
// ошибками *ipeye.Error — автомат не знает, каким путём идут данные
// (переключатель ipeye.mode).
//
// Изменения идут с детерминированным Idempotency-Key: сделка, шаг журнала и
// попытка заявки (actions.WithDeal, actions.WithOperation). Повторов изменений
// нет: неоднозначный исход (504, сеть) — ошибка без NotApplied, автомат такое
// изменение не повторяет вслепую.
package ipeyegw
