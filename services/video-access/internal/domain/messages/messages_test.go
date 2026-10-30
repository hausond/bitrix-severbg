package messages

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTemplates(t *testing.T, email, review string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, AccessEmailFile), []byte(email), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ReviewCommentFile), []byte(review), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		CreateTaskFile:    "Тема: Создать {{.Login}}\nГруппа {{.Group}}, заявка {{.DealID}}\n",
		FixRightsTaskFile: "Тема: Права {{.Login}}\nНе хватает: {{.Missing}}\n",
		ReminderFile:      "{{if .UserMissing}}нет {{.Login}}{{else}}права {{.Login}}{{end}}, ждём {{.Waiting}}\n",
		ResidentEmailFile: "Тема: Документы {{.DealID}}\n{{range .Reasons}}— {{resident .}}\n{{end}}" +
			`{{define "resident:egrn_missing"}}Пришлите выписку.{{end}}`,
		ReviewTaskFile: "Тема: Проверить {{.DealID}}\n{{range .Reasons}}{{reason .}} {{end}}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestRenderIPEYETexts(t *testing.T) {
	tm, err := Load(os.DirFS(writeTemplates(t, "Тема: x\n", "y")))
	if err != nil {
		t.Fatal(err)
	}
	title, text, err := tm.RenderCreateTask(CreateTask{DealID: 5, Login: "ls1", Group: "МКД Тестовая 1"})
	if err != nil || title != "Создать ls1" || text != "Группа МКД Тестовая 1, заявка 5\n" {
		t.Fatalf("дело: %q %q %v", title, text, err)
	}
	if title, s, err := tm.RenderFixRightsTask(CreateTask{Login: "ls1", Missing: "архив"}); err != nil || title != "Права ls1" || s != "Не хватает: архив\n" {
		t.Fatalf("дело «права»: %q %q %v", title, s, err)
	}
	if s, err := tm.RenderReminder(Reminder{Login: "ls1", UserMissing: true, Waiting: "24 ч"}); err != nil || s != "нет ls1, ждём 24 ч\n" {
		t.Fatalf("напоминание: %q %v", s, err)
	}
	// Шаблоны проекта разбираются и рендерятся.
	real, err := Load(os.DirFS(filepath.Join("..", "..", "..", "templates")))
	if err != nil {
		t.Fatal(err)
	}
	title, text, err = real.RenderCreateTask(CreateTask{DealID: 5, Login: "ls1", Group: "МКД Тестовая 1"})
	if err != nil || !strings.Contains(title, "№ 5") || !strings.Contains(text, "псевдопользователя ls1 в группе МКД Тестовая 1") ||
		!strings.Contains(text, "НЕ ставить") || !strings.Contains(text, "«Смена пароля» снять") {
		t.Fatalf("дело проекта: %q %q %v", title, text, err)
	}
	if strings.Contains(text, "подъезда и этажа") || !strings.Contains(text, "Если у жильца уже есть логин — впишите его в поле «Логин заявителя»") {
		t.Fatalf("дело проекта без manual_extra: %q", text)
	}
	_, text, err = real.RenderCreateTask(CreateTask{DealID: 5, Login: "ls1", Group: "G", ManualExtra: true})
	if err != nil || !strings.Contains(text, "Добавьте также камеры подъезда и этажа жильца") {
		t.Fatalf("дело проекта с manual_extra: %q %v", text, err)
	}
	title, s, err := real.RenderFixRightsTask(CreateTask{DealID: 5, Login: "ls1", Group: "G", Missing: "просмотр архива — МКД Тестовая (3 кам.)"})
	if err != nil || !strings.Contains(title, "№ 5") || !strings.Contains(s, "Добавьте псевдопользователю ls1 права: просмотр архива — МКД Тестовая (3 кам.)") {
		t.Fatalf("дело «права» проекта: %q %q %v", title, s, err)
	}
	s, err = real.RenderReminder(Reminder{DealID: 5, Login: "ls1", Group: "G", Waiting: "2 сут."})
	if err != nil || !strings.HasPrefix(s, "Напоминание") || !strings.Contains(s, "всё ещё не совпадают") {
		t.Fatalf("напоминание проекта: %q %v", s, err)
	}
}

func TestRenderEmail(t *testing.T) {
	dir := writeTemplates(t, "{{/* комментарий */ -}}\nТема: Доступ по заявке {{.DealID}}\nЗдравствуйте, {{.Name}}!\nЛогин: {{.Login}}\nПароль: {{.Password}}\n",
		`{{range .Reasons}}- {{reason .}}{{end}}`)
	tm, err := Load(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	subj, body, err := tm.RenderEmail(AccessEmail{DealID: 7, Name: "Тест", Login: "ls123", Password: "Pw"})
	if err != nil {
		t.Fatal(err)
	}
	if subj != "Доступ по заявке 7" {
		t.Fatalf("тема: %q", subj)
	}
	if !strings.Contains(body, "Логин: ls123") || !strings.Contains(body, "Пароль: Pw") || strings.Contains(body, "Тема:") {
		t.Fatalf("тело: %q", body)
	}
}

func TestRenderEmailRequiresSubject(t *testing.T) {
	dir := writeTemplates(t, "Без темы {{.Login}}", `x`)
	tm, err := Load(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := tm.RenderEmail(AccessEmail{}); err == nil {
		t.Fatal("ожидалась ошибка: нет строки «Тема:»")
	}
}

func TestRenderReviewReasons(t *testing.T) {
	dir := writeTemplates(t, "Тема: x\n", `Заявка {{.DealID}}:
{{range .Reasons}}- {{reason .}}
{{end}}{{define "reason:no_email"}}  Нет email.  {{end}}`)
	tm, err := Load(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	text, err := tm.RenderReview(ReviewComment{DealID: 5, Reasons: []string{"no_email", "unknown_code"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "- Нет email.\n") || !strings.Contains(text, "unknown_code") {
		t.Fatalf("комментарий: %q", text)
	}
	if !tm.HasReason("no_email") || tm.HasReason("unknown_code") {
		t.Fatal("HasReason")
	}
}

func TestMissingKeyIsError(t *testing.T) {
	dir := writeTemplates(t, "Тема: {{.Nope}}\n", `x`)
	tm, err := Load(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := tm.RenderEmail(AccessEmail{}); err == nil {
		t.Fatal("ожидалась ошибка: неизвестное поле")
	}
}
