package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Переменные окружения обновления платформы 1С (шаг 10.16b). Неверные значения — ошибка старта. Версия, учётные
// данные обменки и параметры установщика сюда не выносятся: версия — всегда эталон, учётная запись — PC_ADMIN_SMB_*,
// параметры установки зашиты в сервис (единственный параметр — русская трансформация 1049.mst).
const (
	EnvOneCUpdateConcurrency = Prefix + "_1C_UPDATE_CONCURRENCY"
	EnvOneCStageTimeout      = Prefix + "_1C_STAGE_TIMEOUT"
	EnvOneCInstallTimeout    = Prefix + "_1C_INSTALL_TIMEOUT"
	EnvOneCStagingDir        = Prefix + "_1C_STAGING_DIR"
	EnvOneCManifestMaxFiles  = Prefix + "_1C_MANIFEST_MAX_FILES"
	EnvOneCManifestMaxBytes  = Prefix + "_1C_MANIFEST_MAX_BYTES"
	EnvOneCStaleDays         = Prefix + "_1C_STALE_DAYS"
	// EnvOneCAllowServerOS разрешает установку 1С с нуля на машины с серверной ОС (по умолчанию false).
	EnvOneCAllowServerOS = Prefix + "_1C_ALLOW_SERVER_OS"
	// Прописывание баз 1С на машинах (шаг 10.17b): параллельность массового применения и путь файла общего списка.
	EnvOneCBasesApplyConcurrency = Prefix + "_1C_BASES_APPLY_CONCURRENCY"
	EnvOneCCommonListPath        = Prefix + "_1C_COMMON_LIST_PATH"
)

// Значения по умолчанию и границы.
const (
	DefaultOneCUpdateConcurrency = 2
	MaxOneCUpdateConcurrency     = 10
	DefaultOneCStageTimeout      = 15 * time.Minute
	DefaultOneCInstallTimeout    = 30 * time.Minute
	DefaultOneCStagingDir        = `C:\ProgramData\bitrix-auto\onec`
	DefaultOneCManifestMaxFiles  = 500
	MaxOneCManifestMaxFiles      = 5000
	DefaultOneCManifestMaxBytes  = int64(2) << 30
	MaxOneCManifestMaxBytes      = int64(64) << 30
	DefaultOneCStaleDays         = 7
	DefaultOneCBasesConcurrency  = 5
	MaxOneCBasesConcurrency      = 20
)

// минимальные и максимальные сроки.
const (
	minOneCStageTimeout   = time.Minute
	maxOneCStageTimeout   = 2 * time.Hour
	minOneCInstallTimeout = 5 * time.Minute
	maxOneCInstallTimeout = 4 * time.Hour
	minOneCManifestBytes  = int64(1) << 20
	maxOneCStaleDays      = 365
)

// OneCUpdate — настройки обновления платформы 1С на машинах.
type OneCUpdate struct {
	// Concurrency — сколько задач выполняется одновременно (нагрузка на сеть и обменку).
	Concurrency int
	// StageTimeout — срок команды копирования дистрибутива на машине.
	StageTimeout time.Duration
	// InstallTimeout — общий предел ожидания установки (опрос статуса и недоступность машины).
	InstallTimeout time.Duration
	// StagingDir — каталог на машине: <StagingDir>\<версия>, \jobs\<id>, \logs.
	StagingDir string
	// ManifestMaxFiles и ManifestMaxBytes — пределы манифеста: больше — манифест failed.
	ManifestMaxFiles int
	ManifestMaxBytes int64
	// StaleDays — сколько суток оставлять каталог подготовки после неудачи; чистится следующей успешной задачей.
	StaleDays int
	// AllowServerOS — разрешить установку с нуля на серверные ОС (терминальные серверы и службы); по умолчанию нет.
	AllowServerOS bool
	// BasesConcurrency — сколько машин одновременно получают общий список баз при массовом применении.
	BasesConcurrency int
	// CommonListPath — путь файла общего списка баз 1С на машинах.
	CommonListPath string
}

