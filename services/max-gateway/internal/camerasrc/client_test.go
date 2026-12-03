package camerasrc_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"bitrix-auto/services/max-gateway/internal/camerasrc"
	"bitrix-auto/services/max-gateway/internal/domain"
)

// Все данные в тестах выдуманы: адреса из документации и example.

const testToken = "example-camera-token"

func opts(url string) camerasrc.Options {
	return camerasrc.Options{BaseURL: url, Token: testToken, Timeout: time.Second}
}

func TestNew_Validation(t *testing.T) {
	if _, err := camerasrc.NewRedline(camerasrc.Options{Token: testToken}); err == nil {
		t.Error("redline без BaseURL: ожидалась ошибка")
	}
	if _, err := camerasrc.NewRedline(camerasrc.Options{BaseURL: "http://127.0.0.1:8086"}); err == nil {
		t.Error("redline без Token: ожидалась ошибка")
	}
	if _, err := camerasrc.NewPCAdmin(camerasrc.Options{Token: testToken}); err == nil {
		t.Error("pcadmin без BaseURL: ожидалась ошибка")
	}
	if _, err := camerasrc.NewIPEYE(camerasrc.Options{BaseURL: "http://127.0.0.1:8084"}); err == nil {
		t.Error("ipeye без Token: ожидалась ошибка")
	}
}

// redline: {items:[...]} → устройства-камеры за шлюзом с префиксом redline-.
func TestRedline_List(t *testing.T) {
	body := `{"items":[
		{"id":"cam-mkr17-1","name":"Строение 1 (мкр. 17)","addr":"г. Нефтеюганск, мкр. 17, строение 1","is_online":true},
		{"id":"cam-soor2-1","name":"Сооружение 2/1","addr":"","is_online":false}
	]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/cameras" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	c, err := camerasrc.NewRedline(opts(srv.URL))
	if err != nil {
		t.Fatalf("NewRedline: %v", err)
	}
	got, err := c.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("камер %d, ожидалось 2: %+v", len(got), got)
	}
	if got[0].ID != "redline-cam-mkr17-1" || got[0].Kind != domain.KindGatewayCamera {
		t.Errorf("первая камера: %+v", got[0])
	}
	states := c.States(context.Background())
	if st, ok := states["redline-cam-mkr17-1"]; !ok || !st.Online || !st.Known {
		t.Errorf("состояние online: %+v", states)
	}
	if st, ok := states["redline-cam-soor2-1"]; !ok || st.Online {
		t.Errorf("состояние offline: %+v", states)
	}
}

// pc-admin: страницы с курсором, фильтр по имени-кандидату, дедуп по MAC.
func TestPCAdmin_List(t *testing.T) {
	page1 := map[string]any{
		"items": []map[string]any{
			{"mac": "AA:BB:CC:00:00:01", "arp_address": "192.0.2.10", "hostname": "Cam10", "present": true},
			{"mac": "AA:BB:CC:00:00:02", "lease_address": "192.0.2.11", "hostname": "printer-1", "present": true},
		},
		"next_cursor": "next",
	}
	page2 := map[string]any{
		"items": []map[string]any{
			{"mac": "AA:BB:CC:00:00:03", "arp_address": "192.0.2.12", "lease_comment": "камера двора", "present": true},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/router-clients" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("cursor") == "next" {
			_ = json.NewEncoder(w).Encode(page2)
			return
		}
		_ = json.NewEncoder(w).Encode(page1)
	}))
	t.Cleanup(srv.Close)

	c, err := camerasrc.NewPCAdmin(opts(srv.URL))
	if err != nil {
		t.Fatalf("NewPCAdmin: %v", err)
	}
	got, err := c.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	// Принтер отсеян (имя не похоже на камеру).
	if len(got) != 2 {
		t.Fatalf("камер %d, ожидалось 2: %+v", len(got), got)
	}
	byID := map[string]domain.Device{}
	for _, d := range got {
		byID[d.ID] = d
	}
	if d, ok := byID["cam-192-0-2-10"]; !ok || d.Label != "Cam10" || d.Kind != domain.KindCamera {
		t.Errorf("камера 192.0.2.10: %+v", byID)
	}
	if d, ok := byID["cam-192-0-2-12"]; !ok || d.Label != "камера двора" {
		t.Errorf("камера 192.0.2.12 (вторая страница): %+v", byID)
	}
}

// ipeye: облачные камеры (devcode) и карта состояний.
func TestIPEYE_ListAndStates(t *testing.T) {
	body := `{"cameras":[
		{"devcode":"abc","name":"Камера паркинг","online":true},
		{"devcode":"def","name":"Камера въезд","online":false}
	]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/snapshot" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	c, err := camerasrc.NewIPEYE(opts(srv.URL))
	if err != nil {
		t.Fatalf("NewIPEYE: %v", err)
	}
	list, err := c.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 || list[0].ID != "ipeye-abc" || list[0].Kind != domain.KindCloudCamera || list[0].Devcode != "abc" {
		t.Fatalf("облачные камеры: %+v", list)
	}
	states := c.States(context.Background())
	if st, ok := states["ipeye-abc"]; !ok || !st.Online || !st.Known {
		t.Errorf("состояние abc: %+v", states)
	}
	if st, ok := states["ipeye-def"]; !ok || st.Online || !st.Known {
		t.Errorf("состояние def (не в сети): %+v", states)
	}
}

// Ошибка чтения облака — пустая карта (Known=false у всех: ложных тревог нет).
func TestIPEYE_StatesError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	c, err := camerasrc.NewIPEYE(opts(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.States(context.Background()); len(got) != 0 {
		t.Errorf("состояния при ошибке = %+v, ожидалась пустая карта", got)
	}
}

// Discover собирает камеры всех источников и перечисляет несработавшие.
func TestDiscoverer_Discover(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			w.WriteHeader(http.StatusOK)
		case "/v1/cameras":
			_, _ = w.Write([]byte(`{"items":[{"id":"c1","name":"Redline 1","host":"192.0.2.1"}]}`))
		case "/v1/router-clients":
			_, _ = w.Write([]byte(`{"items":[{"mac":"AA:BB:CC:00:00:01","arp_address":"192.0.2.2","hostname":"Cam2"}],"next_cursor":""}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ok.Close)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(bad.Close)

	redline, _ := camerasrc.NewRedline(opts(ok.URL))
	pcadmin, _ := camerasrc.NewPCAdmin(opts(ok.URL))
	ipeye, _ := camerasrc.NewIPEYE(opts(bad.URL))
	d := camerasrc.Discoverer{Redline: redline, PCAdmin: pcadmin, IPEYE: ipeye}

	devices, failed := d.Discover(context.Background())
	if len(devices) != 2 {
		t.Fatalf("камер %d, ожидалось 2: %+v", len(devices), devices)
	}
	if len(failed) != 1 || failed[0] != "ipeye" {
		t.Errorf("несработавшие источники = %v, ожидалось [ipeye]", failed)
	}

	ready := d.Ready(context.Background())
	if len(ready) != 1 || ready[0] != "ipeye" {
		t.Errorf("Ready недоступных = %v, ожидалось [ipeye]", ready)
	}
}

func TestDeviceIDFromHost(t *testing.T) {
	cases := map[string]string{
		"192.0.2.18":  "cam-192-0-2-18",
		"11.100.81.2": "cam-11-100-81-2",
	}
	for host, want := range cases {
		if got := camerasrc.DeviceIDFromHost(host); got != want {
			t.Errorf("DeviceIDFromHost(%q) = %q, ожидалось %q", host, got, want)
		}
	}
}
