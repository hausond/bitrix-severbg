package onecupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"path"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/smbshare"
)

// Манифест целостности эталонной версии: sha256 каждого файла дистрибутива на обменке. Считается один раз на версию
// (читает обменку только на чтение), хранится в базе; по нему копия на машине проверяется скриптом onec_stage.

// Периоды и пределы расчёта манифеста.
const (
	// manifestEvery — как часто цикл смотрит, не нужен ли расчёт.
	manifestEvery = time.Minute
	// manifestRetry — через сколько повторять расчёт после временной неудачи (обменка недоступна, чтение оборвалось).
	manifestRetry = 10 * time.Minute
	// maxManifestDepth — глубина вложенности каталогов дистрибутива.
	maxManifestDepth = 4
)

// EnsureManifest рассчитывает манифест эталонной версии, если его нет, расчёт прерван, неудачен временной причиной или
// каталог версии изменился. Дистрибутив-архив (эталон — файл, а не каталог) манифеста не получает: failed с кодом
// distribution_is_archive. Отказ учётной записи обменки включает предохранитель и расчёт не повторяется.
func (s *Service) EnsureManifest(ctx context.Context) error {
	if !s.o.Share.Configured() || s.o.Share.PausedReason() != "" {
		return nil
	}
	ref, ok, err := s.o.Store.GetOneCReference(ctx)
	if err != nil || !ok || ref.Version == "" {
		return err
	}
	man, found, err := s.o.Store.GetManifest(ctx, ref.Version)
	if err != nil {
		return err
	}
	if !s.needsBuild(man, found, ref) {
		return nil
	}
	s.manifestMu.Lock()
	defer s.manifestMu.Unlock()
	return s.build(ctx, ref)
}

// needsBuild — пора ли считать манифест (решение по сохранённому состоянию и эталону).
func (s *Service) needsBuild(man domain.Manifest, found bool, ref domain.OneCReference) bool {
	if !found || man.State == domain.ManifestPending {
		return true
	}
	changed := ref.MTime != nil && man.SourceMTime != nil && !ref.MTime.Equal(*man.SourceMTime)
	switch man.State {
	case domain.ManifestReady:
		return changed
	case domain.ManifestFailed:
		if changed {
			return true
		}
		transient := man.ErrorCode == domain.OneCErrUnreachable || man.ErrorCode == domain.ManifestErrReadFailed
		return transient && man.BuiltAt != nil && s.o.Now().Sub(*man.BuiltAt) >= manifestRetry
	}
	return false
}

// build считает манифест версии ref. Итог (готов или неудача с кодом) записывается в базу; обрыв по ctx итога не
// записывает: состояние остаётся pending, и расчёт повторится после запуска.
func (s *Service) build(ctx context.Context, ref domain.OneCReference) error {
	if err := s.o.Store.BeginManifest(ctx, ref.Version, ref.MTime); err != nil {
		return err
	}
	if ref.SourceKind != domain.OneCSourceDir {
		return s.failManifest(ctx, ref, domain.ManifestErrArchive)
	}
	files, code := s.readDistribution(ctx, ref)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if code != "" {
		if code == domain.OneCErrAuthFailed {
			s.o.Share.ReportAuthFailure(ctx, "")
		}
		return s.failManifest(ctx, ref, code)
	}
	if err := s.o.Store.SaveManifestReady(ctx, ref.Version, files, s.o.Now()); err != nil {
		return err
	}
	var total int64
	for _, f := range files {
		total += f.Size
	}
	s.o.Logger.Info("манифест дистрибутива 1С рассчитан", "version", ref.Version, "files", len(files), "bytes", total)
	return nil
}

func (s *Service) failManifest(ctx context.Context, ref domain.OneCReference, code string) error {
	s.o.Logger.Warn("манифест дистрибутива 1С не рассчитан", "version", ref.Version, "code", code)
	return s.o.Store.SaveManifestFailed(ctx, ref.Version, code, ref.MTime, s.o.Now())
}

// readDistribution обходит каталог версии на обменке и считает sha256 каждого файла. code пуст — files заполнен.
func (s *Service) readDistribution(ctx context.Context, ref domain.OneCReference) (files []domain.ManifestFile, code string) {
	rd, err := s.o.Share.Dialer()(ctx, s.o.Share.ShareParams())
	if err != nil {
		return nil, shareCode(err)
	}
	defer rd.Close()
	base := path.Join(s.o.Share.Config().SharePath, ref.SourceRelPath)
	var st walkState
	files, code = s.walk(ctx, rd, base, "", 0, &st)
	if code != "" {
		return nil, code
	}
	if len(files) == 0 {
		return nil, domain.ManifestErrEmpty
	}
	if _, err := domain.FindInstaller(files); err != nil {
		return nil, domain.ManifestErrNoInstaller
	}
	return files, ""
}

// walkState — сколько файлов и байт уже учтено по всему дереву (пределы манифеста общие, а не по каталогам).
type walkState struct {
	files int
	bytes int64
}

// walk перечисляет файлы каталога base/rel (рекурсивно) и считает их хэши, проверяя пределы и имена.
func (s *Service) walk(ctx context.Context, rd smbshare.Reader, base, rel string, depth int, st *walkState) ([]domain.ManifestFile, string) {
	entries, err := rd.List(ctx, path.Join(base, rel))
	if err != nil {
		return nil, shareCode(err)
	}
	var out []domain.ManifestFile
	for _, e := range entries {
		child := path.Join(rel, e.Name)
		if !domain.ValidManifestPath(child) {
			return nil, domain.ManifestErrUnsafeName
		}
		if e.IsDir {
			if depth+1 >= maxManifestDepth {
				return nil, domain.ManifestErrUnsafeName
			}
			sub, code := s.walk(ctx, rd, base, child, depth+1, st)
			if code != "" {
				return nil, code
			}
			out = append(out, sub...)
			continue
		}
		st.files++
		st.bytes += e.Size
		if st.bytes > s.o.Update.ManifestMaxBytes || st.files > s.o.Update.ManifestMaxFiles {
			return nil, domain.ManifestErrTooLarge
		}
		sum, code := hashFile(ctx, rd, path.Join(base, child), e.Size)
		if code != "" {
			return nil, code
		}
		out = append(out, domain.ManifestFile{RelPath: child, Size: e.Size, SHA256: sum})
	}
	return out, ""
}

// hashFile читает файл обменки целиком и возвращает sha256. Размер прочитанного должен совпасть с размером в каталоге
// (файл не менялся во время чтения), иначе read_failed.
func hashFile(ctx context.Context, rd smbshare.Reader, name string, size int64) (string, string) {
	rc, err := rd.Open(ctx, name)
	if err != nil {
		return "", shareCode(err)
	}
	defer rc.Close()
	h := sha256.New()
	n, err := io.Copy(h, ctxReader{ctx: ctx, r: rc})
	switch {
	case ctx.Err() != nil:
		return "", domain.ManifestErrReadFailed
	case err != nil:
		return "", shareCode(err)
	case n != size:
		return "", domain.ManifestErrReadFailed
	}
	return hex.EncodeToString(h.Sum(nil)), ""
}

// ctxReader прерывает чтение при отмене контекста.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// shareCode сводит ошибку чтения обменки к коду причины манифеста.
func shareCode(err error) string {
	switch {
	case errors.Is(err, smbshare.ErrAuth):
		return domain.OneCErrAuthFailed
	case errors.Is(err, smbshare.ErrNotFound):
		return domain.OneCErrPathNotFound
	}
	return domain.OneCErrUnreachable
}
