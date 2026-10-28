package decisions

import (
	"fmt"
	"regexp"
	"strings"
)

// Маршруты заявки в выгрузке.
const (
	RouteAuto     = "auto"     // PASS: выдача доступа автоматически
	RouteResident = "resident" // REVIEW: письмо жильцу о документах
	RouteStaff    = "staff"    // REVIEW: комментарий и дело сотруднику
)

// Columns — колонки выгрузки по порядку.
var Columns = []string{"deal_id", "form_id", "status", "verdict", "route", "reasons", "house_id", "steps"}

// Row — решение по одной сделке.
type Row struct {
	DealID  int64
	FormID  string
	Status  string
	Verdict string
	// Route — auto | resident | staff; пусто, если решение ещё не принято
	// (заявка ждёт OCR или завершилась ошибкой).
	Route   string
	Reasons []string // коды причин, по алфавиту
	HouseID string
	Steps   []string // шаги журнала по порядку, без параметров
}

// atomPattern — допустимые символы любого значения выгрузки. Кириллица, пробелы,
// «@», адрес и т. п. сюда не проходят.
var atomPattern = regexp.MustCompile(`^[A-Za-z0-9_]*$`)

// StepName отбрасывает параметры шага журнала: «reminder:2» → «reminder».
func StepName(step string) string {
	name, _, _ := strings.Cut(step, ":")
	return name
}

// RouteOf определяет маршрут заявки по вердикту и пути REVIEW.
func RouteOf(verdict, route string) string {
	switch {
	case verdict == "PASS":
		return RouteAuto
	case route == RouteResident || route == RouteStaff:
		return route
	}
	return ""
}

// Validate проверяет, что в строке только служебные значения (без ПДн).
func (r Row) Validate() error {
	atoms := map[string][]string{
		"form_id":  {r.FormID},
		"status":   {r.Status},
		"verdict":  {r.Verdict},
		"route":    {r.Route},
		"house_id": {r.HouseID},
		"reasons":  r.Reasons,
		"steps":    r.Steps,
	}
	for col, values := range atoms {
		for _, v := range values {
			if !atomPattern.MatchString(v) {
				return fmt.Errorf("сделка %d: значение колонки %s содержит недопустимые символы (длина %d)", r.DealID, col, len([]rune(v)))
			}
		}
	}
	return nil
}

// fields — значения колонок (кроме deal_id) в строковом виде, как в CSV.
func (r Row) fields() map[string]string {
	return map[string]string{
		"form_id":  r.FormID,
		"status":   r.Status,
		"verdict":  r.Verdict,
		"route":    r.Route,
		"reasons":  strings.Join(r.Reasons, ";"),
		"house_id": r.HouseID,
		"steps":    strings.Join(r.Steps, ";"),
	}
}
