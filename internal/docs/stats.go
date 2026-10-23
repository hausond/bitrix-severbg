package docs

import (
	"context"
	"sync"
	"time"
)

// Этапы обработки файла для замеров (OCRStat.Op).
const (
	OpDownload  = "download"
	OpPassport  = "passport"
	OpPDFText   = "pdf"
	OpTesseract = "tesseract"
	OpPaddle    = "paddle"
)

// OCRStat — замер одного обращения к сервису распознавания (или скачивания
// файла). Без ПДн: только формат, размеры и время.
type OCRStat struct {
	Op     string
	Format Format
	Bytes  int
	Pages  int
	// SrcMPix — исходный размер страниц (сумма), MPix — после уменьшения, мегапиксели.
	SrcMPix, MPix float64
	// MaxSrcMPix — самая большая страница файла (исходный размер).
	MaxSrcMPix float64
	Elapsed    time.Duration // по часам клиента, с передачей файла
	ServerMS   int           // время сервиса распознавания
	LoadMS     int           // из них чтение и растеризация/уменьшение
	Cached     bool          // результат взят из кэша evaluate
	Failed     bool          // запрос завершился ошибкой (таймаут, сбой сервиса)
	Retries    int           // страниц, повторённых сервисом с уменьшением после таймаута
}

// Stats собирает замеры одной заявки. Передаётся через контекст (WithStats),
// чтобы не менять интерфейсы распознавателей; без него замеры не пишутся.
type Stats struct {
	mu    sync.Mutex
	items []OCRStat
}

func (s *Stats) Add(st OCRStat) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.items = append(s.items, st)
	s.mu.Unlock()
}

func (s *Stats) Items() []OCRStat {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]OCRStat(nil), s.items...)
}

type statsKey struct{}

// WithStats — контекст, в который клиенты распознавания пишут замеры.
func WithStats(ctx context.Context, s *Stats) context.Context {
	return context.WithValue(ctx, statsKey{}, s)
}

// StatsFrom — сборщик замеров из контекста (nil — замеры не нужны).
func StatsFrom(ctx context.Context) *Stats {
	s, _ := ctx.Value(statsKey{}).(*Stats)
	return s
}
