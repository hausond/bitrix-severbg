// Package messages — тексты для жильцов и сотрудников из шаблонов templates/
// (text/template). Шаблоны редактируются без пересборки сервиса.
package messages

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/template"
)

// Имена файлов шаблонов в каталоге templates.
const (
	AccessEmailFile   = "access_email.txt"
	ReviewCommentFile = "review_comment.txt"
	CreateTaskFile    = "ipeye_create_task.txt"
	FixRightsTaskFile = "ipeye_fix_rights_task.txt"
	ReminderFile      = "ipeye_reminder.txt"
	// ResidentEmailFile — письмо жильцу о проблемах с документами (шаг 7.5).
	ResidentEmailFile = "resident_documents_email.txt"
	// ReviewTaskFile — дело сотруднику: проверить заявку вручную.
	ReviewTaskFile = "review_task.txt"
)

// subjectPrefix — первая строка письма «Тема: …» задаёт тему.
const subjectPrefix = "Тема:"

// ReasonTemplatePrefix — шаблон формулировки причины: {{define "reason:<код>"}}…{{end}}.
const ReasonTemplatePrefix = "reason:"

// ResidentTemplatePrefix — абзац письма жильцу для причины:
// {{define "resident:<код>"}}…{{end}} в resident_documents_email.txt.
const ResidentTemplatePrefix = "resident:"

// AccessEmail — данные письма с доступом.
type AccessEmail struct {
	DealID   int64
	Name     string // как обращаться к жильцу
	Service  string // название услуги (service.forms[].service_name)
	Login    string
	Password string
}

// ResidentEmail — данные письма жильцу о документах: только коды причин
// (формулировки — в шаблоне), без ФИО из документов.
type ResidentEmail struct {
	DealID  int64
	Name    string   // как обращаться к жильцу (имя и отчество из контакта)
	Service string   // название услуги
	Reasons []string // коды причин группы «жилец исправляет»
	// ArchiveNotice — предупреждение формы (service.forms[].archive_notice), может быть пустым.
	ArchiveNotice string
}

// ReviewComment — данные комментария сотруднику.
type ReviewComment struct {
	DealID  int64
	Reasons []string // коды причин
	HouseID string   // id дома из справочника, если найден
	Shadow  bool     // теневой режим
}

// CreateTask — данные дела сотруднику: создать псевдопользователя IPEYE
// (ipeye_create_task.txt) или добавить ему права (ipeye_fix_rights_task.txt).
type CreateTask struct {
	DealID int64
	Login  string
	Group  string // группа(ы) устройств дома
	// Missing — чего не хватает в правах (только для дела «добавить права»).
	Missing string
	// ManualExtra — камеры подъезда и этажа жильца назначает сотрудник.
	ManualExtra bool
}

// Reminder — данные напоминания ответственному.
type Reminder struct {
	DealID        int64
	ResponsibleID int64
	Login         string
	Group         string
	UserMissing   bool   // псевдопользователь ещё не создан (иначе — права не совпадают)
	Waiting       string // сколько ждём, например «2 сут.»
}

// Templates — загруженные шаблоны.
type Templates struct {
	email    *template.Template
	review   *template.Template
	task     *template.Template
	fix      *template.Template
	reminder *template.Template
	resident *template.Template
	rtask    *template.Template
}

