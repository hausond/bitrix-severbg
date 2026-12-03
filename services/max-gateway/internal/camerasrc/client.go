// Package camerasrc читает списки камер из трёх источников (autodiscovery):
//
//   - redline-gateway  GET /v1/cameras         — локальные ANPR-камеры Redline (TCP);
//   - pc-admin         GET /v1/router-clients  — сетевые камеры за роутерами (TCP);
//   - ipeye-gateway    GET /v1/snapshot        — облачные камеры IPEYE (online из облака).
//
// Список — только адресные поля и названия; учётные данные и логины псевдопользователей
// (ПДн) не читаются. Автопоиск только предлагает кандидатов: решает реестр (store).
package camerasrc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/max-gateway/internal/domain"
)

// maxBody — предел тела ответа источника.
const maxBody = 8 << 20

// defaultTimeout — срок запроса к источнику камер.
const defaultTimeout = 20 * time.Second

// Options — общие настройки REST-клиента источника камер.
type Options struct {
	BaseURL    string
	Token      string
	Timeout    time.Duration
	HTTPClient *http.Client
}

// httpClient собирает клиент (подмена в тестах).
func httpClient(o Options) *http.Client {
	if o.HTTPClient != nil {
		return o.HTTPClient
	}
	to := o.Timeout
	if to <= 0 {
		to = defaultTimeout
	}
	return &http.Client{Timeout: to}
}

// getJSON выполняет GET и разбирает JSON в out; статус != 200 — ошибка.
func getJSON(ctx context.Context, hc *http.Client, base, token, path string, query url.Values, out any) error {
	u := strings.TrimRight(base, "/") + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if id := reqid.FromContext(ctx); id != "" {
		req.Header.Set(reqid.Header, id)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("статус %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(out); err != nil {
		return fmt.Errorf("ответ не разобран: %w", err)
	}
	return nil
}

// DeviceIDFromHost — стабильный id по адресу: host без точек.
func DeviceIDFromHost(host string) string {
	return "cam-" + strings.ReplaceAll(host, ".", "-")
}

// ---- redline-gateway ---------------------------------------------------------

// Redline — источник локальных ANPR-камер Redline.
type Redline struct {
	base  string
	token string
	hc    *http.Client
}

// NewRedline создаёт клиент redline-gateway.
func NewRedline(o Options) (*Redline, error) {
	if strings.TrimSpace(o.BaseURL) == "" {
		return nil, errors.New("camerasrc/redline: не задан адрес")
	}
	if strings.TrimSpace(o.Token) == "" {
		return nil, errors.New("camerasrc/redline: не задан токен")
	}
	return &Redline{base: o.BaseURL, token: o.Token, hc: httpClient(o)}, nil
}

// redlineBody — ответ GET /v1/cameras.
type redlineBody struct {
	Items []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Addr     string `json:"addr"`
		IsOnline bool   `json:"is_online"`
	} `json:"items"`
}

// List возвращает локальные камеры Redline. Камеры доступны только через шлюз
// (kind=gateway_camera): напрямую к ним не ходим, состояние берём у шлюза.
func (r *Redline) List(ctx context.Context) ([]domain.Device, error) {
	var body redlineBody
	if err := getJSON(ctx, r.hc, r.base, r.token, "/v1/cameras", nil, &body); err != nil {
		return nil, fmt.Errorf("redline-gateway: %w", err)
	}
	out := make([]domain.Device, 0, len(body.Items))
	for _, it := range body.Items {
		out = append(out, domain.Device{
			ID:    "redline-" + strings.TrimSpace(it.ID),
			Kind:  domain.KindGatewayCamera,
			Label: strings.TrimSpace(it.Name),
			Site:  strings.TrimSpace(it.Addr),
		})
	}
	return out, nil
}

// States читает состояние камер Redline одним запросом и возвращает карту
// «id устройства → состояние» (ключ — тот же id, что в List).
func (r *Redline) States(ctx context.Context) map[string]domain.CloudState {
	var body redlineBody
	if err := getJSON(ctx, r.hc, r.base, r.token, "/v1/cameras", nil, &body); err != nil {
		return map[string]domain.CloudState{}
	}
	out := make(map[string]domain.CloudState, len(body.Items))
	for _, it := range body.Items {
		id := "redline-" + strings.TrimSpace(it.ID)
		if it.IsOnline {
			out[id] = domain.CloudState{Online: true, Known: true}
		} else {
			out[id] = domain.CloudState{Online: false, Known: true, Err: "нет связи"}
		}
	}
	return out
}

// Ready проверяет доступность redline-gateway.
func (r *Redline) Ready(ctx context.Context) error {
	return ready(ctx, r.hc, r.base)
}

// ---- pc-admin ----------------------------------------------------------------

