package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Processor получает из файлов распознанные данные. Все движки — за
// интерфейсами, чтобы подменять их (Yandex Vision, другой OCR, тестовые моки).
type Processor struct {
	Passport PassportRecognizer
	PDF      PDFTextExtractor
	OCR      TextRecognizer
	// Fallback — запасной OCR (PaddleOCR): если основной на фото/скане
	// выписки не нашёл адрес или правообладателей. nil — не используется.
	Fallback TextRecognizer
}

// PassportFile — результат распознавания одного файла паспорта.
type PassportFile struct {
	Format    Format
	Documents []PassportResult
}

// RecognizePassport распознаёт файл паспорта (картинка или PDF).
func (p *Processor) RecognizePassport(ctx context.Context, data []byte) (PassportFile, error) {
	f := PassportFile{Format: DetectFormat(data)}
	if !f.Format.Supported() {
		return f, fmt.Errorf("%w: %s", ErrUnsupported, f.Format)
	}
	docs, err := p.Passport.RecognizePassport(ctx, data)
	f.Documents = docs
	return f, err
}

// EGRNText — текст выписки и способ, которым он получен.
type EGRNText struct {
	Format Format
	Source SourceKind
	Text   string // ПДн — не выводить, для отладки только MaskText
	// Engines — чем получен текст: pdf и/или движок OCR.
	Engines []string
}

// ExtractEGRNText достаёт текст выписки: из текстового слоя PDF напрямую,
// из сканов и фото — через OCR.
func (p *Processor) ExtractEGRNText(ctx context.Context, data []byte) (EGRNText, error) {
	r := EGRNText{Format: DetectFormat(data), Source: SourceNone}
	if !r.Format.Supported() {
		return r, fmt.Errorf("%w: %s", ErrUnsupported, r.Format)
	}
	if r.Format == FormatPDF && p.PDF != nil {
		pages, err := p.PDF.ExtractPDFText(ctx, data)
		if err != nil && !errors.Is(err, ErrUnsupported) {
			return r, err
		}
		if text := strings.Join(pages, "\n"); hasUsefulText(text) {
			r.Source, r.Text = SourcePDFText, text
			e := ParseEGRN(text)
			if p.OCR == nil || !NeedsFallback(e) && e.Kind != KindUnknown {
				return r, nil
			}
			// Текстовый слой есть, но главного в нём нет: испорченная кодировка
			// шрифта, часть страниц картинкой. Дополнительно — OCR страниц.
			ocr, err := p.OCR.RecognizeText(ctx, data)
			if err != nil {
				return r, err
			}
			r.Engines = []string{"pdf", p.OCR.Name()}
			r.Text += "\n" + strings.Join(ocr, "\n")
			return r, nil
		}
	}
	if p.OCR == nil {
		return r, fmt.Errorf("%w: OCR не настроен", ErrServiceUnavailable)
	}
	pages, err := p.OCR.RecognizeText(ctx, data)
	if err != nil {
		return r, err
	}
	r.Source = SourcePhoto
	if r.Format == FormatPDF {
		r.Source = SourcePDFScan
	}
	r.Text = strings.Join(pages, "\n")
	r.Engines = []string{p.OCR.Name()}
	return r, nil
}

// FallbackText распознаёт файл запасным OCR. Решение, нужен ли он, —
// по объединённому разбору всех файлов поля (NeedsFallback), а не по
// отдельному файлу: фото первой страницы без правообладателей — норма, если
// они есть на фото второй.
func (p *Processor) FallbackText(ctx context.Context, data []byte) (string, error) {
	if p.Fallback == nil {
		return "", fmt.Errorf("%w: запасной OCR не настроен", ErrServiceUnavailable)
	}
	pages, err := p.Fallback.RecognizeText(ctx, data)
	if err != nil {
		return "", fmt.Errorf("запасной OCR %s: %w", p.Fallback.Name(), err)
	}
	return strings.Join(pages, "\n"), nil
}

// UsesOCR — текст файла получен OCR (фото или скан): такой файл можно
// перечитать запасным OCR.
func (t EGRNText) UsesOCR() bool { return t.Source == SourcePhoto || t.Source == SourcePDFScan }

