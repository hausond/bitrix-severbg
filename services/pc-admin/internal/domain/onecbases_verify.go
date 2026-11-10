package domain

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Проверка общего списка баз 1С на машине (шаг 10.17b, чтение). Ответ машины — чужие данные: сервис заново
// проверяет и обрезает всё, что прислал скрипт.

// DefaultCommonListPath — путь нашего файла общего списка баз на машине по умолчанию.
const DefaultCommonListPath = `C:\ProgramData\bitrix-auto\onec\ibases.v8i`

// Пределы ответа onec_bases_verify.
const (
	// MaxOneCBasesVerifyOutput — предел вывода скрипта проверки, байт.
	MaxOneCBasesVerifyOutput = 64 << 10
	maxVerifyKeys            = 64
	maxVerifyValues          = 16
	maxVerifyVersions        = 32
	maxVerifyText            = 400
)

// ErrBadOneCBasesVerify — ответ onec_bases_verify не разобран.
var ErrBadOneCBasesVerify = fmt.Errorf("ответ onec_bases_verify не разобран")

var (
	hashRE    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	versionRE = regexp.MustCompile(`^\d+(\.\d+){2,3}$`)
	keyNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.]{0,63}$`)
)

// OneCConfFacts — факты об одной папке conf платформы (x64 или x86).
type OneCConfFacts struct {
	Arch              string   `json:"arch"`
	RootExists        bool     `json:"root_exists"`
	ConfExists        bool     `json:"conf_exists"`
	PlatformVersions  []string `json:"platform_versions"`
	CfgExists         bool     `json:"cfg_exists"`
	CfgReadable       bool     `json:"cfg_readable"`
	CfgSize           int64    `json:"cfg_size"`
	CfgSHA256         string   `json:"cfg_sha256"`
	CfgEncoding       string   `json:"cfg_encoding"`
	CfgEOL            string   `json:"cfg_eol"`
	CfgKeys           []string `json:"cfg_keys"`
	CommonInfoBases   []string `json:"common_info_bases"`
	CommonInfoBasesLn int      `json:"common_info_bases_lines"`
}

// OneCListFacts — факты о нашем файле общего списка баз на машине.
type OneCListFacts struct {
	Exists       bool   `json:"exists"`
	Readable     bool   `json:"readable"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
	Encoding     string `json:"encoding"`
	UsersCanRead bool   `json:"users_can_read"`
}

// OneCBasesVerifyFacts — результат onec_bases_verify.
type OneCBasesVerifyFacts struct {
	Confs []OneCConfFacts `json:"confs"`
	List  OneCListFacts   `json:"list"`
}

func okEncoding(s string) bool {
	switch s {
	case "", "utf8_bom", "utf16le_bom", "utf16be_bom", "no_bom":
		return true
	}
	return false
}

func okEOL(s string) bool {
	switch s {
	case "", "crlf", "lf", "mixed", "none":
		return true
	}
	return false
}

// ParseOneCBasesVerify разбирает вывод onec_bases_verify (JSON в последней строке) и проверяет значения: три папки
// conf (x64, x86), известные кодировки и переводы строк, хэши — 64 hex, имена ключей и версии — по маске, текст
// чистится от управляющих символов и режется.
func ParseOneCBasesVerify(out []byte) (OneCBasesVerifyFacts, error) {
	line := lastLine(out)
	if len(line) == 0 {
		return OneCBasesVerifyFacts{}, fmt.Errorf("%w: пустой вывод", ErrBadOneCBasesVerify)
	}
	var f OneCBasesVerifyFacts
	if err := json.Unmarshal(line, &f); err != nil {
		return OneCBasesVerifyFacts{}, fmt.Errorf("%w: не JSON", ErrBadOneCBasesVerify)
	}
	if len(f.Confs) != 3 || f.Confs[0].Arch != "x64" || f.Confs[1].Arch != "x86" || f.Confs[2].Arch != "common" {
		return OneCBasesVerifyFacts{}, fmt.Errorf("%w: ожидаются папки x64, x86 и common", ErrBadOneCBasesVerify)
	}
	for i := range f.Confs {
		c := &f.Confs[i]
		if c.CfgSize < 0 || c.CommonInfoBasesLn < 0 || !okEncoding(c.CfgEncoding) || !okEOL(c.CfgEOL) ||
			(c.CfgSHA256 != "" && !hashRE.MatchString(c.CfgSHA256)) {
			return OneCBasesVerifyFacts{}, fmt.Errorf("%w: недопустимые значения", ErrBadOneCBasesVerify)
		}
		c.PlatformVersions = filterStrings(c.PlatformVersions, maxVerifyVersions, func(s string) bool { return versionRE.MatchString(s) })
		c.CfgKeys = filterStrings(c.CfgKeys, maxVerifyKeys, func(s string) bool { return keyNameRE.MatchString(s) })
		vals := make([]string, 0, len(c.CommonInfoBases))
		for _, v := range c.CommonInfoBases {
			if len(vals) == maxVerifyValues {
				break
			}
			vals = append(vals, cleanTextMax(strings.TrimSpace(v), maxVerifyText))
		}
		c.CommonInfoBases = vals
	}
	l := &f.List
	if l.Size < 0 || !okEncoding(l.Encoding) || (l.SHA256 != "" && !hashRE.MatchString(l.SHA256)) {
		return OneCBasesVerifyFacts{}, fmt.Errorf("%w: недопустимые значения", ErrBadOneCBasesVerify)
	}
	return f, nil
}

func filterStrings(in []string, limit int, ok func(string) bool) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if len(out) == limit {
			break
		}
		if ok(s) {
			out = append(out, s)
		}
	}
	return out
}

// ValidCommonListPath проверяет путь файла общего списка баз на машине: абсолютный локальный путь Windows вида
// C:\папка\файл.v8i без «..», кавычек, «;», управляющих символов и подстановочных знаков. Путь попадает в параметр
// CommonInfoBases (значения разделяются «;»), поэтому «;» и кавычки запрещены.
func ValidCommonListPath(p string) bool {
	if len(p) < 8 || len(p) > 200 || !commonListPathRE.MatchString(p) {
		return false
	}
	if !strings.HasSuffix(strings.ToLower(p), ".v8i") || strings.Contains(p, "..") || strings.Contains(p, `\\`) {
		return false
	}
	for _, seg := range strings.Split(p[3:], `\`) {
		if seg == "" || seg == "." || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return false
		}
	}
	return true
}

var commonListPathRE = regexp.MustCompile(`^[A-Za-z]:\\[\p{L}\p{N} ._()\\-]+$`)
