package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Назначение баз 1С машинам и прописывание общего списка на ПК (шаг 10.17b). Желаемое состояние — набор баз из
// каталога, назначенных машине; файл списка на ПК генерирует сервис из каталога, значения из запроса не берутся.

// Состояния прописывания (хранимые) и вычисляемое pending.
const (
	DeployNever   = "never"
	DeployPending = "pending"
	DeployApplied = "applied"
	DeployFailed  = "failed"
	DeployBlocked = "blocked"
	DeployDrift   = "drift"
)

// ValidDeployState — допустимое состояние для фильтра.
func ValidDeployState(s string) bool {
	switch s {
	case DeployNever, DeployPending, DeployApplied, DeployFailed, DeployBlocked, DeployDrift:
		return true
	}
	return false
}

// Коды причин отказа и ошибок прописывания.
const (
	BasesErrPlatformNotCurrent = "platform_not_current"
	BasesErrNoAssignments      = "no_assignments"
	BasesErrCommonConflict     = "common_list_conflict"
	BasesErrNoPlatform         = "no_platform"
	BasesErrBaseAssigned       = "base_assigned"
	BasesErrContentMismatch    = "content_mismatch"
	BasesErrCfgUnsupported     = "cfg_unsupported_encoding"
	BasesErrWriteFailed        = "write_failed"
	BasesErrInvalidParams      = "invalid_params"
	BasesErrBulkRunning        = "apply_in_progress"
	// BasesErrNotApplied — откат: на машине нашего списка нет (применять не приходилось).
	BasesErrNotApplied = "not_applied"
)

// MaxBasesBulk — предел машин и баз в одном массовом запросе.
const MaxBasesBulk = 50

// MaxOneCBasesAssignedPerMachine — предел баз, назначенных одной машине.
const MaxOneCBasesAssignedPerMachine = MaxOneCBaseCatalog

// BasesRefusedError — прописывание не начато: на ПК ничего не менялось. Code — код причины (в HTTP — 409).
type BasesRefusedError struct{ Code string }

func (e *BasesRefusedError) Error() string { return "базы 1С не прописаны: " + e.Code }

// ErrBasesBulkRunning — массовое применение уже идёт.
var ErrBasesBulkRunning = errors.New("массовое применение баз 1С уже идёт")

// BasesDeploy — сохранённое состояние прописывания на машине.
type BasesDeploy struct {
	MachineID      string
	State          string
	AppliedAt      *time.Time
	AppliedSetHash string
	LastAttemptAt  *time.Time
	ErrorCode      string
	Verified       bool
}

