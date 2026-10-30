package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"bitrix-auto/services/video-access/internal/doccache"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/workflow"
)

// Кэш run (--ocr-cache) — тот же каталог и формат, что у evaluate --ocr-cache:
// скачанные файлы, контакты и результаты распознавания по хешу файла. Нужен для
// повторных теневых прогонов по архиву (шаг 10.0a: эталон решений). Без флага
// поведение run не меняется. Каталог — в out/ (в .gitignore), содержит ПДн: его
// содержимое не читается и в консоль не выводится.

// cachedPortal — workflow.Portal, отдающий скачанные файлы и контакты из кэша.
// Сделки (ListDeals) всегда читаются с портала: набор и состав заявок — живые.
type cachedPortal struct {
	workflow.Portal
	cache *doccache.Cache
}

func (p cachedPortal) GetContact(ctx context.Context, id int64) (bitrix.Contact, error) {
	key := strconv.FormatInt(id, 10)
	var c bitrix.Contact
	if p.cache.GetJSON("contacts", key, &c) {
		return c, nil
	}
	c, err := p.Portal.GetContact(ctx, id)
	if err == nil {
		p.cache.PutJSON("contacts", key, c)
	}
	return c, err
}

func (p cachedPortal) DownloadFile(ctx context.Context, ref bitrix.FileRef, maxBytes int64) (bitrix.File, error) {
	if data, ok := p.cache.GetFile(ref); ok {
		if maxBytes > 0 && int64(len(data)) > maxBytes {
			clear(data)
			return bitrix.File{}, &bitrix.Error{Kind: bitrix.KindBadRequest, Err: bitrix.ErrFileTooLarge,
				Description: fmt.Sprintf("файл из кэша больше предела %d МБ", maxBytes>>20)}
		}
		return bitrix.File{Ref: ref, Data: data}, nil
	}
	f, err := p.Portal.DownloadFile(ctx, ref, maxBytes)
	if err == nil {
		p.cache.PutFile(ref, f.Data)
	}
	return f, err
}

// wrapProcessor оборачивает распознавание обработчика документов кэшем.
// passportKey — ключ паспорта с параметрами распознавания (как у evaluate).
func wrapProcessor(proc *docs.Processor, svc docs.PDFTextExtractor, cache *doccache.Cache, passportKey string) {
	proc.Passport = doccache.NewPassport(cache, proc.Passport, passportKey)
	proc.PDF = doccache.NewPDF(cache, svc)
	proc.OCR = doccache.NewText(cache, proc.OCR)
	if proc.Fallback != nil {
		proc.Fallback = doccache.NewText(cache, proc.Fallback)
	}
}

var errCacheDir = errors.New("--cache-dir: нужен каталог кэша")

// openRunCache открывает кэш для run; ocr включает кэширование распознавания.
func openRunCache(dir string) (*doccache.Cache, error) {
	if dir == "" {
		return nil, errCacheDir
	}
	c, err := doccache.New(dir)
	if err != nil {
		return nil, fmt.Errorf("кэш %s: %w", dir, err)
	}
	c.OCR = true
	return c, nil
}
