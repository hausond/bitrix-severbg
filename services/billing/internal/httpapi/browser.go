package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"
	"unicode"

	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
)

type actorKey struct{}

// BrowserHandler обслуживает отдельный loopback-вход от HTTPS-прокси.
func BrowserHandler(internal http.Handler, authURL, token string, origins []string) http.Handler {
	allowed := make(map[string]bool, len(origins))
	for _, origin := range origins {
		allowed[origin] = true
	}
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return reqid.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !strings.HasPrefix(r.URL.Path, "/api/v1/billing/") {
			problem.NotFound(w, r, "route", "Маршрут не найден", "")
			return
		}
		cookie, err := r.Cookie("session_id")
		if err != nil || cookie.Value == "" {
			problem.Unauthorized(w, r)
			return
		}
		peer, err := netip.ParseAddr(r.Header.Get("X-Billing-Peer"))
		if err != nil || peer.Zone() != "" {
			sessionUnavailable(w, r)
			return
		}
		user, status := verifySession(r.Context(), client, authURL, peer, cookie)
		switch status {
		case http.StatusUnauthorized:
			problem.Unauthorized(w, r)
			return
		case http.StatusForbidden:
			problem.ForbiddenByGuard(w, r, "Доступ запрещён панелью")
			return
		case http.StatusOK:
		default:
			sessionUnavailable(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			origins := r.Header.Values("Origin")
			if len(origins) != 1 || !allowed[origins[0]] {
				problem.ForbiddenByGuard(w, r, "Недопустимый Origin")
				return
			}
		}
		next := r.Clone(context.WithValue(r.Context(), actorKey{}, user))
		next.Header = make(http.Header)
		for _, name := range []string{"Content-Type", "Idempotency-Key"} {
			for _, value := range r.Header.Values(name) {
				next.Header.Add(name, value)
			}
		}
		next.Header.Set(reqid.Header, reqid.FromContext(r.Context()))
		next.Header.Set("Authorization", "Bearer "+token)
		internal.ServeHTTP(w, next)
	}))
}

func sessionUnavailable(w http.ResponseWriter, r *http.Request) {
	problem.Write(w, r, problem.Details{Status: 503, Code: problem.CodeUpstreamUnavailable, Title: "Проверка сессии панели недоступна"})
}

func verifySession(ctx context.Context, client *http.Client, endpoint string, peer netip.Addr, cookie *http.Cookie) (string, int) {
	// Адрес транспортного клиента нужен только обратному прокси. До панели query не доходит.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?peer="+peer.String(), nil)
	if err != nil {
		return "", 503
	}
	req.AddCookie(&http.Cookie{Name: "session_id", Value: cookie.Value})
	req.Header.Set(reqid.Header, reqid.FromContext(ctx))
	resp, err := client.Do(req)
	if err != nil {
		return "", 503
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 401, 403:
		return "", resp.StatusCode
	case 200:
	default:
		return "", 503
	}
	var me struct {
		Authenticated *bool
		User          string
		Role          string
		ExpiresAt     int64 `json:"expires_at"`
	}
	const limit = 8192
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &me) != nil || me.Authenticated == nil {
		return "", 503
	}
	if !*me.Authenticated {
		return "", 401
	}
	if strings.TrimSpace(me.User) == "" || strings.IndexFunc(me.User, unicode.IsControl) >= 0 || me.Role == "" || me.ExpiresAt <= 0 {
		return "", 503
	}
	if me.ExpiresAt <= time.Now().Unix() {
		return "", 401
	}
	if me.Role != "admin" {
		return "", 403
	}
	return me.User, 200
}
