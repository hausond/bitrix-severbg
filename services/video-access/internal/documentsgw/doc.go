// Package documentsgw — распознавание документов через сервис documents (клиент
// bitrix-auto/clients/go/documents). Реализует интерфейсы автомата
// docs.PassportRecognizer, docs.TextRecognizer, docs.PDFTextExtractor и
// workflow.HealthChecker.
//
// Ошибки сводятся к ошибкам docs: файл жильца не
// читается или не того формата (400 с param=body) — docs.ErrUnsupported;
// сервис недоступен, движок не включён, токен не принят — docs.ErrServiceUnavailable
// (заявка ждёт сервис); прочие ответы — ошибка без маркера (повтор до
// max_attempts). Повторов в клиенте нет: их делает автомат.
package documentsgw
