package main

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
	"sync"
	"time"

	"ipeye-access/internal/bitrix"
	"ipeye-access/internal/docs"
)

// evalCache — кэш evaluate на время подбора разбора: скачанные файлы
// (--cache) и результаты распознавания по хешу файла и параметрам движка
// (--ocr-cache), чтобы не качать и не распознавать их на каждой итерации.
// Только в evaluate (в run кэша нет); каталог — в out/ (с ПДн, в .gitignore).
// После работы каталог удаляется вручную.
type evalCache struct {
	dir string
	ocr bool // кэшировать и результаты распознавания
}

func newEvalCache(dir string) (*evalCache, error) {
	for _, sub := range []string{"files", "text", "passport", "contacts"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return nil, err
		}
	}
	return &evalCache{dir: dir}, nil
}

func (c *evalCache) path(kind, key string) string { return filepath.Join(c.dir, kind, key) }

func (c *evalCache) getJSON(kind, key string, v any) bool {
	data, err := os.ReadFile(c.path(kind, key+".json"))
	if err != nil {
		return false
	}
	defer clear(data)
	return json.Unmarshal(data, v) == nil
}

func (c *evalCache) putJSON(kind, key string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	_ = os.WriteFile(c.path(kind, key+".json"), data, 0o600)
	clear(data)
}

func fileKey(ref bitrix.FileRef) string { return ref.Field + "-" + strconv.FormatInt(ref.ID, 10) }

func (c *evalCache) getFile(ref bitrix.FileRef) ([]byte, bool) {
	data, err := os.ReadFile(c.path("files", fileKey(ref)))
	return data, err == nil
}

// putFile пишет атомарно (через временный файл): параллельный процесс
// evaluate не должен прочитать недописанный файл.
func (c *evalCache) putFile(ref bitrix.FileRef, data []byte) {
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

// prefetch скачивает в кэш файлы паспорта и ЕГРН сделок (workers потоков,
// с конца списка — навстречу последовательной проверке). Возвращает число
// скачанных файлов и ошибок.
func (ev *evaluator) prefetch(ctx context.Context, cs []candidate, workers int) (int, int) {
	var refs []bitrix.FileRef
	for i := len(cs) - 1; i >= 0; i-- {
		for _, ref := range append(append([]bitrix.FileRef(nil), cs[i].passport...), cs[i].egrn...) {
			if _, ok := ev.cache.getFile(ref); !ok {
				refs = append(refs, ref)
			}
		}
	}
	jobs := make(chan bitrix.FileRef)
	var mu sync.Mutex
	done, failed := 0, 0
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ref := range jobs {
				if _, ok := ev.cache.getFile(ref); ok {
					continue // успел скачать параллельный процесс
				}
				var spent time.Duration
				data, err := ev.download(ctx, ref, &spent)
				clear(data)
				mu.Lock()
				if err != nil {
					failed++
					ev.a.log.Warn("prefetch: файл не скачан", "file", ref.String(), "err", err.Error())
				} else {
					done++
				}
				ev.a.log.Info("prefetch", "скачано", done, "ошибок", failed, "всего", len(refs))
				mu.Unlock()
			}
		}()
	}
	for _, ref := range refs {
		if ctx.Err() != nil {
			break
		}
		jobs <- ref
	}
	close(jobs)
	wg.Wait()
	return done, failed
}

func dataKey(data []byte, name string) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:12]) + "-" + strings.NewReplacer("/", "_", ":", "_").Replace(name)
}

// cachedText — TextRecognizer с кэшем по содержимому файла и имени движка.
type cachedText struct {
	c    *evalCache
	next docs.TextRecognizer
}

func (t cachedText) Name() string { return t.next.Name() }

func (t cachedText) RecognizeText(ctx context.Context, data []byte) ([]string, error) {
	key := dataKey(data, "ocr-"+t.next.Name())
	var pages []string
	if t.c.getJSON("text", key, &pages) {
		addCachedStat(ctx, t.next.Name(), data)
		return pages, nil
	}
	pages, err := t.next.RecognizeText(ctx, data)
	if err == nil {
		t.c.putJSON("text", key, pages)
	}
	return pages, err
}

// cachedPDF — PDFTextExtractor с кэшем. Ошибка «не поддерживается» тоже
// запоминается: это свойство файла, а не сбой.
type cachedPDF struct {
	c    *evalCache
	next docs.PDFTextExtractor
}

type cachedPages struct {
	Pages       []string
	Unsupported bool
}

func (t cachedPDF) ExtractPDFText(ctx context.Context, data []byte) ([]string, error) {
	key := dataKey(data, "pdf")
	var v cachedPages
	if t.c.getJSON("text", key, &v) {
		addCachedStat(ctx, docs.OpPDFText, data)
		if v.Unsupported {
			return nil, docs.ErrUnsupported
		}
		return v.Pages, nil
	}
	pages, err := t.next.ExtractPDFText(ctx, data)
	switch {
	case err == nil:
		t.c.putJSON("text", key, cachedPages{Pages: pages})
	case errors.Is(err, docs.ErrUnsupported):
		t.c.putJSON("text", key, cachedPages{Unsupported: true})
	}
	return pages, err
}

// cachedPassport — PassportRecognizer с кэшем; name — ключ с параметрами распознавания.
type cachedPassport struct {
	c    *evalCache
	next docs.PassportRecognizer
	name string
}

type cachedPassportResult struct {
	Docs        []docs.PassportResult
	Unsupported bool
}

func (t cachedPassport) RecognizePassport(ctx context.Context, data []byte) ([]docs.PassportResult, error) {
	key := dataKey(data, t.name)
	var v cachedPassportResult
	if t.c.getJSON("passport", key, &v) {
		addCachedStat(ctx, docs.OpPassport, data)
		if v.Unsupported {
			return nil, docs.ErrUnsupported
		}
		return v.Docs, nil
	}
	res, err := t.next.RecognizePassport(ctx, data)
	switch {
	case err == nil:
		t.c.putJSON("passport", key, cachedPassportResult{Docs: res})
	case errors.Is(err, docs.ErrUnsupported):
		t.c.putJSON("passport", key, cachedPassportResult{Unsupported: true})
	}
	return res, err
}

// addCachedStat — замер для результата из кэша (время не считается).
func addCachedStat(ctx context.Context, name string, data []byte) {
	op, _, _ := strings.Cut(name, "-") // tesseract-2000 → tesseract
	docs.StatsFrom(ctx).Add(docs.OCRStat{Op: op, Format: docs.DetectFormat(data), Bytes: len(data), Cached: true})
}

// maxSideSuffix — часть ключа кэша для уменьшения страниц.
func maxSideSuffix(px int) string {
	if px <= 0 {
		return ""
	}
	return "-" + strconv.Itoa(px)
}
