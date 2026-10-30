package decisions

import "time"

// Meta — описание выгрузки (файл <выгрузка>.meta.json): когда и из какого кода и
// конфигурации она получена. Без ПДн.
type Meta struct {
	CreatedAt string `json:"created_at"` // RFC 3339, UTC
	DB        string `json:"db"`
	GitHead   string `json:"git_head"`
	// GitDirty — в рабочем дереве были изменения, не попавшие в коммит GitHead.
	GitDirty     bool   `json:"git_dirty"`
	ConfigSHA256 string `json:"config_sha256"`
	HousesSHA256 string `json:"houses_sha256"`
	// OCR — путь распознавания прогона (legacy | documents), если его указали при выгрузке.
	OCR   string `json:"ocr,omitempty"`
	Deals int    `json:"deals"`
	// ByForm, ByRoute, ByFormRoute — число сделок; не принятое решение — «none».
	ByForm      map[string]int            `json:"by_form"`
	ByRoute     map[string]int            `json:"by_route"`
	ByFormRoute map[string]map[string]int `json:"by_form_route"`
}

// MetaInput — то, что известно снаружи выгрузки (время, git, хеши файлов).
type MetaInput struct {
	CreatedAt    time.Time
	DB           string
	GitHead      string
	GitDirty     bool
	ConfigSHA256 string
	HousesSHA256 string
	OCR          string
}

// BuildMeta собирает описание выгрузки: числа сделок по формам и маршрутам.
func BuildMeta(in MetaInput, rows []Row) Meta {
	m := Meta{
		CreatedAt: in.CreatedAt.UTC().Format(time.RFC3339), DB: in.DB, GitHead: in.GitHead, GitDirty: in.GitDirty,
		ConfigSHA256: in.ConfigSHA256, HousesSHA256: in.HousesSHA256, OCR: in.OCR, Deals: len(rows),
		ByForm: map[string]int{}, ByRoute: map[string]int{}, ByFormRoute: map[string]map[string]int{},
	}
	for _, r := range rows {
		form, route := r.FormID, r.Route
		if form == "" {
			form = "none"
		}
		if route == "" {
			route = "none"
		}
		m.ByForm[form]++
		m.ByRoute[route]++
		if m.ByFormRoute[form] == nil {
			m.ByFormRoute[form] = map[string]int{}
		}
		m.ByFormRoute[form][route]++
	}
	return m
}
