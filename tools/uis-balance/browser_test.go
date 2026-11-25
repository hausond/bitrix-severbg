package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestChromiumFinanceCard(t *testing.T) {
	bin := os.Getenv("UIS_TEST_BROWSER_BIN")
	if bin == "" {
		t.Skip("set UIS_TEST_BROWSER_BIN to run Chromium with synthetic pages")
	}
	const account = `<span id="account">uis-test-account</span>`
	const card = `<section class="card">
		<div class="balance">Баланс<br>−1&#8239;234,50 ₽</div>
		<div>Лимит<br>9 999 ₽</div>
	</section>`
	const secondCard = `<section class="card"><div class="balance">Баланс: 999 ₽</div></section>`
	const login = `<form><input type="password"></form>`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/account":
			_, _ = io.WriteString(w, `<span id="account">Логин</span><input readonly value="uis-test-account">`)
			return
		case "/first":
			http.SetCookie(w, &http.Cookie{Name: "synthetic_session", Value: "test", Path: "/", MaxAge: 3600})
		case "/second":
			if _, err := r.Cookie("synthetic_session"); err != nil {
				_, _ = io.WriteString(w, login)
				return
			}
			_, _ = io.WriteString(w, card+secondCard)
			return
		case "/empty":
			_, _ = io.WriteString(w, account+`<section class="card"></section>`+secondCard)
			return
		case "/login":
			_, _ = io.WriteString(w, login+account+card)
			return
		}
		_, _ = io.WriteString(w, account+card+secondCard)
	}))
	defer server.Close()
	s := settings{
		browser: bin, userDataDir: t.TempDir(), profileDir: "Default",
		expectedAccount: "uis-test-account", accountSelector: "#account",
		cardSelector: ".card", rowSelector: ".balance",
	}
	for _, path := range []string{"/first", "/second", "/empty", "/login"} {
		t.Run(path, func(t *testing.T) {
			page := s
			page.financeURL = server.URL + path
			if path == "/second" {
				page.accountURL = server.URL + "/account"
				page.accountLabel = "Логин"
			}
			got, err := readBalance(page)
			switch path {
			case "/empty":
				if !errors.Is(err, errBalance) {
					t.Fatalf("got %v, want balance_unavailable", err)
				}
			case "/login":
				if !errors.Is(err, errSession) {
					t.Fatalf("got %v, want session_expired", err)
				}
			default:
				if err != nil || got != -123450 {
					t.Fatalf("got %d, %v, want -123450", got, err)
				}
			}
		})
	}
}
