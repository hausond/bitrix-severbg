package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"ipeye-access/internal/bitrix"
	"ipeye-access/internal/docs"
	"ipeye-access/internal/service"
)

// Кэш run (--ocr-cache) — тот же каталог и формат, что у evaluate --ocr-cache:
// скачанные файлы, контакты и результаты распознавания по хешу файла. Нужен для
// повторных теневых прогонов по архиву (шаг 10.0a: эталон решений). Без флага
// поведение run не меняется. Каталог — в out/ (в .gitignore), содержит ПДн: его
// содержимое не читается и в консоль не выводится.

// cachedPortal — service.Portal, отдающий скачанные файлы и контакты из кэша.
// Сделки (ListDeals) всегда читаются с портала: набор и состав заявок — живые.
type cachedPortal struct {
	service.Portal
	cache *evalCache
}

func (p cachedPortal) GetContact(ctx context.Context, id int64) (bitrix.Contact, error) {
	key := strconv.FormatInt(id, 10)
	var c bitrix.Contact
	if p.cache.getJSON("contacts", key, &c) {
		return c, nil
	}
	c, err := p.Portal.GetContact(ctx, id)
	if err == nil {
		p.cache.putJSON("contacts", key, c)
	}
	return c, err
}

func (p cachedPortal) DownloadFile(ctx context.Context, ref bitrix.FileRef, maxBytes int64) (bitrix.File, error) {
	if data, ok := p.cache.getFile(ref); ok {
		if maxBytes > 0 && int64(len(data)) > maxBytes {
			clear(data)
			return bitrix.File{}, &bitrix.Error{Kind: bitrix.KindBadRequest, Err: bitrix.ErrFileTooLarge,
				Description: fmt.Sprintf("файл из кэша больше предела %d МБ", maxBytes>>20)}
		}
		return bitrix.File{Ref: ref, Data: data}, nil
	}
	f, err := p.Portal.DownloadFile(ctx, ref, maxBytes)
	if err == nil {
		p.cache.putFile(ref, f.Data)
	}
	return f, err
}

// wrapProcessor оборачивает распознавание обработчика документов кэшем.
// passportKey — ключ паспорта с параметрами распознавания (как у evaluate).
func wrapProcessor(proc *docs.Processor, svc docs.PDFTextExtractor, cache *evalCache, passportKey string) {
	proc.Passport = cachedPassport{cache, proc.Passport, passportKey}
	proc.PDF = cachedPDF{cache, svc}
	proc.OCR = cachedText{cache, proc.OCR}
	if proc.Fallback != nil {
		proc.Fallback = cachedText{cache, proc.Fallback}
	}
}

var errCacheDir = errors.New("--cache-dir: нужен каталог кэша")

// openRunCache открывает кэш для run; ocr включает кэширование распознавания.
func openRunCache(dir string) (*evalCache, error) {
	if dir == "" {
		return nil, errCacheDir
	}
	c, err := newEvalCache(dir)
	if err != nil {
		return nil, fmt.Errorf("кэш %s: %w", dir, err)
	}
	c.ocr = true
	return c, nil
}