// NeedsFallback — по тексту основного OCR не найдено главное: адрес с домом
// или правообладатели (если они не скрыты). Договор или другой документ
// запасным OCR не перечитываем — он не станет выпиской.
func NeedsFallback(e EGRN) bool {
	if e.Kind.Wrong() {
		return false
	}
	noAddr := !e.AddressFound || e.Address.House == ""
	noOwners := len(e.Owners) == 0 && !e.OwnersHidden && !e.OwnersLegal
	return noAddr || noOwners
}

// FallbackFile — файл выписки, распознанный основным OCR: кандидат на
// перечитывание запасным. Text — текст основного OCR.
type FallbackFile struct {
	Data []byte
	Text string
}

// FallbackResult — итог запасного OCR по файлам поля.
type FallbackResult struct {
	Texts []string // тексты запасного OCR в порядке обработки
	Files int      // сколько файлов перечитано
	EGRN  EGRN     // разбор всех текстов вместе (основные + запасные)
}

// RunFallback перечитывает файлы запасным OCR, если по всем текстам поля
// вместе (texts — PDF и основной OCR) не найдено главное (NeedsFallback).
// Сначала — файлы, опознанные как выписка, затем вид не определён, затем
// прочие документы. enough != nil — после каждого файла проверка, не пора ли
// остановиться (FallbackEnough); nil — перечитываются все файлы. При ошибке
// обработка прекращается: возвращается уже сделанное и ошибка.
func (p *Processor) RunFallback(ctx context.Context, texts []string, files []FallbackFile, enough func(EGRN) bool) (FallbackResult, error) {
	res := FallbackResult{EGRN: ParseEGRNFiles(texts)}
	if len(files) == 0 || !NeedsFallback(res.EGRN) {
		return res, nil
	}
	all := append([]string(nil), texts...)
	for _, i := range fallbackOrder(files) {
		t, err := p.FallbackText(ctx, files[i].Data)
		// Байты файла больше не нужны: освобождаем сразу, не дожидаясь возврата
		// вызывающему (в сделке может быть несколько сканов по несколько МБ).
		clear(files[i].Data)
		files[i].Data = nil
		if err != nil {
			return res, err
		}
		res.Texts = append(res.Texts, t)
		res.Files++
		all = append(all, t)
		res.EGRN = ParseEGRNFiles(all)
		if enough != nil && enough(res.EGRN) {
			break
		}
	}
	return res, nil
}

// fallbackOrder — порядок перечитывания: выписки, вид не определён, другие документы.
func fallbackOrder(files []FallbackFile) []int {
	rank := func(f FallbackFile) int {
		e := ParseEGRN(f.Text)
		switch {
		case e.IsEGRN:
			return 0
		case e.Kind.Wrong():
			return 2
		}
		return 1
	}
	var order []int
	for r := 0; r <= 2; r++ {
		for i, f := range files {
			if rank(f) == r {
				order = append(order, i)
			}
		}
	}
	return order
}

// egrnFixable — причины REVIEW, которые может снять другой текст выписки.
var egrnFixable = map[string]bool{
	ReasonEGRNNotRecognized: true, ReasonOwnersNotFound: true, ReasonOwnerInitials: true,
	ReasonOwnerPartial: true, ReasonOwnerMismatch: true, ReasonOwnerUncertain: true, ReasonAddressNotFound: true,
	ReasonAddressNoFlat: true, ReasonAddressMismatch: true,
}

// FallbackEnough — условие остановки запасного OCR: главное найдено и сверка
// не даёт ни одной причины, которую мог бы исправить текст ещё одного файла.
// Тогда остальные файлы перечитывать незачем: вердикт они уже не улучшат.
func FallbackEnough(in CheckInput, cfg CheckConfig) func(EGRN) bool {
	return func(e EGRN) bool {
		if NeedsFallback(e) {
			return false
		}
		in.EGRN = e
		for _, r := range Check(in, cfg).Reasons {
			if egrnFixable[r] {
				return false
			}
		}
		return true
	}
}
