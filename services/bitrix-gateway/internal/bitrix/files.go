package bitrix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	b24 "github.com/bitrix24/b24gosdk"
)

// downloadMethod — REST-метод, через который портал отдаёт файлы UF-полей.
const downloadMethod = "crm.controller.item.getFile"

const downloadMaxAttempts = 3

// FileRef — файл из файлового UF-поля сделки.
//
// Портал отдаёт у файла ссылку urlMachine вида
// https://<портал>/rest/<user>/<токен вебхука>/crm.controller.item.getFile/?token=<подпись>.
// Токен вебхука из неё вычищен ещё в Client.call (там "***"), а подпись
// в query — тоже секрет: она даёт доступ к файлу. Поэтому query хранится
// в неэкспортируемом поле и нигде не выводится.
type FileRef struct {
	ID    int64
	Field string // код UF-поля
	query string // query из urlMachine (с подписью) — секрет
}

// String — представление для логов, без ссылок.
func (f FileRef) String() string { return fmt.Sprintf("файл #%d (%s)", f.ID, f.Field) }

// DealFiles разбирает файловое поле сделки: один объект или массив
// {"id":…, "url":…, "urlMachine":…}. Файлы без urlMachine пропускаются.
func DealFiles(d Deal, field string) []FileRef {
	raw := bytes.TrimSpace(d.Fields[field])
	if b24.IsEmpty(raw) {
		return nil
	}
	var items []json.RawMessage
	if raw[0] == '[' {
		if json.Unmarshal(raw, &items) != nil {
			return nil
		}
	} else {
		items = []json.RawMessage{raw}
	}
	var out []FileRef
	for _, it := range items {
		var f struct {
			ID         json.RawMessage `json:"id"`
			URLMachine string          `json:"urlMachine"`
		}
		if json.Unmarshal(it, &f) != nil || f.URLMachine == "" {
			continue
		}
		u, err := url.Parse(f.URLMachine)
		if err != nil {
			continue
		}
		out = append(out, FileRef{ID: rawInt(f.ID), Field: field, query: u.RawQuery})
	}
	return out
}

// FindFile ищет файл id в файловом поле field сделки.
func FindFile(d Deal, field string, id int64) (FileRef, bool) {
	for _, f := range DealFiles(d, field) {
		if f.ID == id {
			return f, true
		}
	}
	return FileRef{}, false
}

// IsFileValue — похоже ли значение поля сделки на файловое: объект или массив
// объектов со ссылкой urlMachine (так портал отдаёт файловые UF-поля).
func IsFileValue(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if b24.IsEmpty(raw) {
		return false
	}
	var items []json.RawMessage
	if raw[0] == '[' {
		if json.Unmarshal(raw, &items) != nil || len(items) == 0 {
			return false
		}
	} else {
		items = []json.RawMessage{raw}
	}
	for _, it := range items {
		var f struct {
			URLMachine *string `json:"urlMachine"`
		}
		if json.Unmarshal(it, &f) != nil || f.URLMachine == nil {
			return false
		}
	}
	return true
}

// File — скачанный файл. Data — только в памяти; Name может содержать
// персональные данные (жильцы называют файлы своим ФИО) — не выводить.
type File struct {
	Ref         FileRef
	Name        string
	ContentType string
	Data        []byte
}

// ErrFileTooLarge — файл больше заданного предела.
var ErrFileTooLarge = errors.New("файл слишком большой")

