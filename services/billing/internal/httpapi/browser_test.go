package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/billing/internal/httpapi"
	"bitrix-auto/services/billing/internal/store"
)

func TestBrowser_AdminSessionAndIsolation(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "billing.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	auth, err := bearer.New(map[string]string{"panel-browser": "example-edge", "operator": "example-operator"})
	if err != nil {
		t.Fatal(err)
	}
	var audit bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&audit, nil))
	requestID := reqid.New()
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie("session_id")
		if err != nil {
			t.Error("нет session_id")
			return
		}
		if r.Method != "GET" || r.URL.Path != "/api/v1/auth/me" || r.URL.Query().Get("peer") != "192.0.2.5" ||
			len(r.Cookies()) != 1 || r.Header.Get(reqid.Header) != requestID {
			t.Error("неверный запрос проверки")
		}
		for _, name := range []string{"Authorization", "X-Actor", "X-Role", "Origin", "X-Forwarded-For", "Idempotency-Key"} {
			if r.Header.Get(name) != "" {
				t.Errorf("в проверку передан %s", name)
			}
		}
		role := "admin"
		expires := time.Now().Add(time.Hour).Unix()
		switch cookie.Value {
		case "dead":
			io.WriteString(w, `{"authenticated":false,"user":null,"role":null}`)
			return
		case "expired":
			expires = 1
		case "operator", "pc_admin":
			role = cookie.Value
		case "invalid":
			io.WriteString(w, `{"role":"admin"}`)
			return
		case "outage":
			w.WriteHeader(502)
			return
		case "denied-ip":
			w.WriteHeader(403)
			return
		}
		fmt.Fprintf(w, `{"authenticated":true,"user":%q,"role":%q,"expires_at":%d}`, cookie.Value, role, expires)
	}))
	defer panel.Close()
	const origin = "https://localhost:8543"
	const path = "/api/v1/billing/accounts"
	handler := func(writers ...string) (http.Handler, http.Handler) {
		internal, err := httpapi.NewHandler(db, auth, logger, writers...)
		if err != nil {
			t.Fatal(err)
		}
		return httpapi.BrowserHandler(internal, panel.URL+"/api/v1/auth/me", "example-edge", []string{origin}), internal
	}
	browser, internal := handler("panel-browser", "operator")
	call := func(method, sid, site string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(`{"provider":"ipeye","name":"Пример"}`))
		if sid != "" {
			r.AddCookie(&http.Cookie{Name: "session_id", Value: sid})
		}
		r.AddCookie(&http.Cookie{Name: "other", Value: "ignored"})
		for k, v := range map[string]string{"X-Billing-Peer": "192.0.2.5", "X-Forwarded-For": "127.0.0.1", "Authorization": "Bearer example-operator", "X-Actor": "forged", "X-Role": "admin", "Origin": site, "Idempotency-Key": "same", reqid.Header: requestID} {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		browser.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get(reqid.Header) != requestID || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: HTTP %d, ожидался %d", method, sid, w.Code, want)
		}
		if want >= 400 && !strings.HasPrefix(w.Header().Get("Content-Type"), "application/problem+json") {
			t.Fatal("не RFC 9457")
		}
		return w.Body.String()
	}
	for _, tc := range []struct {
		sid    string
		status int
	}{{"", 401}, {"dead", 401}, {"expired", 401}, {"operator", 403}, {"pc_admin", 403}, {"invalid", 503}, {"outage", 503}, {"denied-ip", 403}} {
		call("POST", tc.sid, origin, tc.status)
	}
	call("POST", "first", "https://other.example", 403)
	call("PUT", "first", "", 403)
	browser, _ = handler("operator")
	call("POST", "first", origin, 403)
	rows, err := db.ListAccounts(ctx, 0, 10)
	if err != nil || len(rows) != 0 {
		t.Fatal("отказанный запрос изменил данные")
	}
	browser, _ = handler("panel-browser", "operator")
	call("GET", "first", "", 200)
	first := call("POST", "first", origin, 201)
	if call("POST", "first", origin, 201) != first || call("POST", "second", origin, 201) == first {
		t.Fatal("нарушена изоляция ключей администратора")
	}
	body := manualCall(internal, "POST", path, "Bearer example-operator", "same", `{"provider":"ipeye","name":"Пример"}`)
	if body.Code != 201 {
		t.Fatal("отказ внутреннему вызывающему")
	}
	audited := 0
	for _, line := range strings.Split(strings.TrimSpace(audit.String()), "\n") {
		var e struct {
			Action, Actor, Caller string
			RequestID             string `json:"request_id"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if e.Action != "create_account" {
			continue
		}
		if e.Caller == "panel-browser" {
			if e.Actor != "first" && e.Actor != "second" || e.RequestID != requestID {
				t.Fatal("ошибка атрибуции аудита")
			}
			audited++
		} else if e.Actor != "" {
			t.Fatal("пользователь попал в аудит Bearer-запроса")
		}
	}
	if audited != 2 || strings.Contains(audit.String(), "forged") {
		t.Fatal("некорректный аудит браузерных записей")
	}
	panel.Close()
	call("POST", "first", origin, 503)
	rows, err = db.ListAccounts(ctx, 0, 10)
	if err != nil || len(rows) != 3 {
		t.Fatal("неверное количество записей")
	}
}
