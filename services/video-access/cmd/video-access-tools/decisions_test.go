package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bitrix-auto/services/video-access/internal/decisions"
	"bitrix-auto/services/video-access/internal/domain/requests"
	"bitrix-auto/services/video-access/internal/store"
)

// fakeSecrets — выдуманные «ПДн»: кладутся в поля базы, которые не должны попасть в выгрузку.
var fakeSecrets = []string{"Иванов", "ivanov@example.org", "ул. Тестовая", "TESTLOGIN_kv9001", "secret-password"}

func seedDecisionsDB(t *testing.T, path string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	pass, _ := st.Create(ctx, 10, "shadow", "ipeye_access")
	pass.Status, pass.Verdict, pass.HouseID, pass.UserResult = requests.StatusDone, "PASS", "h0001", requests.UserExisting
	pass.RequestRef = "todo:" + fakeSecrets[3]
	pass.AccessNote = fakeSecrets[0]
	for _, step := range []requests.Status{requests.StatusSettingPassword, requests.StatusEmailing, requests.StatusMovingStage, "reminder:2"} {
		if err := st.StartAction(ctx, 10, step, "shadow"); err != nil {
			t.Fatal(err)
		}
		if err := st.FinishAction(ctx, 10, step, fakeSecrets[4]); err != nil {
			t.Fatal(err)
		}
	}
	save(t, st, &pass)

	review, _ := st.Create(ctx, 20, "shadow", "video_fragment")
	review.Status, review.Verdict, review.Route = requests.StatusDone, "REVIEW", requests.RouteResident
	review.Reasons = []string{"no_account", "egrn_missing"} // в базе порядок произвольный
	review.LastError = fakeSecrets[0] + " " + fakeSecrets[1] + " " + fakeSecrets[2]
	save(t, st, &review)

	failed, _ := st.Create(ctx, 30, "shadow", "ipeye_access")
	failed.Status = requests.StatusFailed
	failed.LastError = fakeSecrets[2]
	save(t, st, &failed)
}

func save(t *testing.T, st *store.Store, r *requests.State) {
	t.Helper()
	if err := st.Save(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionsExport_NoPersonalData(t *testing.T) {
	dir := t.TempDir()
	db, out := filepath.Join(dir, "shadow.db"), filepath.Join(dir, "out", "decisions.csv")
	seedDecisionsDB(t, db)

	var stdout, stderr bytes.Buffer
	args := []string{"decisions", "export", "--db", db, "--out", out, "--config", filepath.Join(dir, "нет.yaml"), "--env", filepath.Join(dir, "нет.env")}
	// Явно заданный --config обязан существовать.
	if code := run(args, &stdout, &stderr); code == 0 {
		t.Fatalf("несуществующий конфиг должен быть ошибкой: %s", stdout.String())
	}

	cfgPath := filepath.Join(dir, "config.yaml")
	housesPath := filepath.Join(dir, "houses.yaml")
	if err := os.WriteFile(housesPath, []byte("houses: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("service:\n  houses_file: "+filepath.ToSlash(housesPath)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	args = []string{"decisions", "export", "--db", db, "--out", out, "--config", cfgPath, "--env", filepath.Join(dir, "нет.env")}
	if code := run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("код %d: %s%s", code, stdout.String(), stderr.String())
	}

	csvData, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	metaData, err := os.ReadFile(out + ".meta.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, where := range []struct{ name, text string }{
		{"csv", string(csvData)}, {"meta", string(metaData)}, {"stdout", stdout.String()},
	} {
		for _, secret := range fakeSecrets {
			if strings.Contains(where.text, secret) {
				t.Errorf("в %s попало %q", where.name, secret)
			}
		}
	}

	want := "deal_id,form_id,status,verdict,route,reasons,house_id,steps\n" +
		"10,ipeye_access,done,PASS,auto,,h0001,setting_password;emailing;moving_stage;reminder\n" +
		"20,video_fragment,done,REVIEW,resident,egrn_missing;no_account,,\n" +
		"30,ipeye_access,failed,,,,,\n"
	if string(csvData) != want {
		t.Errorf("выгрузка:\n%s\nожидалось:\n%s", csvData, want)
	}

	var meta decisions.Meta
	if err := json.Unmarshal(metaData, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Deals != 3 || meta.ByForm["ipeye_access"] != 2 || meta.ByFormRoute["video_fragment"]["resident"] != 1 || meta.ByRoute["auto"] != 1 {
		t.Errorf("meta: %+v", meta)
	}
	if len(meta.ConfigSHA256) != 64 || len(meta.HousesSHA256) != 64 || meta.CreatedAt == "" {
		t.Errorf("meta: хеши и время: %+v", meta)
	}
}

func TestDecisionsDiff_ExitCode(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.csv")
	b := filepath.Join(dir, "b.csv")
	same := "deal_id,form_id,status,verdict,route,reasons,house_id,steps\n10,ipeye_access,done,PASS,auto,,h0001,emailing\n"
	other := "deal_id,form_id,status,verdict,route,reasons,house_id,steps\n10,ipeye_access,done,REVIEW,staff,no_email,h0001,emailing\n"
	for path, data := range map[string]string{a: same, b: same} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{"decisions", "diff", a, b}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "Отличий нет") {
		t.Fatalf("одинаковые: код %d, %s%s", code, stdout.String(), stderr.String())
	}

	if err := os.WriteFile(b, []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"decisions", "diff", a, b}, &stdout, &stderr); code != 1 {
		t.Fatalf("разные: код %d, %s%s", code, stdout.String(), stderr.String())
	}
	for _, want := range []string{`#10 verdict: "PASS" → "REVIEW"`, `#10 reasons: "" → "no_email"`, "отличаются 1"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("в выводе нет %q:\n%s", want, stdout.String())
		}
	}
	if strings.Contains(stderr.String(), "ошибка") {
		t.Errorf("отличия — не ошибка выполнения: %s", stderr.String())
	}
}

func TestDecisions_Usage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"decisions"}, &stdout, &stderr); code != 2 {
		t.Errorf("без действия: код %d", code)
	}
	if code := run([]string{"decisions", "diff", "один.csv"}, &stdout, &stderr); code != 2 {
		t.Errorf("с одним файлом: код %d", code)
	}
}

func TestDecisionsExport_OCRInMeta(t *testing.T) {
	dir := t.TempDir()
	db, out := filepath.Join(dir, "shadow.db"), filepath.Join(dir, "decisions.csv")
	seedDecisionsDB(t, db)
	housesPath := filepath.Join(dir, "houses.yaml")
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(housesPath, []byte("houses: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("service:\n  houses_file: "+filepath.ToSlash(housesPath)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"decisions", "export", "--db", db, "--out", out, "--config", cfgPath, "--env", filepath.Join(dir, "нет.env")}
	var stdout, stderr bytes.Buffer
	if code := run(append(base, "--ocr", "documents"), &stdout, &stderr); code == 0 {
		t.Fatal("флага --ocr больше нет: распознавание одно — documents")
	}
	stdout.Reset()
	if code := run(base, &stdout, &stderr); code != 0 {
		t.Fatalf("код %d: %s", code, stderr.String())
	}
	data, err := os.ReadFile(out + ".meta.json")
	if err != nil {
		t.Fatal(err)
	}
	var meta decisions.Meta
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.OCR != "documents" || !strings.Contains(stdout.String(), "распознавание: documents") {
		t.Errorf("meta.ocr = %q, вывод %q", meta.OCR, stdout.String())
	}
}
