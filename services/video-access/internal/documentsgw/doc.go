// Package documentsgw — распознавание документов через сервис documents (клиент
// bitrix-auto/clients/go/documents). Реализует те же интерфейсы, что
// docs.OCRService (клиент старого ocrsvc): docs.PassportRecognizer,
// docs.TextRecognizer, docs.PDFTextExtractor и service.HealthChecker, — автомат
// не знает, каким путём идёт распознавание (переключатель run --ocr).
//
// Ошибки сводятся к ошибкам docs, как у старого клиента: файл жильца не
// читается или не того формата (400 с param=body) — docs.ErrUnsupported;
// сервис недоступен, движок не включён, токен не принят — docs.ErrServiceUnavailable
// (заявка ждёт сервис); прочие ответы — ошибка без маркера (повтор до
// max_attempts). Повторов в клиенте нет: их делает автомат.
package documentsgw