// Load читает шаблоны из каталога dir.
func Load(dir string) (*Templates, error) {
	email, err := parse(filepath.Join(dir, AccessEmailFile), nil)
	if err != nil {
		return nil, err
	}
	// Функция reason подставляет формулировку причины по коду из блоков
	// {{define "reason:<код>"}} шаблона комментария (ими пользуется и дело
	// сотруднику); resident — абзац письма жильцу из {{define "resident:<код>"}}.
	var review, resident *template.Template
	funcs := template.FuncMap{
		"reason": func(code string) (string, error) {
			return define(review, ReasonTemplatePrefix+code, "причина «"+code+"» (формулировки нет в "+ReviewCommentFile+")")
		},
		"resident": func(code string) (string, error) {
			// Абзаца нет — в письмо ничего (Load и тесты проверяют, что абзацы есть).
			return define(resident, ResidentTemplatePrefix+code, "")
		},
		"has": func(codes []string, code string) bool {
			for _, c := range codes {
				if c == code {
					return true
				}
			}
			return false
		},
	}
	review, err = parse(filepath.Join(dir, ReviewCommentFile), funcs)
	if err != nil {
		return nil, err
	}
	resident, err = parse(filepath.Join(dir, ResidentEmailFile), funcs)
	if err != nil {
		return nil, err
	}
	rtask, err := parse(filepath.Join(dir, ReviewTaskFile), funcs)
	if err != nil {
		return nil, err
	}
	t := &Templates{email: email, review: review, resident: resident, rtask: rtask}
	for _, x := range []struct {
		file string
		dst  **template.Template
	}{{CreateTaskFile, &t.task}, {FixRightsTaskFile, &t.fix}, {ReminderFile, &t.reminder}} {
		if *x.dst, err = parse(filepath.Join(dir, x.file), nil); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// define выполняет блок {{define name}} шаблона t; нет блока — fallback.
func define(t *template.Template, name, fallback string) (string, error) {
	d := t.Lookup(name)
	if d == nil {
		return fallback, nil
	}
	var b bytes.Buffer
	if err := d.Execute(&b, nil); err != nil {
		return "", err
	}
	return strings.TrimSpace(b.String()), nil
}

func parse(path string, funcs template.FuncMap) (*template.Template, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("шаблон: %w", err)
	}
	t := template.New(filepath.Base(path)).Option("missingkey=error")
	if funcs != nil {
		t = t.Funcs(funcs)
	}
	if _, err := t.Parse(string(data)); err != nil {
		return nil, fmt.Errorf("шаблон %s: %w", path, err)
	}
	return t, nil
}

// HasReason — есть ли в шаблоне комментария формулировка для кода причины.
func (t *Templates) HasReason(code string) bool {
	return t.review.Lookup(ReasonTemplatePrefix+code) != nil
}

// HasResidentReason — есть ли в письме жильцу абзац для кода причины.
func (t *Templates) HasResidentReason(code string) bool {
	return t.resident.Lookup(ResidentTemplatePrefix+code) != nil
}

// RenderResidentEmail возвращает тему и текст письма жильцу о документах.
func (t *Templates) RenderResidentEmail(d ResidentEmail) (subject, body string, err error) {
	return renderWithSubject(t.resident, ResidentEmailFile, d)
}

// RenderReviewTask возвращает заголовок и текст дела «проверить заявку».
func (t *Templates) RenderReviewTask(d ReviewComment) (title, text string, err error) {
	return renderWithSubject(t.rtask, ReviewTaskFile, d)
}

// RenderEmail возвращает тему и текст письма.
func (t *Templates) RenderEmail(d AccessEmail) (subject, body string, err error) {
	return renderWithSubject(t.email, AccessEmailFile, d)
}

// RenderCreateTask возвращает заголовок и текст дела сотруднику.
func (t *Templates) RenderCreateTask(d CreateTask) (title, text string, err error) {
	return renderWithSubject(t.task, CreateTaskFile, d)
}

// RenderFixRightsTask возвращает заголовок и текст дела «добавить права».
func (t *Templates) RenderFixRightsTask(d CreateTask) (title, text string, err error) {
	return renderWithSubject(t.fix, FixRightsTaskFile, d)
}

// RenderReminder возвращает напоминание ответственному.
func (t *Templates) RenderReminder(d Reminder) (string, error) {
	return render(t.reminder, ReminderFile, d)
}

func render(t *template.Template, file string, d any) (string, error) {
	var b bytes.Buffer
	if err := t.Execute(&b, d); err != nil {
		return "", fmt.Errorf("шаблон %s: %w", file, err)
	}
	return strings.TrimSpace(b.String()) + "\n", nil
}

// renderWithSubject — шаблон, первая строка которого «Тема: …».
func renderWithSubject(t *template.Template, file string, d any) (subject, body string, err error) {
	var b bytes.Buffer
	if err := t.Execute(&b, d); err != nil {
		return "", "", fmt.Errorf("шаблон %s: %w", file, err)
	}
	text := strings.TrimLeft(b.String(), "\r\n")
	first, rest, _ := strings.Cut(text, "\n")
	if !strings.HasPrefix(first, subjectPrefix) {
		return "", "", errors.New("шаблон " + file + ": первая строка должна начинаться с «" + subjectPrefix + "»")
	}
	subject = strings.TrimSpace(strings.TrimPrefix(first, subjectPrefix))
	return subject, strings.TrimSpace(rest) + "\n", nil
}

// RenderReview возвращает текст комментария сотруднику.
func (t *Templates) RenderReview(d ReviewComment) (string, error) {
	var b bytes.Buffer
	if err := t.review.Execute(&b, d); err != nil {
		return "", fmt.Errorf("шаблон %s: %w", ReviewCommentFile, err)
	}
	return strings.TrimSpace(b.String()) + "\n", nil
}