// PCAdmin — источник сетевых камер за роутерами MikroTik.
type PCAdmin struct {
	base  string
	token string
	hc    *http.Client
}

// NewPCAdmin создаёт клиент pc-admin.
func NewPCAdmin(o Options) (*PCAdmin, error) {
	if strings.TrimSpace(o.BaseURL) == "" {
		return nil, errors.New("camerasrc/pcadmin: не задан адрес")
	}
	if strings.TrimSpace(o.Token) == "" {
		return nil, errors.New("camerasrc/pcadmin: не задан токен")
	}
	return &PCAdmin{base: o.BaseURL, token: o.Token, hc: httpClient(o)}, nil
}

// pcClientsBody — ответ GET /v1/router-clients (страница).
type pcClientsBody struct {
	Items []struct {
		MAC          string  `json:"mac"`
		LeaseAddr    string  `json:"lease_address"`
		ARPAddr      string  `json:"arp_address"`
		Hostname     *string `json:"hostname"`
		LeaseComment *string `json:"lease_comment"`
		Present      bool    `json:"present"`
	} `json:"items"`
	NextCursor string `json:"next_cursor"`
}

// cameraNameHints — подстроки в имени устройства, по которым оно считается
// кандидатом в камеру. Автопоиск осторожен: найденное только предлагается, а
// решает админ в панели.
var cameraNameHints = []string{"cam", "камер", "nvr", "dvr", "ipcam", "видео"}

// looksLikeCamera — имя устройства похоже на камеру.
func looksLikeCamera(name string) bool {
	n := strings.ToLower(name)
	for _, h := range cameraNameHints {
		if strings.Contains(n, h) {
			return true
		}
	}
	return false
}

// List возвращает сетевые камеры за роутерами: устройства с именем-кандидатом и
// известным IP. Обходит все страницы (cursor).
func (p *PCAdmin) List(ctx context.Context) ([]domain.Device, error) {
	seen := map[string]domain.Device{}
	var cursor string
	for page := 0; page < 100; page++ {
		q := url.Values{}
		q.Set("q", "cam")
		q.Set("limit", "500")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var body pcClientsBody
		if err := getJSON(ctx, p.hc, p.base, p.token, "/v1/router-clients", q, &body); err != nil {
			if page == 0 {
				return nil, fmt.Errorf("pc-admin: %w", err)
			}
			break // частичный результат лучше полного отказа
		}
		for _, it := range body.Items {
			host := strings.TrimSpace(it.ARPAddr)
			if host == "" {
				host = strings.TrimSpace(it.LeaseAddr)
			}
			name := ""
			if it.LeaseComment != nil && strings.TrimSpace(*it.LeaseComment) != "" {
				name = strings.TrimSpace(*it.LeaseComment)
			} else if it.Hostname != nil {
				name = strings.TrimSpace(*it.Hostname)
			}
			if host == "" || !looksLikeCamera(name) {
				continue
			}
			d := domain.Device{
				ID:    DeviceIDFromHost(host),
				Kind:  domain.KindCamera,
				Label: name,
				Host:  host,
			}
			seen[d.ID] = d
		}
		if body.NextCursor == "" {
			break
		}
		cursor = body.NextCursor
	}
	out := make([]domain.Device, 0, len(seen))
	for _, d := range seen {
		out = append(out, d)
	}
	return out, nil
}

// Ready проверяет доступность pc-admin.
func (p *PCAdmin) Ready(ctx context.Context) error {
	return ready(ctx, p.hc, p.base)
}

// ---- ipeye-gateway -----------------------------------------------------------

// IPEYE — источник облачных камер.
type IPEYE struct {
	base  string
	token string
	hc    *http.Client
}

// NewIPEYE создаёт клиент ipeye-gateway.
func NewIPEYE(o Options) (*IPEYE, error) {
	if strings.TrimSpace(o.BaseURL) == "" {
		return nil, errors.New("camerasrc/ipeye: не задан адрес")
	}
	if strings.TrimSpace(o.Token) == "" {
		return nil, errors.New("camerasrc/ipeye: не задан токен")
	}
	return &IPEYE{base: o.BaseURL, token: o.Token, hc: httpClient(o)}, nil
}

// ipeyeBody — ответ GET /v1/snapshot (только поля камер; логины не читаем).
type ipeyeBody struct {
	Cameras []struct {
		Devcode string `json:"devcode"`
		Name    string `json:"name"`
		Online  bool   `json:"online"`
	} `json:"cameras"`
}

