package main

import (
	"errors"

	"ipeye-access/internal/config"
	"ipeye-access/internal/docs"
	"ipeye-access/internal/documentsgw"
	"ipeye-access/internal/service"
)

// Путь распознавания рабочего цикла run (шаг 10.4): прежний ocrsvc или сервис
// documents. Автомат получает тот же docs.Processor и проверку готовности; старый
// путь остаётся за флагом до шага 10.5 (A/B-проверка).

type ocrSource struct {
	mode   string
	health service.HealthChecker
	// pdf — текстовый слой PDF без обёрток (для кэша --ocr-cache).
	pdf  docs.PDFTextExtractor
	proc *docs.Processor
}

func newOCRSource(cfg config.Config) (ocrSource, error) {
	dc := cfg.Documents
	if dc.EGRNEngine != "tesseract" {
		return ocrSource{}, errors.New("run: пока поддерживается только documents.egrn_engine: tesseract")
	}
	if dc.OCRMode == config.OCRDocuments {
		return newDocumentsOCR(cfg)
	}
	ocr, err := docs.NewOCRService(dc.OCRURL, dc.EGRNEngine, dc.OCRTimeout)
	if err != nil {
		return ocrSource{}, err
	}
	proc := &docs.Processor{
		Passport: ocr.WithPassportMaxSide(dc.PassportMaxSide),
		PDF:      ocr,
		OCR:      ocr.WithPrep(dc.OCRPrep).WithLayout(dc.OCRLayout).WithMaxSide(dc.TesseractMaxSide),
	}
	if dc.EGRNFallbackEngine == "paddle" {
		// Запасной OCR — второй экземпляр ocrsvc; если он не отвечает, проверка
		// заявки завершится ошибкой OCR и будет повторена (как при сбое основного).
		paddle, err := docs.NewOCRService(dc.PaddleURL, "paddle", dc.OCRTimeout)
		if err != nil {
			return ocrSource{}, err
		}
		proc.Fallback = paddle.WithMaxSide(dc.PaddleMaxSide)
	}
	return ocrSource{mode: config.OCRLegacy, health: ocr, pdf: ocr, proc: proc}, nil
}

// newDocumentsOCR — те же параметры распознавания, но через сервис documents:
// основной экземпляр (паспорт, Tesseract, PDF) и экземпляр PaddleOCR.
func newDocumentsOCR(cfg config.Config) (ocrSource, error) {
	dc := cfg.Documents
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
		paddle, err := documentsgw.New(documentsgw.Options{
			BaseURL: cfg.DocumentsPaddleURL, Token: cfg.DocumentsToken, Engine: "paddle", Timeout: dc.OCRTimeout,
		})
		if err != nil {
			return ocrSource{}, err
		}
		proc.Fallback = paddle.WithMaxSide(dc.PaddleMaxSide)
	}
	return ocrSource{mode: config.OCRDocuments, health: main, pdf: main, proc: proc}, nil
}
