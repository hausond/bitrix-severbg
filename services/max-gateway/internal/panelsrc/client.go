// Package panelsrc читает список панелей домофонов из панели управления по REST
// (GET /api/v1/intercom/devices, Bearer межсервисного доступа) либо из локального
// JSON-файла формата {"domophones":[{"id","site","entrance","host"}]}. Источник
// истины — база панели; шлюз только читает адреса и проверяет их доступность.
// Пароли панелей (поле password панели) не читаются и нигде не сохраняются.
package panelsrc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/max-gateway/internal/domain"
)

// Source — источник списка домофонов.
type Source interface {
	List(ctx context.Context) ([]domain.Device, error)
	Ready(ctx context.Context) error
}

// Options — настройки REST-клиента панели.
type Options struct {
	BaseURL string // например http://127.0.0.1:8080
	Token   string // Bearer межсервисного доступа (секрет)
	Timeout time.Duration
	// HTTPClient — подмена клиента (тесты); nil — http.Client по умолчанию.
	HTTPClient *http.Client
}

// Client — REST-клиент источника списка домофонов.
type Client struct {
	base  string
	token string
	hc    *http.Client
}

// maxBody — предел тела ответа панели (защита от неожиданного объёма).
const maxBody = 2 << 20

// New создаёт REST-клиента.
func New(o Options) (*Client, error) {
	if strings.TrimSpace(o.BaseURL) == "" {
		return nil, errors.New("panelsrc: не задан адрес панели")
	}
	if strings.TrimSpace(o.Token) == "" {
		return nil, errors.New("panelsrc: не задан токен панели")
	}
	hc := o.HTTPClient
	if hc == nil {
		to := o.Timeout
		if to <= 0 {
			to = 15 * time.Second
		}
		hc = &http.Client{Timeout: to}
	}
	return &Client{base: strings.TrimRight(o.BaseURL, "/"), token: o.Token, hc: hc}, nil
}

// domophonesBody — тело ответа панели. Панель отдаёт ключ devices, локальный
// файл — domophones; принимаются оба. Читаются только адресные поля, пароли
// панелей игнорируются и нигде не сохраняются.
type domophonesBody struct {
	Devices    []deviceEntry `json:"devices"`
	Domophones []deviceEntry `json:"domophones"`
}

type deviceEntry struct {
	ID       string `json:"id"`
	Site     string `json:"site"`
	Entrance string `json:"entrance"`
	Host     string `json:"host"`
}

// entries — записи панелей независимо от ключа ответа.
func (b domophonesBody) entries() []deviceEntry {
	if len(b.Devices) > 0 {
		return b.Devices
	}
	return b.Domophones
}

// List возвращает список панелей домофонов. Панели без host пропускаются.
func (c *Client) List(ctx context.Context) ([]domain.Device, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/v1/intercom/devices", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if id := reqid.FromContext(ctx); id != "" {
		req.Header.Set(reqid.Header, id)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("панель недоступна: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("панель: статус %d", resp.StatusCode)
	}
	var body domophonesBody
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&body); err != nil {
		return nil, fmt.Errorf("панель: ответ не разобран: %w", err)
	}
	return devices(body.entries()), nil
}

// Ready проверяет доступность панели (GET /healthz).
func (c *Client) Ready(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("панель недоступна: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("панель: статус %d", resp.StatusCode)
	}
	return nil
}

// DeviceID — стабильный идентификатор панели: host без точек.
func DeviceID(host string) string {
	return "iw-" + strings.ReplaceAll(host, ".", "-")
}

// devices переводит записи панели в доменный вид, пропуская записи без host.
func devices(entries []deviceEntry) []domain.Device {
	out := make([]domain.Device, 0, len(entries))
	for _, d := range entries {
		host := strings.TrimSpace(d.Host)
		if host == "" {
			continue
		}
		id := strings.TrimSpace(d.ID)
		if id == "" {
			id = DeviceID(host)
		}
		out = append(out, domain.Device{
			ID:       id,
			Kind:     domain.KindDomophone,
			Site:     strings.TrimSpace(d.Site),
			Entrance: strings.TrimSpace(d.Entrance),
			Host:     host,
		})
	}
	return out
}

// FileSource — источник списка панелей из локального JSON-файла формата
// {"domophones":[{"id","site","entrance","host"}]}. Нужен, когда отдельного
// REST-эндпоинта панели нет: файл выгружает сама панель или администратор.
type FileSource struct {
	Path string
}

// List читает список из файла.
func (f FileSource) List(_ context.Context) ([]domain.Device, error) {
	data, err := os.ReadFile(f.Path)
	if err != nil {
		return nil, fmt.Errorf("файл панелей: %w", err)
	}
	var body domophonesBody
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, fmt.Errorf("файл панелей: %w", err)
	}
	return devices(body.entries()), nil
}

// Ready проверяет, что файл читается.
func (f FileSource) Ready(_ context.Context) error {
	if _, err := os.Stat(f.Path); err != nil {
		return fmt.Errorf("файл панелей: %w", err)
	}
	return nil
}