// List возвращает облачные камеры (для реестра).
func (i *IPEYE) List(ctx context.Context) ([]domain.Device, error) {
	var body ipeyeBody
	if err := getJSON(ctx, i.hc, i.base, i.token, "/v1/snapshot", nil, &body); err != nil {
		return nil, fmt.Errorf("ipeye-gateway: %w", err)
	}
	out := make([]domain.Device, 0, len(body.Cameras))
	for _, c := range body.Cameras {
		dev := strings.TrimSpace(c.Devcode)
		if dev == "" {
			continue
		}
		out = append(out, domain.Device{
			ID:      "ipeye-" + dev,
			Kind:    domain.KindCloudCamera,
			Label:   strings.TrimSpace(c.Name),
			Devcode: dev,
		})
	}
	return out, nil
}

// Online возвращает состояние облачной камеры по devcode: (online, причина, known).
// Если камера пропала из облака или снимок не получен — known=false: состояние не
// меняется, чтобы сбой чтения облака не давал ложных тревог.
func (i *IPEYE) Online(ctx context.Context, devcode string) (bool, string, bool) {
	st, ok := i.States(ctx)[devcode]
	if !ok {
		return false, "нет в облаке", false
	}
	return st.Online, st.Err, st.Known
}

// States читает снимок облака и возвращает карту «id устройства → состояние».
// Снимок читается один раз за цикл (а не по камере): облако отдаёт все камеры
// сразу. Ошибка чтения — пустая карта: устройства получают Known=false и не дают
// тревог. Ключ — id устройства (ipeye-<devcode>), как в List.
func (i *IPEYE) States(ctx context.Context) map[string]domain.CloudState {
	var body ipeyeBody
	if err := getJSON(ctx, i.hc, i.base, i.token, "/v1/snapshot", nil, &body); err != nil {
		return map[string]domain.CloudState{}
	}
	out := make(map[string]domain.CloudState, len(body.Cameras))
	for _, c := range body.Cameras {
		dev := strings.TrimSpace(c.Devcode)
		if dev == "" {
			continue
		}
		id := "ipeye-" + dev
		if c.Online {
			out[id] = domain.CloudState{Online: true, Known: true}
		} else {
			out[id] = domain.CloudState{Online: false, Known: true, Err: "нет в сети"}
		}
	}
	return out
}

// Ready проверяет доступность ipeye-gateway.
func (i *IPEYE) Ready(ctx context.Context) error {
	return ready(ctx, i.hc, i.base)
}

// ready проверяет доступность сервиса по /healthz.
func ready(ctx context.Context, hc *http.Client, base string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("статус %d", resp.StatusCode)
	}
	return nil
}

// ---- Дискаверер --------------------------------------------------------------

// Discoverer объединяет включённые источники и собирает кандидатов-камеры.
// Источник с ошибкой не срывает остальные: его имя попадает в результат.
type Discoverer struct {
	Redline *Redline
	PCAdmin *PCAdmin
	IPEYE   *IPEYE
}

// Discover опрашивает включённые источники параллельно и возвращает объединённый
// список камер (кандидатов для реестра) и имена источников, которые не ответили.
// Разные источники не пересекаются по id (разные префиксы), поэтому дедуп не нужен.
func (d Discoverer) Discover(ctx context.Context) ([]domain.Device, []string) {
	type result struct {
		name    string
		devices []domain.Device
		err     error
	}
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		results []result
	)
	add := func(name string, fn func() ([]domain.Device, error)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ds, err := fn()
			mu.Lock()
			results = append(results, result{name: name, devices: ds, err: err})
			mu.Unlock()
		}()
	}
	if d.Redline != nil {
		add("redline", func() ([]domain.Device, error) { return d.Redline.List(ctx) })
	}
	if d.PCAdmin != nil {
		add("pcadmin", func() ([]domain.Device, error) { return d.PCAdmin.List(ctx) })
	}
	if d.IPEYE != nil {
		add("ipeye", func() ([]domain.Device, error) { return d.IPEYE.List(ctx) })
	}
	wg.Wait()

	var (
		devices []domain.Device
		failed  []string
	)
	for _, r := range results {
		if r.err != nil {
			failed = append(failed, r.name)
			continue
		}
		devices = append(devices, r.devices...)
	}
	return devices, failed
}

// Ready проверяет доступность всех включённых источников; возвращает имена
// недоступных (пусто — всё ок).
func (d Discoverer) Ready(ctx context.Context) []string {
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		failed []string
	)
	check := func(name string, fn func(context.Context) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(ctx); err != nil {
				mu.Lock()
				failed = append(failed, name)
				mu.Unlock()
			}
		}()
	}
	if d.Redline != nil {
		check("redline", d.Redline.Ready)
	}
	if d.PCAdmin != nil {
		check("pcadmin", d.PCAdmin.Ready)
	}
	if d.IPEYE != nil {
		check("ipeye", d.IPEYE.Ready)
	}
	wg.Wait()
	return failed
}
