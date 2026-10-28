package decisions

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func sampleRows() []Row {
	return []Row{
		{DealID: 20, FormID: "video_fragment", Status: "done", Verdict: "REVIEW", Route: RouteResident,
			Reasons: []string{"egrn_missing", "no_account"}, HouseID: "h0002", Steps: []string{"emailing_resident", "moving_stage"}},
		{DealID: 10, FormID: "ipeye_access", Status: "done", Verdict: "PASS", Route: RouteAuto,
			HouseID: "h0001", Steps: []string{"setting_password", "emailing", "moving_stage"}},
		{DealID: 30, FormID: "ipeye_access", Status: "failed"},
	}
}

func TestWriteCSV_Format(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteCSV(&buf, sampleRows()); err != nil {
		t.Fatal(err)
	}
	want := "deal_id,form_id,status,verdict,route,reasons,house_id,steps\n" +
		"10,ipeye_access,done,PASS,auto,,h0001,setting_password;emailing;moving_stage\n" +
		"20,video_fragment,done,REVIEW,resident,egrn_missing;no_account,h0002,emailing_resident;moving_stage\n" +
		"30,ipeye_access,failed,,,,,\n"
	if got := buf.String(); got != want {
		t.Errorf("выгрузка:\n%s\nожидалось:\n%s", got, want)
	}
}

func TestWriteCSV_RejectsPersonalData(t *testing.T) {
	for name, mutate := range map[string]func(*Row){
		"фио_в_причине":   func(r *Row) { r.Reasons = []string{"Иванов И. И."} },
		"email_в_доме":    func(r *Row) { r.HouseID = "ivanov@example.org" },
		"адрес_в_форме":   func(r *Row) { r.FormID = "ул. Тестовая, 9, кв. 5" },
		"логин_в_шаге":    func(r *Row) { r.Steps = []string{"test user"} },
		"пробел_в_status": func(r *Row) { r.Status = "done " },
	} {
		t.Run(name, func(t *testing.T) {
			row := sampleRows()[1]
			mutate(&row)
			var buf bytes.Buffer
			err := WriteCSV(&buf, []Row{row})
			if err == nil {
				t.Fatal("ожидалась ошибка")
			}
			if buf.Len() != 0 {
				t.Errorf("при ошибке ничего не должно быть записано, записано %d байт", buf.Len())
			}
			// Само значение в тексте ошибки не повторяется.
			for _, secret := range []string{"Иванов", "ivanov", "Тестовая", "test user"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("в ошибке значение %q", secret)
				}
			}
		})
	}
}

func TestCSV_RoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteCSV(&buf, sampleRows()); err != nil {
		t.Fatal(err)
	}
	rows, err := ReadCSV(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if res := Diff(sampleRows(), rows); res.Differs() {
		t.Errorf("после записи и чтения отличия: %+v", res)
	}
}

func TestReadCSV_BadHeader(t *testing.T) {
	if _, err := ReadCSV(strings.NewReader("a,b\n1,2\n")); err == nil {
		t.Error("ожидалась ошибка заголовка")
	}
}

func TestStepName(t *testing.T) {
	for in, want := range map[string]string{
		"emailing":                   "emailing",
		"reminder:2":                 "reminder",
		"resend:emailing_resident:1": "resend",
	} {
		if got := StepName(in); got != want {
			t.Errorf("StepName(%q) = %q, ожидалось %q", in, got, want)
		}
	}
}

func TestRouteOf(t *testing.T) {
	for _, tc := range []struct{ verdict, route, want string }{
		{"PASS", "", RouteAuto},
		{"PASS", RouteStaff, RouteAuto},
		{"REVIEW", RouteResident, RouteResident},
		{"REVIEW", RouteStaff, RouteStaff},
		{"REVIEW", "", ""},
		{"", "", ""},
	} {
		if got := RouteOf(tc.verdict, tc.route); got != tc.want {
			t.Errorf("RouteOf(%q, %q) = %q, ожидалось %q", tc.verdict, tc.route, got, tc.want)
		}
	}
}

func TestDiff_Identical(t *testing.T) {
	res := Diff(sampleRows(), sampleRows())
	if res.Differs() || res.Common != 3 || res.Identical != 3 {
		t.Errorf("одинаковые выгрузки: %+v", res)
	}
}

func TestDiff_Differences(t *testing.T) {
	a := sampleRows()
	b := sampleRows()
	b[0].Reasons = []string{"egrn_missing"}         // сделка 20: причины
	b[0].Steps = []string{"emailing_resident"}      // сделка 20: шаги
	b[1].Verdict, b[1].Route = "REVIEW", RouteStaff // сделка 10: вердикт и маршрут
	b = append(b[:2], Row{DealID: 40, FormID: "x"}) // 30 только в A, 40 только в B
	res := Diff(a, b)
	if !res.Differs() {
		t.Fatal("отличия не найдены")
	}
	if len(res.OnlyA) != 1 || res.OnlyA[0] != 30 || len(res.OnlyB) != 1 || res.OnlyB[0] != 40 {
		t.Errorf("только в A/B: %v / %v", res.OnlyA, res.OnlyB)
	}
	if res.Common != 2 || res.Identical != 0 {
		t.Errorf("общих %d, совпавших %d", res.Common, res.Identical)
	}
	wantByColumn := map[string]int{"reasons": 1, "steps": 1, "verdict": 1, "route": 1}
	for col, n := range wantByColumn {
		if res.ByColumn[col] != n {
			t.Errorf("колонка %s: отличий %d, ожидалось %d", col, res.ByColumn[col], n)
		}
	}
	if len(res.ByColumn) != len(wantByColumn) {
		t.Errorf("отличия в лишних колонках: %v", res.ByColumn)
	}
	// Порядок: по сделкам, внутри сделки — по колонкам.
	if res.Changes[0].DealID != 10 || res.Changes[0].Column != "verdict" {
		t.Errorf("первое отличие: %+v", res.Changes[0])
	}
}

func TestResult_Print(t *testing.T) {
	a := sampleRows()
	b := sampleRows()
	b[1].HouseID = "h0009"
	var buf bytes.Buffer
	Diff(a, b).Print(&buf)
	out := buf.String()
	for _, want := range []string{`#10 house_id: "h0001" → "h0009"`, "общих 3, совпали во всех колонках 2, отличаются 1", "house_id  совпало 2, отличается 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("в выводе нет %q:\n%s", want, out)
		}
	}
}

func TestBuildMeta(t *testing.T) {
	m := BuildMeta(MetaInput{CreatedAt: time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC), DB: "x.db", GitHead: "abc"}, sampleRows())
	if m.Deals != 3 || m.ByForm["ipeye_access"] != 2 || m.ByRoute[RouteAuto] != 1 || m.ByRoute["none"] != 1 {
		t.Errorf("числа: %+v", m)
	}
	if m.ByFormRoute["video_fragment"][RouteResident] != 1 || m.ByFormRoute["ipeye_access"]["none"] != 1 {
		t.Errorf("по формам и маршрутам: %+v", m.ByFormRoute)
	}
	if m.CreatedAt != "2026-10-28T09:00:00Z" {
		t.Errorf("время: %s", m.CreatedAt)
	}
}
