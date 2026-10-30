package app

import (
	"errors"

	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/documentsgw"
	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/workflow"
)

// Распознавание рабочего цикла run — сервис documents: основной экземпляр
// (паспорт, Tesseract, PDF) и экземпляр PaddleOCR (запасной OCR).

type ocrSource struct {
	health workflow.HealthChecker
	// pdf — текстовый слой PDF без обёрток (для кэша --ocr-cache).
	pdf  docs.PDFTextExtractor
	proc *docs.Processor
}

func newOCRSource(cfg config.Config) (ocrSource, error) {
	dc := cfg.Documents
	if dc.EGRNEngine != "tesseract" {
		return ocrSource{}, errors.New("run: пока поддерживается только documents.egrn_engine: tesseract")
	}
	if err := cfg.RequireDocuments(); err != nil {
		return ocrSource{}, err
	}
	main, err := documentsgw.New(documentsgw.Options{
		BaseURL: cfg.DocumentsURL, Token: cfg.DocumentsToken, Engine: dc.EGRNEngine, Timeout: dc.OCRTimeout,
	})
	if err != nil {
		return ocrSource{}, err
	}
	proc := &docs.Processor{
		Passport: main.WithPassportMaxSide(dc.PassportMaxSide),
		PDF:      main,
		OCR:      main.WithPrep(dc.OCRPrep).WithLayout(dc.OCRLayout).WithMaxSide(dc.TesseractMaxSide),
	}
	if dc.EGRNFallbackEngine == "paddle" {
		// Запасной OCR — экземпляр PaddleOCR; если он не отвечает, проверка заявки
		// завершится ошибкой OCR и будет повторена (как при сбое основного).
		paddle, err := documentsgw.New(documentsgw.Options{
			BaseURL: cfg.DocumentsPaddleURL, Token: cfg.DocumentsToken, Engine: "paddle", Timeout: dc.OCRTimeout,
		})
		if err != nil {
			return ocrSource{}, err
		}
		proc.Fallback = paddle.WithMaxSide(dc.PaddleMaxSide)
	}
	return ocrSource{health: main, pdf: main, proc: proc}, nil
}
