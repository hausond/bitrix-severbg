package catalog

import (
	_ "embed" // go:embed скриптов обновления платформы 1С
	"encoding/base64"
	"fmt"
	"regexp"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

//go:embed onec_preflight.ps1
var onecPreflightScript string

//go:embed onec_stage.ps1
var onecStageScript string

//go:embed onec_install_start.ps1
var onecInstallStartScript string

//go:embed onec_job_status.ps1
var onecJobStatusScript string

//go:embed onec_cleanup.ps1
var onecCleanupScript string

//go:embed onec_run.ps1
var onecRunScript string

// Команды обновления платформы 1С (шаг 10.16b). Параметры у них составные (список файлов, учётная запись обменки),
// поэтому проверяются функциями ниже и уходят скрипту JSON-ом через stdin; Command.Invoke для них не используется.
var (
	// OnecPreflight — факты о машине перед обновлением (чтение).
	OnecPreflight = Command{
		Name: "onec_preflight", Kind: Read,
		Description: "факты о машине перед обновлением 1С: ОС, свободное место, процессы 1С, другая установка MSI",
		Script:      onecPreflightScript, Timeout: 45 * time.Second, MaxOutput: 16 << 10,
	}
	// OnecStage — копирование дистрибутива с обменки и сверка sha256 (запись; срок задаёт PC_ADMIN_1C_STAGE_TIMEOUT).
	OnecStage = Command{
		Name: "onec_stage", Kind: Write,
		Description: "скопировать дистрибутив платформы 1С с обменки в каталог подготовки и сверить sha256 каждого файла",
		Script:      onecStageScript, Timeout: MaxCommandTimeout, MaxOutput: 16 << 10,
	}
	// OnecInstallStart — запуск установки отдельным от SSH процессом (запись).
	OnecInstallStart = Command{
		Name: "onec_install_start", Kind: Write,
		Description: "записать каталог задачи и запустить установку платформы 1С отдельно от SSH-сеанса",
		Script:      onecInstallStartScript, Timeout: MaxCommandTimeout, MaxOutput: 16 << 10,
	}
	// OnecJobStatus — состояние задачи установки на машине (чтение).
	OnecJobStatus = Command{
		Name: "onec_job_status", Kind: Read,
		Description: "состояние задачи установки 1С на машине: status.json и жив ли процесс",
		Script:      onecJobStatusScript, Timeout: 30 * time.Second, MaxOutput: 16 << 10,
	}
	// OnecCleanup — удаление каталога подготовки и файлов задачи (запись).
	OnecCleanup = Command{
		Name: "onec_cleanup", Kind: Write,
		Description: "удалить каталог подготовки версии и файлы задачи обновления 1С (логи установщика остаются)",
		Script:      onecCleanupScript, Timeout: MaxCommandTimeout, MaxOutput: 16 << 10,
	}
)

// OnecRunScript — текст run.ps1, который install_start записывает на машину (из репозитория, не от пользователя).
func OnecRunScript() string { return onecRunScript }

// ShareAccess — подключение к обменке, которое машина выполняет сама (только чтение). Password живёт до отправки.
type ShareAccess struct {
	Host, Share, Path string
	User, Domain      string
	Password          string
}

// StageFile — файл манифеста для скрипта копирования.
type StageFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func checkVersionParam(version string) error {
	if _, ok := domain.ParseOneCVersion(version); !ok {
		return fmt.Errorf("версия: ожидается 8.x.y.z")
	}
	return nil
}

// StageParams проверяет и собирает параметры onec_stage. Адрес сервера — без порта (New-SmbMapping работает только с
// портом 445). Пути и хэши файлов проверяются так же, как в манифесте.
func StageParams(acc ShareAccess, version, stagingDir string, files []domain.ManifestFile) (map[string]any, error) {
	if err := checkVersionParam(version); err != nil {
		return nil, err
	}
	switch {
	case !domain.ValidStagingDir(stagingDir):
		return nil, fmt.Errorf("каталог подготовки: недопустимый путь")
	case !shareHostRe.MatchString(acc.Host):
		return nil, fmt.Errorf("сервер обменки: ожидается имя или адрес без порта")
	case acc.Share == "" || len(acc.Share) > 80 || containsAny(acc.Share, `\/:*?"<>|`):
		return nil, fmt.Errorf("общий ресурс: недопустимое имя")
	case acc.User == "" || acc.Password == "":
		return nil, fmt.Errorf("учётная запись обменки не задана")
	case len(files) < 1 || len(files) > 5000:
		return nil, fmt.Errorf("список файлов: ожидается от 1 до 5000")
	}
	for _, seg := range splitSlash(acc.Path) {
		if !domain.ValidManifestPath(seg) {
			return nil, fmt.Errorf("путь на обменке: недопустимое имя каталога")
		}
	}
	list := make([]StageFile, 0, len(files))
	for _, f := range files {
		if !domain.ValidManifestPath(f.RelPath) || !domain.ValidSHA256(f.SHA256) || f.Size < 0 {
			return nil, fmt.Errorf("список файлов: недопустимая запись")
		}
		list = append(list, StageFile{Path: f.RelPath, Size: f.Size, SHA256: f.SHA256})
	}
	return map[string]any{
		"host": acc.Host, "share": acc.Share, "path": acc.Path, "user": acc.User, "password": acc.Password,
		"domain": acc.Domain, "version": version, "staging_dir": stagingDir, "files": list,
	}, nil
}

// InstallStartParams проверяет и собирает параметры onec_install_start. msi — имя файла из манифеста; трансформация
// всегда 1049.mst (русский интерфейс), другой нет.
func InstallStartParams(jobID, version, stagingDir, msi string) (map[string]any, error) {
	if err := checkVersionParam(version); err != nil {
		return nil, err
	}
	switch {
	case !domain.ValidJobID(jobID):
		return nil, fmt.Errorf("идентификатор задачи: недопустимое значение")
	case !domain.ValidStagingDir(stagingDir):
		return nil, fmt.Errorf("каталог подготовки: недопустимый путь")
	case !domain.ValidManifestPath(msi) || containsAny(msi, "/") || !hasSuffixFold(msi, ".msi"):
		return nil, fmt.Errorf("установщик: недопустимое имя файла")
	}
	return map[string]any{
		"job_id": jobID, "version": version, "staging_dir": stagingDir, "msi_name": msi, "transform": domain.OneCTransformRU,
		"run_script_b64": base64.StdEncoding.EncodeToString([]byte(onecRunScript)),
	}, nil
}

// JobStatusParams проверяет и собирает параметры onec_job_status.
func JobStatusParams(jobID, stagingDir string) (map[string]any, error) {
	if !domain.ValidJobID(jobID) || !domain.ValidStagingDir(stagingDir) {
		return nil, fmt.Errorf("параметры задачи: недопустимые значения")
	}
	return map[string]any{"job_id": jobID, "staging_dir": stagingDir}, nil
}

// CleanupParams проверяет и собирает параметры onec_cleanup.
func CleanupParams(jobID, version, stagingDir string, staleDays int) (map[string]any, error) {
	if err := checkVersionParam(version); err != nil {
		return nil, err
	}
	if !domain.ValidJobID(jobID) || !domain.ValidStagingDir(stagingDir) || staleDays < 1 || staleDays > 365 {
		return nil, fmt.Errorf("параметры очистки: недопустимые значения")
	}
	return map[string]any{"job_id": jobID, "version": version, "staging_dir": stagingDir, "stale_days": staleDays}, nil
}

// shareHostRe — имя или адрес сервера обменки без порта и без служебных символов.
var shareHostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

func containsAny(s, chars string) bool { return strings.ContainsAny(s, chars) }

func hasSuffixFold(s, suffix string) bool {
	return len(s) >= len(suffix) && strings.EqualFold(s[len(s)-len(suffix):], suffix)
}

// splitSlash делит путь на непустые сегменты по «/» и «\».
func splitSlash(p string) []string {
	return strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' })
}

//go:embed onec_bases_verify.ps1
var onecBasesVerifyScript string

// OnecBasesVerify — факты об общем списке баз 1С на машине (шаг 10.17b, чтение): папки conf платформы, ключи
// 1cestart.cfg, значение CommonInfoBases, наш файл списка. Параметр list_path уходит скрипту JSON-ом через stdin.
var OnecBasesVerify = Command{
	Name: "onec_bases_verify", Kind: Read,
	Description: "общий список баз 1С на машине: папки conf платформы, имена ключей 1cestart.cfg, значение CommonInfoBases, наш файл списка (размер, sha256, кодировка); профили пользователей не читаются",
	Params: []ParamSpec{{
		Name: "list_path", Description: "путь нашего файла общего списка на машине",
		Validate: func(v string) (string, error) {
			if !domain.ValidCommonListPath(v) {
				return "", fmt.Errorf("недопустимый путь файла списка")
			}
			return v, nil
		},
	}},
	Script: onecBasesVerifyScript, Timeout: 45 * time.Second, MaxOutput: domain.MaxOneCBasesVerifyOutput,
}

//go:embed onec_bases_apply.ps1
var onecBasesApplyScript string

//go:embed onec_bases_remove.ps1
var onecBasesRemoveScript string

// Команды прописывания общего списка баз 1С (шаг 10.17b, запись). Параметры составные (путь списка, набор баз,
// ожидаемый хэш) и проверяются функциями сервиса; скрипту уходят JSON-ом через stdin. Command.Invoke не используется.
var (
	// OnecBasesApply — записать общий список баз и строку CommonInfoBases в 1cestart.cfg (запись).
	OnecBasesApply = Command{
		Name: "onec_bases_apply", Kind: Write,
		Description: "записать общий список баз 1С (ibases.v8i) и строку CommonInfoBases в 1cestart.cfg; резервные копии в backup рядом со списком",
		Script:      onecBasesApplyScript, Timeout: MaxCommandTimeout, MaxOutput: 16 << 10,
	}
	// OnecBasesRemove — откат: убрать наш общий список и наш путь из CommonInfoBases (запись).
	OnecBasesRemove = Command{
		Name: "onec_bases_remove", Kind: Write,
		Description: "убрать наш общий список баз 1С и наш путь из CommonInfoBases (чужие пути и личные списки не трогаются)",
		Script:      onecBasesRemoveScript, Timeout: MaxCommandTimeout, MaxOutput: 16 << 10,
	}
)