// SortBasesSet упорядочивает набор: по порядку в списке, названию (без учёта регистра), идентификатору.
func SortBasesSet(items []OneCBaseCatalogItem) []OneCBaseCatalogItem {
	out := append([]OneCBaseCatalogItem(nil), items...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].OrderInList != out[j].OrderInList {
			return out[i].OrderInList < out[j].OrderInList
		}
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// EnabledBases оставляет базы, которые попадают в файл: включённые в каталоге.
func EnabledBases(items []OneCBaseCatalogItem) []OneCBaseCatalogItem {
	out := make([]OneCBaseCatalogItem, 0, len(items))
	for _, c := range items {
		if c.Enabled {
			out = append(out, c)
		}
	}
	return out
}

// BasesSetHash — хэш желаемого набора: sha256 по отсортированным (guid, name, srvr, ref, folder, order). Пустой набор —
// пустая строка.
func BasesSetHash(items []OneCBaseCatalogItem) string {
	items = SortBasesSet(EnabledBases(items))
	if len(items) == 0 {
		return ""
	}
	h := sha256.New()
	for _, c := range items {
		fmt.Fprintf(h, "%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%d\x1e", c.GUID, c.Name, c.Srvr, c.Ref, c.Folder, c.OrderInList)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// CheckBaseForFile повторно проверяет значения записи перед генерацией файла (кавычки, «;», управляющие запрещены).
func CheckBaseForFile(c OneCBaseCatalogItem) error {
	for _, err := range []error{ValidBaseName(c.Name), ValidBaseSrvr(c.Srvr), ValidBaseRef(c.Ref), ValidBaseFolder(c.Folder), ValidBaseOrder(c.OrderInList)} {
		if err != nil {
			return err
		}
	}
	if !guidRE.MatchString(c.GUID) {
		return &FieldError{Field: "guid", Reason: "недопустимый идентификатор базы"}
	}
	return nil
}

// RenderBasesList генерирует файл списка баз (.v8i): UTF-8 с BOM, переводы строк CRLF, секция на базу. Только
// ключи Connect, ID, OrderInList и Folder (если задана); логинов и паролей баз нет. Запись, не прошедшая проверку, —
// ошибка. Тот же текст строит скрипт на машине (сверка по sha256).
func RenderBasesList(items []OneCBaseCatalogItem) ([]byte, error) {
	items = SortBasesSet(EnabledBases(items))
	var b strings.Builder
	b.WriteString("\xef\xbb\xbf")
	for i, c := range items {
		if err := CheckBaseForFile(c); err != nil {
			return nil, err
		}
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString("[" + c.Name + "]\r\n")
		b.WriteString(`Connect=Srvr="` + c.Srvr + `";Ref="` + c.Ref + `";` + "\r\n")
		b.WriteString("ID=" + c.GUID + "\r\n")
		b.WriteString("OrderInList=" + strconv.Itoa(c.OrderInList) + "\r\n")
		if c.Folder != "" {
			b.WriteString("Folder=" + c.Folder + "\r\n")
		}
	}
	return []byte(b.String()), nil
}

// FileSHA256 — sha256 содержимого файла (hex, нижний регистр).
func FileSHA256(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// BasesParam — база в параметрах скриптов: значения, уже проверенные сервисом; скрипт проверяет их повторно.
type BasesParam struct {
	Name   string `json:"name"`
	Srvr   string `json:"srvr"`
	Ref    string `json:"ref"`
	GUID   string `json:"guid"`
	Folder string `json:"folder"`
	Order  int    `json:"order"`
}

// BasesParams переводит упорядоченный набор в параметры скрипта.
func BasesParams(items []OneCBaseCatalogItem) []BasesParam {
	items = SortBasesSet(EnabledBases(items))
	out := make([]BasesParam, 0, len(items))
	for _, c := range items {
		out = append(out, BasesParam{Name: c.Name, Srvr: c.Srvr, Ref: c.Ref, GUID: c.GUID, Folder: c.Folder, Order: c.OrderInList})
	}
	return out
}

// BasesApplyResult — ответ onec_bases_apply / onec_bases_remove (разобранный и проверенный).
type BasesApplyResult struct {
	// Status — ok или код причины отказа (no_platform, common_list_conflict, content_mismatch, …).
	Status string `json:"status"`
	// ListSHA256 — хэш файла списка после записи (пусто, если файла нет).
	ListSHA256 string `json:"list_sha256"`
	// ListChanged — файл списка записан (или удалён) по этой команде.
	ListChanged bool `json:"list_changed"`
	// CfgChanged — сколько файлов 1cestart.cfg изменено или создано.
	CfgChanged int `json:"cfg_changed"`
	// CfgOK — сколько папок conf после самопроверки содержат наш путь (для remove — не содержат).
	CfgOK int `json:"cfg_ok"`
	// Confs — сколько папок conf платформы найдено.
	Confs int `json:"confs"`
	// UsersCanRead — файл списка читается группе Users.
	UsersCanRead bool `json:"users_can_read"`
	// Verified — самопроверка прошла: хэш файла и параметр совпали.
	Verified bool `json:"verified"`
}

// ErrBadBasesApply — ответ скрипта прописывания не разобран.
var ErrBadBasesApply = errors.New("ответ скрипта прописывания баз не разобран")

// ParseBasesApply разбирает вывод скриптов apply/remove (JSON в последней строке).
func ParseBasesApply(out []byte) (BasesApplyResult, error) {
	line := lastLine(out)
	if len(line) == 0 {
		return BasesApplyResult{}, fmt.Errorf("%w: пустой вывод", ErrBadBasesApply)
	}
	var r BasesApplyResult
	if err := json.Unmarshal(line, &r); err != nil {
		return BasesApplyResult{}, fmt.Errorf("%w: не JSON", ErrBadBasesApply)
	}
	if r.Status == "" || len(r.Status) > 40 || r.CfgChanged < 0 || r.CfgOK < 0 || r.Confs < 0 || r.Confs > 3 ||
		(r.ListSHA256 != "" && !hashRE.MatchString(r.ListSHA256)) {
		return BasesApplyResult{}, fmt.Errorf("%w: недопустимые значения", ErrBadBasesApply)
	}
	for _, c := range r.Status {
		if (c < 'a' || c > 'z') && c != '_' {
			return BasesApplyResult{}, fmt.Errorf("%w: недопустимый статус", ErrBadBasesApply)
		}
	}
	return r, nil
}

// EffectiveDeployState вычисляет состояние для показа: сохранённое, но «применено» с устаревшим хэшем — pending.
func EffectiveDeployState(d BasesDeploy, desiredHash string) string {
	state := d.State
	if state == "" {
		state = DeployNever
	}
	if state == DeployApplied && d.AppliedSetHash != desiredHash {
		return DeployPending
	}
	return state
}

// BasesPreview — что будет записано на ПК (без обращения к машине).
type BasesPreview struct {
	// ListPath — путь файла списка на ПК.
	ListPath string
	// Content — текст файла списка (без BOM).
	Content string
	// ContentSHA256 — sha256 файла (с BOM), как его пишет скрипт.
	ContentSHA256 string
	Bases         int
	Warnings      []string
}

// Предупреждения предпросмотра и ответа.
const (
	WarnAlreadyInUserList = "already_in_user_list"
	WarnRestartRequired   = "restart_required"
	WarnDisabledSkipped   = "disabled_skipped"
)
