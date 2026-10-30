package docs

import (
	"context"
	"errors"
)

// PassportResult — ФИО, распознанное на странице паспорта.
type PassportResult struct {
	Person   Person
	DocType  string // INTPASSPORT_2011, INTPASSPORT_1997, … или NONE
	MRZ      Person // ФИО из машиночитаемой зоны, если она прочиталась
	MRZValid bool   // контрольные суммы MRZ сошлись
}

// Recognized — ФИО найдено (фамилия и имя).
func (p PassportResult) Recognized() bool { return p.Person.Last != "" && p.Person.First != "" }

// PassportRecognizer распознаёт паспорт РФ. Реализация: RussianDocsOCR в сервисе
// documents (адаптер documentsgw); позже — Yandex Vision OCR (модель passport).
// На вход — байты файла (картинка или PDF). Возвращает все найденные
// документы; пустой срез — паспорт не найден.
type PassportRecognizer interface {
	RecognizePassport(ctx context.Context, data []byte) ([]PassportResult, error)
}

// TextRecognizer — OCR произвольного документа (фото/скан выписки ЕГРН).
// Возвращает текст по страницам.
type TextRecognizer interface {
	RecognizeText(ctx context.Context, data []byte) ([]string, error)
	Name() string
}

// PDFTextExtractor — текстовый слой PDF без OCR.
type PDFTextExtractor interface {
	ExtractPDFText(ctx context.Context, data []byte) ([]string, error)
}

// ErrUnsupported — файл не удалось прочитать как изображение или PDF.
var ErrUnsupported = errors.New("формат файла не поддерживается")

// ErrServiceUnavailable — сервис распознавания не отвечает или движок не включён.
var ErrServiceUnavailable = errors.New("сервис распознавания недоступен")

// PrepModes — предобработка изображения перед Tesseract (параметр prep сервиса documents).
var PrepModes = []string{"basic", "deskew", "norm", "adaptive"}
