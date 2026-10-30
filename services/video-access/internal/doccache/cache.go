// Package doccache — кэш скачанных файлов, контактов и результатов распознавания
// для прогонов по архиву (evaluate, video-access --ocr-cache). Содержит ПДн:
// каталог не читать и не выводить, после работы удалить.
package doccache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/docs"
)

// Cache — кэш на время подбора разбора и прогонов по архиву: скачанные файлы
// и контакты (evaluate --cache) и результаты распознавания по хешу файла и
// параметрам движка (--ocr-cache), чтобы не качать и не распознавать их на
// каждой итерации. Каталог — в out/ (с ПДн, в .gitignore); после работы его
// удаляют вручную.
type Cache struct {
	dir string
	// OCR — кэшировать и результаты распознавания.
	OCR bool
}

// New создаёт каталоги кэша в dir.
func New(dir string) (*Cache, error) {
	for _, sub := range []string{"files", "text", "passport", "contacts"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return nil, err
		}
	}
	return &Cache{dir: dir}, nil
}

func (c *Cache) path(kind, key string) string { return filepath.Join(c.dir, kind, key) }

// GetJSON читает значение kind/key; нет или не читается — false.
func (c *Cache) GetJSON(kind, key string, v any) bool {
	data, err := os.ReadFile(c.path(kind, key+".json"))
	if err != nil {
		return false
	}
	defer clear(data)
	return json.Unmarshal(data, v) == nil
}

// PutJSON пишет значение kind/key (ошибки записи не мешают работе).
func (c *Cache) PutJSON(kind, key string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	_ = os.WriteFile(c.path(kind, key+".json"), data, 0o600)
	clear(data)
}

func fileKey(ref bitrix.FileRef) string { return ref.Field + "-" + strconv.FormatInt(ref.ID, 10) }

// GetFile — скачанный файл из кэша.
func (c *Cache) GetFile(ref bitrix.FileRef) ([]byte, bool) {
	data, err := os.ReadFile(c.path("files", fileKey(ref)))
	return data, err == nil
}

// PutFile пишет атомарно (через временный файл): параллельный процесс
// evaluate не должен прочитать недописанный файл.
func (c *Cache) PutFile(ref bitrix.FileRef, data []byte) {
	path := c.path("files", fileKey(ref))
	tmp, err := os.CreateTemp(filepath.Dir(path), "part-*")
	if err != nil {
		return
	}
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
}

// DataKey — ключ результата распознавания: хеш содержимого и имя движка с параметрами.
func DataKey(data []byte, name string) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:12]) + "-" + strings.NewReplacer("/", "_", ":", "_").Replace(name)
}

// NewText — распознавание текста next с кэшем по содержимому файла и имени движка.
func NewText(c *Cache, next docs.TextRecognizer) docs.TextRecognizer { return cachedText{c, next} }

type cachedText struct {
	c    *Cache
	next docs.TextRecognizer
}

func (t cachedText) Name() string { return t.next.Name() }

func (t cachedText) RecognizeText(ctx context.Context, data []byte) ([]string, error) {
	key := DataKey(data, "ocr-"+t.next.Name())
	var pages []string
	if t.c.GetJSON("text", key, &pages) {
		addCachedStat(ctx, t.next.Name(), data)
		return pages, nil
	}
	pages, err := t.next.RecognizeText(ctx, data)
	if err == nil {
		t.c.PutJSON("text", key, pages)
	}
	return pages, err
}

// NewPDF — текстовый слой PDF next с кэшем. Ошибка «не поддерживается» тоже
// запоминается: это свойство файла, а не сбой.
func NewPDF(c *Cache, next docs.PDFTextExtractor) docs.PDFTextExtractor { return cachedPDF{c, next} }

type cachedPDF struct {
	c    *Cache
	next docs.PDFTextExtractor
}

type cachedPages struct {
	Pages       []string
	Unsupported bool
}

func (t cachedPDF) ExtractPDFText(ctx context.Context, data []byte) ([]string, error) {
	key := DataKey(data, "pdf")
	var v cachedPages
	if t.c.GetJSON("text", key, &v) {
		addCachedStat(ctx, docs.OpPDFText, data)
		if v.Unsupported {
			return nil, docs.ErrUnsupported
		}
		return v.Pages, nil
	}
	pages, err := t.next.ExtractPDFText(ctx, data)
	switch {
	case err == nil:
		t.c.PutJSON("text", key, cachedPages{Pages: pages})
	case errors.Is(err, docs.ErrUnsupported):
		t.c.PutJSON("text", key, cachedPages{Unsupported: true})
	}
	return pages, err
}

// NewPassport — распознавание паспорта next с кэшем; name — ключ с параметрами распознавания.
func NewPassport(c *Cache, next docs.PassportRecognizer, name string) docs.PassportRecognizer {
	return cachedPassport{c, next, name}
}

type cachedPassport struct {
	c    *Cache
	next docs.PassportRecognizer
	name string
}

type cachedPassportResult struct {
	Docs        []docs.PassportResult
	Unsupported bool
}

func (t cachedPassport) RecognizePassport(ctx context.Context, data []byte) ([]docs.PassportResult, error) {
	key := DataKey(data, t.name)
	var v cachedPassportResult
	if t.c.GetJSON("passport", key, &v) {
		addCachedStat(ctx, docs.OpPassport, data)
		if v.Unsupported {
			return nil, docs.ErrUnsupported
		}
		return v.Docs, nil
	}
	res, err := t.next.RecognizePassport(ctx, data)
	switch {
	case err == nil:
		t.c.PutJSON("passport", key, cachedPassportResult{Docs: res})
	case errors.Is(err, docs.ErrUnsupported):
		t.c.PutJSON("passport", key, cachedPassportResult{Unsupported: true})
	}
	return res, err
}

// addCachedStat — замер для результата из кэша (время не считается).
func addCachedStat(ctx context.Context, name string, data []byte) {
	op, _, _ := strings.Cut(name, "-") // tesseract-2000 → tesseract
	docs.StatsFrom(ctx).Add(docs.OCRStat{Op: op, Format: docs.DetectFormat(data), Bytes: len(data), Cached: true})
}

// MaxSideSuffix — часть ключа кэша для уменьшения страниц.
func MaxSideSuffix(px int) string {
	if px <= 0 {
		return ""
	}
	return "-" + strconv.Itoa(px)
}
