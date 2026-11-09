package domain

import (
	"errors"
	"regexp"
	"strings"
	"time"
)

// Манифест целостности эталонной версии (шаг 10.16b): sha256 каждого файла дистрибутива на обменке. Считается один
// раз на версию, дальше по нему проверяется копия на машине. Без готового манифеста обновление запрещено.

// ManifestState — состояние манифеста версии.
type ManifestState string

// Состояния манифеста.
const (
	ManifestPending ManifestState = "pending"
	ManifestReady   ManifestState = "ready"
	ManifestFailed  ManifestState = "failed"
)

// Коды причин неудачи манифеста (кроме кодов обменки OneCErr*).
const (
	ManifestErrArchive     = "distribution_is_archive"
	ManifestErrTooLarge    = "manifest_too_large"
	ManifestErrEmpty       = "manifest_empty"
	ManifestErrUnsafeName  = "unsafe_name"
	ManifestErrNoInstaller = "no_installer"
	ManifestErrReadFailed  = "read_failed"
)

// OneCTransformRU — языковая трансформация интерфейса (русский); единственный разрешённый параметр установки.
const OneCTransformRU = "1049.mst"

// ManifestFile — файл дистрибутива: путь от каталога версии («/»), размер, sha256 (hex, строчные).
type ManifestFile struct {
	RelPath string
	Size    int64
	SHA256  string
}

// Manifest — заголовок манифеста версии. Entries заполняется только при загрузке готового манифеста целиком.
type Manifest struct {
	Version     string
	State       ManifestState
	ErrorCode   string
	Files       int
	Bytes       int64
	BuiltAt     *time.Time
	SourceMTime *time.Time
	Entries     []ManifestFile
}

// Ready — манифест готов к использованию.
func (m Manifest) Ready() bool { return m.State == ManifestReady }

var (
	manifestSegRe = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} _.()+,=\-]{0,118}$`)
	sha256Re      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// maxManifestDepth — глубже вложенные каталоги в дистрибутив не входят.
const maxManifestDepth = 4

// ValidManifestPath — относительный путь файла дистрибутива допустим: сегменты из букв, цифр и безопасных знаков
// (в том числе кириллица, пробел, скобки), без «..», «:», обратных слэшей, пустых и оканчивающихся точкой или пробелом
// сегментов, глубина до четырёх. Путь попадает в параметры скриптов и в пути на машине.
func ValidManifestPath(rel string) bool {
	if rel == "" || len(rel) > 200 {
		return false
	}
	parts := strings.Split(rel, "/")
	if len(parts) > maxManifestDepth {
		return false
	}
	for _, p := range parts {
		if !manifestSegRe.MatchString(p) || strings.HasSuffix(p, ".") || strings.HasSuffix(p, " ") || strings.Contains(p, "..") {
			return false
		}
	}
	return true
}

// ValidSHA256 — строка sha256 в hex, строчные.
func ValidSHA256(s string) bool { return sha256Re.MatchString(s) }

// ErrNoInstaller — в корне дистрибутива нет ровно одного .msi или нет русской трансформации.
var ErrNoInstaller = errors.New("в корне дистрибутива нет ровно одного .msi и 1049.mst")

// FindInstaller возвращает имя .msi (ровно один файл в корне) и проверяет, что в корне есть 1049.mst. Имена сверяются
// без учёта регистра, возвращаются так, как записаны в манифесте.
func FindInstaller(files []ManifestFile) (msi string, err error) {
	hasTransform := false
	for _, f := range files {
		if strings.Contains(f.RelPath, "/") {
			continue
		}
		low := strings.ToLower(f.RelPath)
		switch {
		case strings.HasSuffix(low, ".msi"):
			if msi != "" {
				return "", ErrNoInstaller
			}
			msi = f.RelPath
		case low == OneCTransformRU:
			hasTransform = true
		}
	}
	if msi == "" || !hasTransform {
		return "", ErrNoInstaller
	}
	return msi, nil
}