func loadOneCUpdate(getenv func(string) string) (OneCUpdate, error) {
	u := OneCUpdate{StagingDir: orDefault(getenv(EnvOneCStagingDir), DefaultOneCStagingDir)}
	var err error
	if u.Concurrency, err = intEnv(getenv, EnvOneCUpdateConcurrency, DefaultOneCUpdateConcurrency); err != nil {
		return OneCUpdate{}, err
	}
	if u.StageTimeout, err = durationEnv(getenv, EnvOneCStageTimeout, DefaultOneCStageTimeout); err != nil {
		return OneCUpdate{}, err
	}
	if u.InstallTimeout, err = durationEnv(getenv, EnvOneCInstallTimeout, DefaultOneCInstallTimeout); err != nil {
		return OneCUpdate{}, err
	}
	if u.ManifestMaxFiles, err = intEnv(getenv, EnvOneCManifestMaxFiles, DefaultOneCManifestMaxFiles); err != nil {
		return OneCUpdate{}, err
	}
	maxBytes, err := intEnv(getenv, EnvOneCManifestMaxBytes, int(DefaultOneCManifestMaxBytes))
	if err != nil {
		return OneCUpdate{}, err
	}
	u.ManifestMaxBytes = int64(maxBytes)
	if u.StaleDays, err = intEnv(getenv, EnvOneCStaleDays, DefaultOneCStaleDays); err != nil {
		return OneCUpdate{}, err
	}
	if v := strings.TrimSpace(getenv(EnvOneCAllowServerOS)); v != "" {
		if u.AllowServerOS, err = strconv.ParseBool(v); err != nil {
			return OneCUpdate{}, fmt.Errorf("%s: ожидается true или false", EnvOneCAllowServerOS)
		}
	}
	if u.BasesConcurrency, err = intEnv(getenv, EnvOneCBasesApplyConcurrency, DefaultOneCBasesConcurrency); err != nil {
		return OneCUpdate{}, err
	}
	u.CommonListPath = orDefault(getenv(EnvOneCCommonListPath), domain.DefaultCommonListPath)
	return u, u.validate()
}

// validate проверяет значения; ошибка называет параметр, но не значение.
func (u OneCUpdate) validate() error {
	switch {
	case u.Concurrency < 1 || u.Concurrency > MaxOneCUpdateConcurrency:
		return fmt.Errorf("%s: ожидается число от 1 до %d", EnvOneCUpdateConcurrency, MaxOneCUpdateConcurrency)
	case u.StageTimeout < minOneCStageTimeout || u.StageTimeout > maxOneCStageTimeout:
		return fmt.Errorf("%s: ожидается срок от %s до %s", EnvOneCStageTimeout, minOneCStageTimeout, maxOneCStageTimeout)
	case u.InstallTimeout < minOneCInstallTimeout || u.InstallTimeout > maxOneCInstallTimeout:
		return fmt.Errorf("%s: ожидается срок от %s до %s", EnvOneCInstallTimeout, minOneCInstallTimeout, maxOneCInstallTimeout)
	case !domain.ValidStagingDir(u.StagingDir):
		return fmt.Errorf(`%s: ожидается абсолютный путь Windows вида C:\Папка\Подпапка без «..» и спецзнаков`, EnvOneCStagingDir)
	case u.ManifestMaxFiles < 1 || u.ManifestMaxFiles > MaxOneCManifestMaxFiles:
		return fmt.Errorf("%s: ожидается число от 1 до %d", EnvOneCManifestMaxFiles, MaxOneCManifestMaxFiles)
	case u.ManifestMaxBytes < minOneCManifestBytes || u.ManifestMaxBytes > MaxOneCManifestMaxBytes:
		return fmt.Errorf("%s: ожидается число байт от %d до %d", EnvOneCManifestMaxBytes, minOneCManifestBytes, MaxOneCManifestMaxBytes)
	case u.BasesConcurrency < 1 || u.BasesConcurrency > MaxOneCBasesConcurrency:
		return fmt.Errorf("%s: ожидается число от 1 до %d", EnvOneCBasesApplyConcurrency, MaxOneCBasesConcurrency)
	case !domain.ValidCommonListPath(u.CommonListPath):
		return fmt.Errorf(`%s: ожидается абсолютный путь Windows вида C:\Папка\ibases.v8i без «..», «;» и спецзнаков`, EnvOneCCommonListPath)
	case u.StaleDays < 1 || u.StaleDays > maxOneCStaleDays:
		return fmt.Errorf("%s: ожидается число суток от 1 до %d", EnvOneCStaleDays, maxOneCStaleDays)
	}
	return nil
}
