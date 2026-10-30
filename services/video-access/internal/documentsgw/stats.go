package documentsgw

import (
	"context"
	"time"

	dgw "bitrix-auto/clients/go/documents"

	"bitrix-auto/services/video-access/internal/domain/docs"
)

// meta — служебные поля ответа (время, размеры страниц) для замеров evaluate.
type meta struct {
	ms, loadMS, retries, pages int
	images                     []dgw.ImageInfo
}

// addStat пишет замер (docs.WithStats) без содержимого документа.
func addStat(ctx context.Context, op string, data []byte, elapsed time.Duration, m meta) {
	st := docs.StatsFrom(ctx)
	if st == nil {
		return
	}
	s := docs.OCRStat{Op: op, Format: docs.DetectFormat(data), Bytes: len(data), Elapsed: elapsed,
		ServerMS: m.ms, LoadMS: m.loadMS, Retries: m.retries, Pages: m.pages}
	if len(m.images) > 0 {
		s.Pages = len(m.images)
	}
	for _, im := range m.images {
		src := float64(im.SrcW*im.SrcH) / 1e6
		s.SrcMPix += src
		s.MPix += float64(im.W*im.H) / 1e6
		s.MaxSrcMPix = max(s.MaxSrcMPix, src)
	}
	st.Add(s)
}
