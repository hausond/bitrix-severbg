package deployrole

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"runtime"
	"strings"
)

// Role — роль машины.
type Role string

// Роли машины.
const (
	// RoleDev — компьютер разработчика (и любая машина без файла роли).
	RoleDev Role = "dev"
	// RoleReference — эталонный компьютер.
	RoleReference Role = "reference"
	// RoleProduction — боевой сервер.
	RoleProduction Role = "production"
)

// EnvFile — переменная окружения с путём к файлу роли.
const EnvFile = "DEPLOY_ROLE_FILE"

// maxFileBytes — файл роли больше этого — не файл роли (содержимое не читается дальше).
const maxFileBytes = 256

// Result — роль и откуда она взята.
type Result struct {
	Role Role
	// Path — путь к файлу роли (не секрет).
	Path string
	// Warning — почему роль dev: файла нет, он не читается или в нём не reference
	// и не production. Пусто — роль прочитана из файла. Содержимое файла сюда не
	// попадает.
	Warning string
}

// AllowsLiveAll — разрешены ли боевой режим по всем сделкам и запись шлюзов all.
func (r Role) AllowsLiveAll() bool {
	return r == RoleReference || r == RoleProduction
}

// DefaultPath — путь к файлу роли по умолчанию: %ProgramData%\bitrix-auto\deploy-role
// на Windows и /etc/bitrix-auto/deploy-role на остальных системах.
func DefaultPath(goos string, getenv func(string) string) string {
	if goos != "windows" {
		return "/etc/bitrix-auto/deploy-role"
	}
	base := strings.TrimRight(strings.TrimSpace(getenv("ProgramData")), `\/`)
	if base == "" {
		base = `C:\ProgramData`
	}
	return base + `\bitrix-auto\deploy-role`
}

// Load читает роль машины из файла DEPLOY_ROLE_FILE (по умолчанию — DefaultPath).
// Любая неудача — роль dev с предупреждением: dev запрещает больше, чем другие роли.
func Load(getenv func(string) string) Result {
	path := strings.TrimSpace(getenv(EnvFile))
	if path == "" {
		path = DefaultPath(runtime.GOOS, getenv)
	}
	res := Result{Role: RoleDev, Path: path}
	content, err := readFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		res.Warning = "файла роли машины нет — роль dev"
		return res
	case err != nil:
		res.Warning = "файл роли машины не читается — роль dev"
		return res
	}
	role, ok := Parse(content)
	if !ok {
		res.Warning = "в файле роли машины не reference и не production — роль dev"
		return res
	}
	res.Role = role
	return res
}

func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxFileBytes+1))
}

// Parse разбирает содержимое файла роли: одно слово reference или production
// (пробелы, перевод строки и BOM блокнота Windows допускаются). Иначе ok=false.
func Parse(content []byte) (Role, bool) {
	if len(content) > maxFileBytes {
		return RoleDev, false
	}
	content = bytes.TrimPrefix(content, []byte("\xef\xbb\xbf"))
	switch r := Role(strings.TrimSpace(string(content))); r {
	case RoleReference, RoleProduction:
		return r, true
	}
	return RoleDev, false
}