// DownloadFile скачивает файл UF-поля через crm.controller.item.getFile.
//
// Ссылка собирается заново из нашего URL вебхука и query из urlMachine —
// "***" обратно в токен не превращается. Запрос идёт через тот же лимит
// частоты и guardTransport (пропускает только GET к методу скачивания и
// переадресации с него). Тексты ошибок — без URL и подписей.
// Повторы безопасны: скачивание ничего не меняет.
//
// Повтор после таймаута на медленном канале почти всегда снова упрётся в
// таймаут, поэтому попыток скачивания не больше downloadMaxAttempts.
func (c *Client) DownloadFile(ctx context.Context, ref FileRef, maxBytes int64) (File, error) {
	if ref.query == "" {
		return File{}, &Error{Method: downloadMethod, Kind: KindBadRequest, Description: "у файла нет ссылки urlMachine"}
	}
	u := *c.webhook
	u.Path = strings.TrimSuffix(u.Path, "/") + "/" + downloadMethod + "/"
	u.RawPath = ""
	u.RawQuery = ref.query
	target := u.String()
	ctx = context.WithValue(ctx, downloadKey{}, true)

	delay := c.opts.RetryBaseDelay
	for attempt := 1; ; attempt++ {
		if err := c.wait(ctx, downloadMethod); err != nil {
			return File{}, err
		}
		started := time.Now()
		actx, cancel := context.WithTimeout(ctx, c.opts.DownloadTimeout)
		f, err := c.downloadOnce(actx, cancel, target, maxBytes)
		cancel()
		c.opts.Observer(downloadMethod, err)
		if err == nil {
			f.Ref = ref
			c.log.Info("битрикс24: файл скачан", "file", ref.ID, "bytes", len(f.Data),
				"duration_ms", time.Since(started).Milliseconds())
			return f, nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return File{}, ctxErr
		}
		var e *Error
		if !errors.As(err, &e) || !e.Retryable() || attempt >= min(c.opts.MaxAttempts, downloadMaxAttempts) {
			return File{}, err
		}
		c.log.Warn("битрикс24: повтор скачивания", "file", ref.ID, "attempt", attempt, "http", e.HTTPStatus,
			"delay_ms", delay.Milliseconds())
		if err := sleep(ctx, delay); err != nil {
			return File{}, err
		}
		delay = min(delay*2, c.opts.RetryMaxDelay)
	}
}

func (c *Client) downloadOnce(ctx context.Context, cancel context.CancelFunc, target string, maxBytes int64) (File, error) {
	// Канал бывает «замирает»: соединение живо, но байты не идут. Если ответа
	// или очередных данных нет дольше DownloadIdleTimeout — обрываем попытку,
	// повтор обычно проходит быстро.
	idle := time.AfterFunc(c.opts.DownloadIdleTimeout, cancel)
	defer idle.Stop()
	stalled := func(err error) error {
		if ctx.Err() != nil {
			return fmt.Errorf("нет данных дольше %s (%v)", c.opts.DownloadIdleTimeout, err)
		}
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return File{}, &Error{Method: downloadMethod, Kind: KindBadRequest, Description: "не удалось собрать запрос"}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, ErrMethodNotAllowed) {
			return File{}, &Error{Method: downloadMethod, Kind: KindMethodNotAllowed, Err: ErrMethodNotAllowed}
		}
		// *url.Error содержит полный URL — в текст берём только причину.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return File{}, &Error{Method: downloadMethod, Kind: KindTransport, Err: errors.New(c.redact(stalled(err).Error()))}
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if resp.StatusCode != http.StatusOK || strings.HasPrefix(ct, "application/json") {
		return File{}, c.downloadError(resp)
	}
	if maxBytes > 0 && resp.ContentLength > maxBytes {
		return File{}, &Error{Method: downloadMethod, Kind: KindBadRequest, Err: ErrFileTooLarge,
			Description: fmt.Sprintf("файл %d байт, предел %d", resp.ContentLength, maxBytes)}
	}
	limit := maxBytes
	if limit <= 0 {
		limit = 1 << 30
	}
	idle.Reset(c.opts.DownloadIdleTimeout)
	body := &idleReader{r: resp.Body, timer: idle, idle: c.opts.DownloadIdleTimeout}
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return File{}, &Error{Method: downloadMethod, Kind: KindTransport, Err: errors.New(c.redact(stalled(err).Error()))}
	}
	if int64(len(data)) > limit {
		return File{}, &Error{Method: downloadMethod, Kind: KindBadRequest, Err: ErrFileTooLarge,
			Description: fmt.Sprintf("файл больше %d байт", limit)}
	}
	f := File{ContentType: ct, Data: data}
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		f.Name = params["filename"]
	}
	return f, nil
}

// idleReader продлевает таймер простоя на каждом прочитанном куске.
type idleReader struct {
	r     io.Reader
	timer *time.Timer
	idle  time.Duration
}

func (r *idleReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.timer.Reset(r.idle)
	}
	return n, err
}

// downloadError разбирает ответ-ошибку: JSON портала или просто HTTP-статус.
func (c *Client) downloadError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var e struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &e)
	status := resp.StatusCode
	if status == http.StatusOK {
		// 200 с JSON вместо файла — портал вернул ошибку в теле.
		status = http.StatusBadRequest
	}
	desc := e.Description
	if e.Error == "" && desc == "" {
		desc = http.StatusText(status)
	}
	return &Error{
		Method:      downloadMethod,
		Kind:        classifyCode(e.Error, desc, status),
		Code:        e.Error,
		Description: c.redact(desc),
		HTTPStatus:  resp.StatusCode,
	}
}
